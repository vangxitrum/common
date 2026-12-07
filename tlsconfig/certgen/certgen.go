// Package certgen makes the certificates tlsconfig loads: an internal CA, and
// for each service one certificate that serves and calls over mutual TLS
// (IssueService), or a server-only or client-only one where a process does
// just one of the two.
//
// # Chains
//
// A root from NewCA signs service certificates directly, or signs one level of
// intermediate CA (IssueIntermediate) that signs them instead. Servers and
// clients trust only the root either way: a certificate issued by an
// intermediate is written with the intermediate after it, so <name>.pem is the
// whole chain up to, and not including, the root.
//
// It is for development, tests and small deployments. Production certificates
// come from cert-manager or Vault; they are laid out the same way, so a service
// does not care which one issued its files.
//
// # Files
//
// Every certificate is two files in one directory: <name>.pem, the
// certificate, mode 0644, and <name>.key.pem, its PKCS#8 private key, mode
// 0600. The directory is created with mode 0700. A file that already exists is
// never overwritten, and a run that fails leaves neither file behind.
//
// # Keys
//
// ECDSA P-256 by default: every TLS stack supports it, and it is cheap.
// Ed25519 certificates are not offered; outside Go, support for them is thin.
// The certificates are classical on purpose. A post-quantum signature only
// matters once a quantum computer exists, unlike a key exchange, which matters
// for traffic recorded today; and TLS stacks do not accept ML-DSA certificates
// yet. tlsconfig already makes the key exchange post-quantum.
package certgen

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/zeebo/errs/v2"

	"gitlab.internal/tuan.quang.tran/aioz-common/internal/keyfile"
	"gitlab.internal/tuan.quang.tran/aioz-common/tlsconfig"
)

// Error tags every failure this package produces.
var Error = errs.Tag("certgen")

// KeyType is the kind of key a certificate is made with.
type KeyType string

// The key types certgen supports.
const (
	// KeyTypeECDSA is ECDSA over P-256, the default.
	KeyTypeECDSA KeyType = "ecdsa"

	// KeyTypeRSA is RSA-3072, for a peer that cannot do ECDSA.
	KeyTypeRSA KeyType = "rsa"
)

// Default validity periods.
const (
	DefaultCAValidity           = 5 * 365 * 24 * time.Hour
	DefaultIntermediateValidity = 365 * 24 * time.Hour
	DefaultLeafValidity         = 90 * 24 * time.Hour
)

const (
	certSuffix = ".pem"
	keySuffix  = ".key.pem"
	rsaBits    = 3072

	// backdate absorbs clock skew between the machine that issues a
	// certificate and the one that checks it.
	backdate = 5 * time.Minute
)

var fileName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// Issued says where a certificate was written and what it is.
type Issued struct {
	CertPath string
	KeyPath  string
	Cert     *x509.Certificate
}

// Paths returns the certificate and key paths for name in dir.
func Paths(dir, name string) (certPath, keyPath string) {
	return filepath.Join(dir, name+certSuffix), filepath.Join(dir, name+keySuffix)
}

// CAOptions configures NewCA.
type CAOptions struct {
	// CommonName defaults to the file name.
	CommonName string
	// KeyType defaults to KeyTypeECDSA.
	KeyType KeyType
	// Validity defaults to DefaultCAValidity.
	Validity time.Duration
}

// CA is a certificate authority that can issue certificates.
type CA struct {
	cert *x509.Certificate
	key  crypto.Signer

	// chain is what follows a certificate this CA issues in its PEM file:
	// nothing for a root, the intermediate and anything above it short of the
	// root for an intermediate.
	chain []*x509.Certificate
}

// Certificate returns the CA certificate.
func (ca *CA) Certificate() *x509.Certificate { return ca.cert }

// NewCA makes a self-signed root CA and writes it to dir as <name>.pem and
// <name>.key.pem.
//
// The root has path length one: it signs service certificates, or one level
// of intermediate CA (IssueIntermediate), which can sign only service
// certificates. A chain longer than root, intermediate, leaf fails
// verification everywhere, so a leaked intermediate key cannot mint another
// CA.
func NewCA(dir, name string, opts CAOptions) (*CA, Issued, error) {
	if opts.CommonName == "" {
		opts.CommonName = name
	}
	if opts.Validity == 0 {
		opts.Validity = DefaultCAValidity
	}

	key, err := generateKey(opts.KeyType)
	if err != nil {
		return nil, Issued{}, err
	}
	serial, err := serialNumber()
	if err != nil {
		return nil, Issued{}, err
	}

	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: opts.CommonName},
		NotBefore:             now.Add(-backdate),
		NotAfter:              now.Add(opts.Validity),
		IsCA:                  true,
		BasicConstraintsValid: true,
		MaxPathLen:            1,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}

	issued, err := write(dir, name, tmpl, tmpl, key, key, nil)
	if err != nil {
		return nil, Issued{}, err
	}
	return &CA{cert: issued.Cert, key: key}, issued, nil
}

