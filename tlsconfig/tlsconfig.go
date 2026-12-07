// Package tlsconfig builds the *tls.Config every aioz-common client and server
// uses, so the TLS policy lives in one place instead of in each package that
// opens a connection.
//
// # Why one place
//
// The policy is mostly about what not to set. Go offers the hybrid
// post-quantum key exchanges (X25519MLKEM768 and, from Go 1.26,
// SecP256r1MLKEM768 and SecP384r1MLKEM1024) only while
// tls.Config.CurvePreferences is empty. A package that sets it - to "harden"
// TLS, say - silently turns post-quantum off, and traffic recorded today can
// then be decrypted by a quantum computer later. Building every config here is
// how that stays true.
//
// # Two policies
//
// [Internal] is for connections whose both ends we run: our gRPC services,
// redis, rabbitmq. It requires TLS 1.3. With mutual TLS - a server that asks
// for client certificates, or a client that presents one - it also allows only
// the post-quantum hybrid key exchanges, because then both ends are ours and
// both are Go.
//
// [Public] is for connections to or from parties we do not control. It accepts
// TLS 1.2 and keeps Go's default key exchanges: post-quantum is preferred, and
// a peer that cannot do it still connects. TLS 1.3 signs the whole handshake,
// so keeping the classical groups does not let an attacker downgrade a peer
// that can do post-quantum.
//
// # Certificates
//
// Certificate files are read at construction, so a missing file, a key that
// does not match its certificate, an expired certificate or a CA file with no
// certificate in it fails the process at startup rather than on the first
// call. After that they are re-read when they change on disk, so a rotation by
// cert-manager, Vault or aiozkey needs no restart.
package tlsconfig

import (
	"crypto/tls"
	"crypto/x509"
	"os"

	"github.com/spacemonkeygo/monkit/v3"
	"github.com/zeebo/errs/v2"
)

// Error tags every failure this package produces.
var Error = errs.Tag("tlsconfig")

var mon = monkit.Package()

// Policy is how strict a connection is about the TLS version and key exchange.
type Policy int

const (
	// Internal requires TLS 1.3, and post-quantum key exchange with mutual
	// TLS. For connections whose both ends we run.
	Internal Policy = iota + 1

	// Public accepts TLS 1.2 and Go's default key exchanges. For connections
	// to or from parties we do not control.
	Public
)

func (p Policy) String() string {
	switch p {
	case Internal:
		return "internal"
	case Public:
		return "public"
	default:
		return "unknown"
	}
}

func (p Policy) minVersion() (uint16, error) {
	switch p {
	case Internal:
		return tls.VersionTLS13, nil
	case Public:
		return tls.VersionTLS12, nil
	default:
		return 0, Error.Errorf("unknown policy %d", int(p))
	}
}

// pqGroups are the key exchanges Internal allows with mutual TLS: the hybrids,
// each of which stays as strong as its classical half if ML-KEM is ever broken.
// Pure ML-KEM is left out for exactly that reason.
var pqGroups = []tls.CurveID{
	tls.X25519MLKEM768,
	tls.SecP256r1MLKEM768,
	tls.SecP384r1MLKEM1024,
}

// IsPostQuantum reports whether a negotiated key exchange is post-quantum.
//
// Go 1.27's pure MLKEM1024 is not listed: this module targets Go 1.26, and
// nothing here enables it.
func IsPostQuantum(group tls.CurveID) bool {
	switch group {
	case tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024:
		return true
	default:
		return false
	}
}

// ServerConfig is the certificate material for a TLS server.
type ServerConfig struct {
	CertFile string `help:"PEM certificate chain the server presents" default:""`
	KeyFile  string `help:"PEM private key for cert-file"             default:""`

	// ClientCAFile turns on mutual TLS: every client must present a
	// certificate that chains to one of these CAs.
	ClientCAFile string `help:"PEM CA bundle client certificates must chain to; set it to require mutual TLS" default:""`
}

// MutualTLS reports whether the server requires client certificates.
func (c ServerConfig) MutualTLS() bool { return c.ClientCAFile != "" }

// ClientConfig is the certificate material for a TLS client.
type ClientConfig struct {
	// CAFile replaces the system roots; empty trusts the system roots, which
	// is what a public server needs and an internal CA does not.
	CAFile string `help:"PEM CA bundle the server certificate must chain to; empty uses the system roots" default:""`

	// CertFile and KeyFile are the client's own identity for mutual TLS.
	CertFile string `help:"PEM client certificate chain for mutual TLS" default:""`
	KeyFile  string `help:"PEM private key for cert-file"               default:""`

	ServerName string `help:"name the server certificate must carry; empty uses the host being dialed" default:""`

	SkipVerify bool `help:"do not verify the server certificate; test use only" default:"false" hidden:"true"`
}

// MutualTLS reports whether the client presents a certificate.
func (c ClientConfig) MutualTLS() bool { return c.CertFile != "" }

// Server returns the *tls.Config for a server.
func Server(policy Policy, config ServerConfig) (*tls.Config, error) {
	minVersion, err := policy.minVersion()
	if err != nil {
		return nil, err
	}
	if config.CertFile == "" || config.KeyFile == "" {
		return nil, Error.Errorf("a server needs both cert-file and key-file")
	}

	pair, err := newKeyPair(config.CertFile, config.KeyFile)
	if err != nil {
		return nil, err
	}

	out := &tls.Config{
		MinVersion: minVersion,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return pair.get(), nil
		},
	}

	if config.MutualTLS() {
		pool, err := loadPool(config.ClientCAFile)
		if err != nil {
			return nil, err
		}
		out.ClientCAs = pool
		out.ClientAuth = tls.RequireAndVerifyClientCert
		if policy == Internal {
			out.CurvePreferences = pqGroups
		}
	}
	return out, nil
}

// Client returns the *tls.Config for a client.
func Client(policy Policy, config ClientConfig) (*tls.Config, error) {
	minVersion, err := policy.minVersion()
	if err != nil {
		return nil, err
	}
	if (config.CertFile == "") != (config.KeyFile == "") {
		return nil, Error.Errorf("cert-file and key-file must be set together")
	}

	out := &tls.Config{
		MinVersion:         minVersion,
		ServerName:         config.ServerName,
		InsecureSkipVerify: config.SkipVerify, //nolint:gosec // hidden, test-only flag
	}

	if config.CAFile != "" {
		pool, err := loadPool(config.CAFile)
		if err != nil {
			return nil, err
		}
		out.RootCAs = pool
	}

	if config.MutualTLS() {
		pair, err := newKeyPair(config.CertFile, config.KeyFile)
		if err != nil {
			return nil, err
		}
		out.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			return pair.get(), nil
		}
		if policy == Internal {
			out.CurvePreferences = pqGroups
		}
	}
	return out, nil
}

// loadPool reads a PEM CA bundle. A file with no certificate in it is an
// error: an empty pool trusts nothing, and the failure would otherwise surface
// as every handshake failing with "unknown authority".
func loadPool(path string) (*x509.CertPool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, Error.Errorf("reading CA file: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		return nil, Error.Errorf("CA file %s holds no PEM certificate", path)
	}
	return pool, nil
}
