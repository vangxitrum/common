package certgen

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"time"

	"gitlab.internal/tuan.quang.tran/aioz-common/tlsconfig"
)

// Info is what Inspect reports about one certificate.
type Info struct {
	Subject   string
	Issuer    string
	Serial    string
	NotBefore time.Time
	NotAfter  time.Time
	IsCA      bool
	KeyType   string
	DNSNames  []string
	IPs       []string
	URIs      []string
	// Identity is the service name of a mutual-TLS client certificate, read
	// the way a gRPC server reads it; empty for any other certificate.
	Identity string
}

// Inspect reads every certificate in a PEM file, in order.
func Inspect(path string) ([]Info, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, Error.Wrap(err)
	}

	var out []Info
	for {
		var block *pem.Block
		block, data = pem.Decode(data)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, Error.Errorf("%s: %w", path, err)
		}
		out = append(out, describe(cert))
	}
	if len(out) == 0 {
		return nil, Error.Errorf("%s holds no PEM certificate", path)
	}
	return out, nil
}

func describe(cert *x509.Certificate) Info {
	info := Info{
		Subject:   cert.Subject.String(),
		Issuer:    cert.Issuer.String(),
		Serial:    fmt.Sprintf("%x", cert.SerialNumber),
		NotBefore: cert.NotBefore,
		NotAfter:  cert.NotAfter,
		IsCA:      cert.IsCA,
		KeyType:   keyType(cert),
		DNSNames:  cert.DNSNames,
	}
	for _, ip := range cert.IPAddresses {
		info.IPs = append(info.IPs, ip.String())
	}
	for _, uri := range cert.URIs {
		info.URIs = append(info.URIs, uri.String())
	}
	if identity, ok := tlsconfig.Identity(cert); ok {
		info.Identity = identity
	}
	return info
}

func keyType(cert *x509.Certificate) string {
	switch pub := cert.PublicKey.(type) {
	case *ecdsa.PublicKey:
		return "ECDSA " + pub.Curve.Params().Name
	case *rsa.PublicKey:
		return fmt.Sprintf("RSA-%d", pub.N.BitLen())
	case ed25519.PublicKey:
		return "Ed25519"
	default:
		return cert.PublicKeyAlgorithm.String()
	}
}