// IntermediateOptions configures IssueIntermediate.
type IntermediateOptions struct {
	// CommonName defaults to the file name.
	CommonName string
	// KeyType defaults to KeyTypeECDSA.
	KeyType KeyType
	// Validity defaults to DefaultIntermediateValidity.
	Validity time.Duration
}

// IssueIntermediate issues an intermediate CA and writes it to dir as
// <name>.pem and <name>.key.pem.
//
// The intermediate has path length zero: it signs service certificates and
// nothing else. Every server keeps trusting only the root; the intermediate
// travels in each service's <name>.pem after its certificate. It may not
// outlive the CA that issues it.
func (ca *CA) IssueIntermediate(dir, name string, opts IntermediateOptions) (*CA, Issued, error) {
	if !canSignCA(ca.cert) {
		return nil, Issued{}, Error.Errorf(
			"%s has path length zero and can sign service certificates only; "+
				"an intermediate needs a root made with path length one, as NewCA now makes",
			ca.cert.Subject.CommonName)
	}
	if opts.CommonName == "" {
		opts.CommonName = name
	}
	if opts.Validity == 0 {
		opts.Validity = DefaultIntermediateValidity
	}

	now := time.Now()
	tmpl := &x509.Certificate{
		Subject:               pkix.Name{CommonName: opts.CommonName},
		NotBefore:             now.Add(-backdate),
		NotAfter:              now.Add(opts.Validity),
		IsCA:                  true,
		BasicConstraintsValid: true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	if err := ca.checkLifetime(tmpl); err != nil {
		return nil, Issued{}, err
	}

	key, err := generateKey(opts.KeyType)
	if err != nil {
		return nil, Issued{}, err
	}
	serial, err := serialNumber()
	if err != nil {
		return nil, Issued{}, err
	}
	tmpl.SerialNumber = serial

	issued, err := write(dir, name, tmpl, ca.cert, key, ca.key, ca.chain)
	if err != nil {
		return nil, Issued{}, err
	}
	chain := append([]*x509.Certificate{issued.Cert}, ca.chain...)
	return &CA{cert: issued.Cert, key: key, chain: chain}, issued, nil
}

// canSignCA reports whether a CA certificate may sign another CA: its path
// length is unlimited or at least one.
func canSignCA(cert *x509.Certificate) bool {
	// A parsed certificate has MaxPathLen -1 when no limit is set, and
	// MaxPathLenZero only when the limit is an explicit zero.
	return cert.BasicConstraintsValid && (cert.MaxPathLen != 0 || !cert.MaxPathLenZero)
}

// LoadCA reads a CA written by NewCA or IssueIntermediate, or any CA
// certificate and its PKCS#8, PKCS#1 or SEC 1 private key.
//
// The CA certificate is the first in the file. For an intermediate, it and
// any other certificate in the file that is not self-signed are appended to
// every certificate it issues; a root, being self-signed, never is.
func LoadCA(certPath, keyPath string) (*CA, error) {
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return nil, Error.Wrap(err)
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, Error.Wrap(err)
	}

	certs, err := parseCertificates(certPEM)
	if err != nil {
		return nil, Error.Errorf("%s: %w", certPath, err)
	}
	if len(certs) == 0 {
		return nil, Error.Errorf("%s holds no PEM certificate", certPath)
	}
	cert := certs[0]
	if !cert.IsCA || cert.KeyUsage&x509.KeyUsageCertSign == 0 {
		return nil, Error.Errorf("%s is not a CA certificate", certPath)
	}

	key, err := parseKey(keyPEM)
	if err != nil {
		return nil, Error.Errorf("%s: %w", keyPath, err)
	}
	if !publicKeysEqual(cert.PublicKey, key.Public()) {
		return nil, Error.Errorf("%s is not the key of %s", keyPath, certPath)
	}
	var chain []*x509.Certificate
	for _, c := range certs {
		if !selfSigned(c) {
			chain = append(chain, c)
		}
	}
	return &CA{cert: cert, key: key, chain: chain}, nil
}

