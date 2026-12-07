package certgen_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"gitlab.internal/tuan.quang.tran/aioz-common/tlsconfig"
	"gitlab.internal/tuan.quang.tran/aioz-common/tlsconfig/certgen"
)

// Root -> intermediate -> service, with every server and client trusting the
// root alone: the intermediate travels in each service's <name>.pem.
func TestIntermediateIssuedServicesTrustOnlyTheRoot(t *testing.T) {
	dir := t.TempDir()
	root, rootFiles, err := certgen.NewCA(dir, "ca", certgen.CAOptions{})
	require.NoError(t, err)
	require.Equal(t, 1, root.Certificate().MaxPathLen)

	_, interFiles, err := root.IssueIntermediate(dir, "services-ca", certgen.IntermediateOptions{})
	require.NoError(t, err)
	require.True(t, interFiles.Cert.IsCA)
	require.True(t, interFiles.Cert.MaxPathLenZero)
	require.WithinDuration(t, time.Now().Add(certgen.DefaultIntermediateValidity), interFiles.Cert.NotAfter, time.Minute)

	// Day to day the intermediate is loaded from disk, as aiozkey does.
	inter, err := certgen.LoadCA(interFiles.CertPath, interFiles.KeyPath)
	require.NoError(t, err)

	invoice, err := inter.IssueService(dir, "invoice", certgen.ServiceOptions{DNSNames: []string{"invoice.internal"}})
	require.NoError(t, err)
	billing, err := inter.IssueService(dir, "billing", certgen.ServiceOptions{DNSNames: []string{"billing.internal"}})
	require.NoError(t, err)

	infos, err := certgen.Inspect(invoice.CertPath)
	require.NoError(t, err)
	require.Len(t, infos, 2, "leaf, then the intermediate")
	require.Equal(t, "invoice", infos[0].Identity)
	require.Equal(t, "CN=services-ca", infos[1].Subject)

	server, err := tlsconfig.Server(tlsconfig.Internal, tlsconfig.ServerConfig{
		CertFile: invoice.CertPath, KeyFile: invoice.KeyPath, ClientCAFile: rootFiles.CertPath,
	})
	require.NoError(t, err)
	client, err := tlsconfig.Client(tlsconfig.Internal, tlsconfig.ClientConfig{
		CAFile: rootFiles.CertPath, CertFile: billing.CertPath, KeyFile: billing.KeyPath,
		ServerName: "invoice.internal",
	})
	require.NoError(t, err)

	state := handshake(t, server, client)
	require.Len(t, state.PeerCertificates, 2)
	require.Len(t, state.VerifiedChains, 1)
	require.Len(t, state.VerifiedChains[0], 3, "billing, intermediate, root")
	caller, ok := tlsconfig.Identity(state.PeerCertificates[0])
	require.True(t, ok)
	require.Equal(t, "billing", caller)

	// A certificate the root signs directly still works beside them.
	worker, err := root.IssueClient(dir, "worker", certgen.ClientOptions{})
	require.NoError(t, err)
	infos, err = certgen.Inspect(worker.CertPath)
	require.NoError(t, err)
	require.Len(t, infos, 1, "nothing to append under a root")
}

func TestIntermediateLimits(t *testing.T) {
	dir := t.TempDir()
	root, _, err := certgen.NewCA(dir, "ca", certgen.CAOptions{Validity: 30 * 24 * time.Hour})
	require.NoError(t, err)

	_, _, err = root.IssueIntermediate(dir, "long", certgen.IntermediateOptions{})
	require.ErrorContains(t, err, "outlive its CA")

	inter, _, err := root.IssueIntermediate(dir, "services-ca", certgen.IntermediateOptions{Validity: 7 * 24 * time.Hour})
	require.NoError(t, err)

	// An intermediate signs service certificates only.
	_, _, err = inter.IssueIntermediate(dir, "deeper", certgen.IntermediateOptions{Validity: time.Hour})
	require.ErrorContains(t, err, "path length zero")
	require.NoFileExists(t, filepath.Join(dir, "deeper.pem"))
}

// A root made before path length one cannot sign an intermediate, and says so.
func TestPathLengthZeroRootRefusesIntermediate(t *testing.T) {
	dir := t.TempDir()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "old root"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		MaxPathLenZero:        true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)

	certPath, keyPath := certgen.Paths(dir, "old")
	require.NoError(t, os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644))
	require.NoError(t, os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600))

	old, err := certgen.LoadCA(certPath, keyPath)
	require.NoError(t, err)
	_, _, err = old.IssueIntermediate(dir, "services-ca", certgen.IntermediateOptions{Validity: time.Hour})
	require.ErrorContains(t, err, "path length zero")

	// It still issues service certificates.
	_, err = old.IssueClient(dir, "worker", certgen.ClientOptions{Validity: time.Hour})
	require.NoError(t, err)
}