func parseCertificates(data []byte) ([]*x509.Certificate, error) {
	var certs []*x509.Certificate
	for {
		var block *pem.Block
		block, data = pem.Decode(data)
		if block == nil {
			return certs, nil
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, err
		}
		certs = append(certs, cert)
	}
}

func selfSigned(cert *x509.Certificate) bool {
	return bytes.Equal(cert.RawIssuer, cert.RawSubject) && cert.CheckSignatureFrom(cert) == nil
}

// ServiceOptions configures IssueService.
type ServiceOptions struct {
	// DNSNames and IPs are the names other services dial to reach this one.
	// At least one is required.
	DNSNames []string
	IPs      []net.IP
	// KeyType defaults to KeyTypeECDSA.
	KeyType KeyType
	// Validity defaults to DefaultLeafValidity.
	Validity time.Duration
}

// IssueService issues the one certificate a service needs for mutual TLS in
// both directions, and writes it to dir as <service>.pem and
// <service>.key.pem.
//
// It is a server certificate for the names other services dial and a client
// certificate carrying the identity spiffe://aioz/<service>, so the same pair
// goes into grpcapi's tls.cert-file and grpcclient's. This is the house
// default; IssueServer and IssueClient are for a process that only serves or
// only calls.
func (ca *CA) IssueService(dir, service string, opts ServiceOptions) (Issued, error) {
	uri, err := tlsconfig.IdentityURI(service)
	if err != nil {
		return Issued{}, Error.Wrap(err)
	}
	if len(opts.DNSNames) == 0 && len(opts.IPs) == 0 {
		return Issued{}, Error.Errorf(
			"a service certificate needs at least one DNS name or IP; for a process that only calls, issue a client certificate")
	}
	return ca.issue(dir, service, opts.KeyType, opts.Validity, &x509.Certificate{
		Subject:     pkix.Name{CommonName: service},
		DNSNames:    opts.DNSNames,
		IPAddresses: opts.IPs,
		URIs:        []*url.URL{uri},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	})
}

// ServerOptions configures IssueServer.
type ServerOptions struct {
	// DNSNames and IPs are the names clients dial. At least one is required.
	DNSNames []string
	IPs      []net.IP
	// KeyType defaults to KeyTypeECDSA.
	KeyType KeyType
	// Validity defaults to DefaultLeafValidity.
	Validity time.Duration
}

// IssueServer issues a server certificate and writes it to dir as <name>.pem
// and <name>.key.pem.
func (ca *CA) IssueServer(dir, name string, opts ServerOptions) (Issued, error) {
	if len(opts.DNSNames) == 0 && len(opts.IPs) == 0 {
		return Issued{}, Error.Errorf("a server certificate needs at least one DNS name or IP")
	}
	cn := name
	if len(opts.DNSNames) > 0 {
		cn = opts.DNSNames[0]
	}
	return ca.issue(dir, name, opts.KeyType, opts.Validity, &x509.Certificate{
		Subject:     pkix.Name{CommonName: cn},
		DNSNames:    opts.DNSNames,
		IPAddresses: opts.IPs,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	})
}

// ClientOptions configures IssueClient.
type ClientOptions struct {
	// KeyType defaults to KeyTypeECDSA.
	KeyType KeyType
	// Validity defaults to DefaultLeafValidity.
	Validity time.Duration
}

// IssueClient issues a mutual-TLS client certificate for service and writes it
// to dir as <service>.pem and <service>.key.pem.
//
// The service name is carried as the URI SAN spiffe://aioz/<service>, which
// is what tlsconfig.Identity reads back and what a gRPC server's
// allowed-clients lists.
func (ca *CA) IssueClient(dir, service string, opts ClientOptions) (Issued, error) {
	uri, err := tlsconfig.IdentityURI(service)
	if err != nil {
		return Issued{}, Error.Wrap(err)
	}
	return ca.issue(dir, service, opts.KeyType, opts.Validity, &x509.Certificate{
		Subject:     pkix.Name{CommonName: service},
		URIs:        []*url.URL{uri},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	})
}

func (ca *CA) issue(
	dir, name string,
	kind KeyType,
	validity time.Duration,
	tmpl *x509.Certificate,
) (Issued, error) {
	if validity == 0 {
		validity = DefaultLeafValidity
	}
	now := time.Now()
	tmpl.NotBefore = now.Add(-backdate)
	tmpl.NotAfter = now.Add(validity)
	if err := ca.checkLifetime(tmpl); err != nil {
		return Issued{}, err
	}

	key, err := generateKey(kind)
	if err != nil {
		return Issued{}, err
	}
	serial, err := serialNumber()
	if err != nil {
		return Issued{}, err
	}
	tmpl.SerialNumber = serial
	tmpl.KeyUsage = x509.KeyUsageDigitalSignature
	if _, isRSA := key.(*rsa.PrivateKey); isRSA {
		// TLS 1.2 RSA key transport encrypts to the certificate key.
		tmpl.KeyUsage |= x509.KeyUsageKeyEncipherment
	}

	return write(dir, name, tmpl, ca.cert, key, ca.key, ca.chain)
}

func (ca *CA) checkLifetime(tmpl *x509.Certificate) error {
	if tmpl.NotAfter.After(ca.cert.NotAfter) {
		return Error.Errorf(
			"the certificate would outlive its CA, which expires at %s; shorten the validity or renew the CA",
			ca.cert.NotAfter.Format(time.RFC3339))
	}
	return nil
}

// write signs tmpl and writes the certificate, followed by chain, and its key:
// both files or neither.
func write(
	dir, name string,
	tmpl, parent *x509.Certificate,
	key, signer crypto.Signer,
	chain []*x509.Certificate,
) (Issued, error) {
	if err := checkName(name); err != nil {
		return Issued{}, err
	}
	certPath, keyPath := Paths(dir, name)
	for _, path := range []string{certPath, keyPath} {
		if keyfile.Exists(path) {
			return Issued{}, Error.Errorf("%s already exists; %w", path, keyfile.ErrExists)
		}
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, key.Public(), signer)
	if err != nil {
		return Issued{}, Error.Wrap(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return Issued{}, Error.Wrap(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return Issued{}, Error.Wrap(err)
	}

	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	if err := keyfile.WriteNew(dir, keyPath, keyPEM, 0o600); err != nil {
		return Issued{}, Error.Wrap(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	for _, c := range chain {
		certPEM = append(certPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})...)
	}
	if err := keyfile.WriteNew(dir, certPath, certPEM, 0o644); err != nil {
		// Both or neither: a key with no certificate is a file nobody can use
		// and somebody has to find and delete.
		_ = os.Remove(keyPath)
		return Issued{}, Error.Wrap(err)
	}
	return Issued{CertPath: certPath, KeyPath: keyPath, Cert: cert}, nil
}

func checkName(name string) error {
	switch {
	case !fileName.MatchString(name):
		return Error.Errorf(
			"name %q must be 1-64 characters of letters, digits, '.', '_' or '-'", name)
	case strings.HasPrefix(name, "."):
		return Error.Errorf("name %q must not start with '.'", name)
	case strings.HasSuffix(strings.ToLower(name), ".pem"), strings.HasSuffix(strings.ToLower(name), ".key"):
		return Error.Errorf("name %q must be the bare name, without an extension", name)
	}
	return nil
}

func generateKey(kind KeyType) (crypto.Signer, error) {
	switch kind {
	case "", KeyTypeECDSA:
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		return key, Error.Wrap(err)
	case KeyTypeRSA:
		key, err := rsa.GenerateKey(rand.Reader, rsaBits)
		return key, Error.Wrap(err)
	default:
		return nil, Error.Errorf("unknown key type %q; use %q or %q", kind, KeyTypeECDSA, KeyTypeRSA)
	}
}

// serialNumber is 128 random bits, as CA/Browser Forum practice asks for at
// least 64, so serials never collide and cannot be predicted.
func serialNumber() (*big.Int, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, Error.Wrap(err)
	}
	return serial, nil
}

func parseKey(data []byte) (crypto.Signer, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, Error.Errorf("no PEM private key")
	}
	var (
		key any
		err error
	)
	switch block.Type {
	case "PRIVATE KEY":
		key, err = x509.ParsePKCS8PrivateKey(block.Bytes)
	case "RSA PRIVATE KEY":
		key, err = x509.ParsePKCS1PrivateKey(block.Bytes)
	case "EC PRIVATE KEY":
		key, err = x509.ParseECPrivateKey(block.Bytes)
	default:
		return nil, Error.Errorf("unsupported PEM block %q", block.Type)
	}
	if err != nil {
		return nil, Error.Wrap(err)
	}
	signer, ok := key.(crypto.Signer)
	if !ok {
		return nil, Error.Errorf("key of type %T cannot sign", key)
	}
	return signer, nil
}

func publicKeysEqual(a, b crypto.PublicKey) bool {
	type equaler interface{ Equal(crypto.PublicKey) bool }
	ae, ok := a.(equaler)
	return ok && ae.Equal(b)
}
