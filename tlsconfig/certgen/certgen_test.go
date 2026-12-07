package certgen_test

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"gitlab.internal/tuan.quang.tran/aioz-common/internal/keyfile"
	"gitlab.internal/tuan.quang.tran/aioz-common/tlsconfig"
	"gitlab.internal/tuan.quang.tran/aioz-common/tlsconfig/certgen"
)

// The point of the package: what it writes, tlsconfig loads, and a mutual-TLS
// handshake between the two names the client.
func TestIssuedCertificatesCompleteAMutualTLSHandshake(t *testing.T) {
	dir := t.TempDir()

	ca, caFiles, err := certgen.NewCA(dir, "ca", certgen.CAOptions{})
	require.NoError(t, err)
	server, err := ca.IssueServer(dir, "server", certgen.ServerOptions{DNSNames: []string{"svc.internal"}})
	require.NoError(t, err)
	client, err := ca.IssueClient(dir, "billing", certgen.ClientOptions{})
	require.NoError(t, err)

	serverTLS, err := tlsconfig.Server(tlsconfig.Internal, tlsconfig.ServerConfig{
		CertFile: server.CertPath, KeyFile: server.KeyPath, ClientCAFile: caFiles.CertPath,
	})
	require.NoError(t, err)
	clientTLS, err := tlsconfig.Client(tlsconfig.Internal, tlsconfig.ClientConfig{
		CAFile: caFiles.CertPath, CertFile: client.CertPath, KeyFile: client.KeyPath,
		ServerName: "svc.internal",
	})
	require.NoError(t, err)

	state := handshake(t, serverTLS, clientTLS)
	require.Equal(t, tls.X25519MLKEM768, state.CurveID)
	require.Len(t, state.PeerCertificates, 1)

	identity, ok := tlsconfig.Identity(client.Cert)
	require.True(t, ok)
	require.Equal(t, "billing", identity)
}

// handshake returns the server's view, which is where the client certificate
// is seen.
func handshake(t *testing.T, server, client *tls.Config) tls.ConnectionState {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	a, b := net.Pipe()
	defer func() { _ = a.Close() }()
	defer func() { _ = b.Close() }()
	serverConn, clientConn := tls.Server(a, server), tls.Client(b, client)

	clientErr := make(chan error, 1)
	go func() {
		err := clientConn.HandshakeContext(ctx)
		if err == nil {
			go func() { _, _ = io.Copy(io.Discard, clientConn) }()
		}
		clientErr <- err
	}()
	require.NoError(t, serverConn.HandshakeContext(ctx))
	require.NoError(t, <-clientErr)
	return serverConn.ConnectionState()
}

func TestFilesAndModes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tls")
	_, issued, err := certgen.NewCA(dir, "ca", certgen.CAOptions{})
	require.NoError(t, err)

	require.Equal(t, filepath.Join(dir, "ca.pem"), issued.CertPath)
	require.Equal(t, filepath.Join(dir, "ca.key.pem"), issued.KeyPath)

	for path, mode := range map[string]os.FileMode{
		dir:             0o700 | os.ModeDir,
		issued.CertPath: 0o644,
		issued.KeyPath:  0o600,
	} {
		info, err := os.Stat(path)
		require.NoError(t, err)
		require.Equal(t, mode, info.Mode(), path)
	}
}

func TestAnExistingFileIsNeverOverwritten(t *testing.T) {
	dir := t.TempDir()
	ca, _, err := certgen.NewCA(dir, "ca", certgen.CAOptions{})
	require.NoError(t, err)

	_, _, err = certgen.NewCA(dir, "ca", certgen.CAOptions{})
	require.True(t, errors.Is(err, keyfile.ErrExists), "%v", err)

	// Only the key is there: the run is refused before anything is written,
	// so the stray key is untouched and no certificate appears beside it.
	stray := []byte("not mine to replace")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "web.key.pem"), stray, 0o600))
	_, err = ca.IssueServer(dir, "web", certgen.ServerOptions{DNSNames: []string{"web"}})
	require.True(t, errors.Is(err, keyfile.ErrExists), "%v", err)

	got, err := os.ReadFile(filepath.Join(dir, "web.key.pem"))
	require.NoError(t, err)
	require.Equal(t, stray, got)
	require.NoFileExists(t, filepath.Join(dir, "web.pem"))
}

func TestLoadCA(t *testing.T) {
	dir := t.TempDir()
	ca, files, err := certgen.NewCA(dir, "ca", certgen.CAOptions{KeyType: certgen.KeyTypeRSA})
	require.NoError(t, err)

	loaded, err := certgen.LoadCA(files.CertPath, files.KeyPath)
	require.NoError(t, err)
	require.True(t, ca.Certificate().Equal(loaded.Certificate()))

	issued, err := loaded.IssueClient(dir, "worker", certgen.ClientOptions{})
	require.NoError(t, err)
	require.NoError(t, issued.Cert.CheckSignatureFrom(ca.Certificate()))

	// A key that is not the CA's.
	_, other, err := certgen.NewCA(dir, "other", certgen.CAOptions{})
	require.NoError(t, err)
	_, err = certgen.LoadCA(files.CertPath, other.KeyPath)
	require.Error(t, err)

	// A leaf is not a CA.
	_, err = certgen.LoadCA(issued.CertPath, issued.KeyPath)
	require.Error(t, err)
}

func TestRefusals(t *testing.T) {
	dir := t.TempDir()
	ca, _, err := certgen.NewCA(dir, "ca", certgen.CAOptions{Validity: 30 * 24 * time.Hour})
	require.NoError(t, err)

	_, err = ca.IssueServer(dir, "nameless", certgen.ServerOptions{})
	require.Error(t, err, "a server certificate with no name")

	_, err = ca.IssueServer(dir, "long", certgen.ServerOptions{
		DNSNames: []string{"svc"}, Validity: 60 * 24 * time.Hour,
	})
	require.ErrorContains(t, err, "outlive its CA")

	_, err = ca.IssueClient(dir, "Billing_Service", certgen.ClientOptions{})
	require.Error(t, err, "a service name that is not a DNS label")

	_, err = ca.IssueServer(dir, "server.pem", certgen.ServerOptions{DNSNames: []string{"svc"}})
	require.Error(t, err, "a file name rather than a bare name")

	_, _, err = certgen.NewCA(dir, "ed", certgen.CAOptions{KeyType: "ed25519"})
	require.Error(t, err)

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 2, "only the CA's two files: a refusal writes nothing")
}

func TestInspect(t *testing.T) {
	dir := t.TempDir()
	ca, _, err := certgen.NewCA(dir, "ca", certgen.CAOptions{CommonName: "aioz dev CA"})
	require.NoError(t, err)
	server, err := ca.IssueServer(dir, "server", certgen.ServerOptions{
		DNSNames: []string{"svc.internal"}, IPs: []net.IP{net.IPv4(10, 0, 0, 7)},
	})
	require.NoError(t, err)
	client, err := ca.IssueClient(dir, "billing", certgen.ClientOptions{})
	require.NoError(t, err)

	infos, err := certgen.Inspect(server.CertPath)
	require.NoError(t, err)
	require.Len(t, infos, 1)
	require.Equal(t, "CN=aioz dev CA", infos[0].Issuer)
	require.Equal(t, "ECDSA P-256", infos[0].KeyType)
	require.Equal(t, []string{"svc.internal"}, infos[0].DNSNames)
	require.Equal(t, []string{"10.0.0.7"}, infos[0].IPs)
	require.Empty(t, infos[0].Identity)
	require.WithinDuration(t, time.Now().Add(certgen.DefaultLeafValidity), infos[0].NotAfter, time.Minute)

	infos, err = certgen.Inspect(client.CertPath)
	require.NoError(t, err)
	require.Equal(t, "billing", infos[0].Identity)
	require.Equal(t, []string{"spiffe://aioz/billing"}, infos[0].URIs)

	_, err = certgen.Inspect(client.KeyPath)
	require.Error(t, err)
}

// One pair per service: it serves to a peer and calls that peer, and both
// ends read each other's identity from it.
func TestServiceCertificateWorksInBothDirections(t *testing.T) {
	dir := t.TempDir()
	ca, caFiles, err := certgen.NewCA(dir, "ca", certgen.CAOptions{})
	require.NoError(t, err)

	invoice, err := ca.IssueService(dir, "invoice", certgen.ServiceOptions{DNSNames: []string{"invoice.internal"}})
	require.NoError(t, err)
	billing, err := ca.IssueService(dir, "billing", certgen.ServiceOptions{DNSNames: []string{"billing.internal"}})
	require.NoError(t, err)

	pair := func(serverSide, clientSide certgen.Issued, serverName string) {
		t.Helper()
		server, err := tlsconfig.Server(tlsconfig.Internal, tlsconfig.ServerConfig{
			CertFile: serverSide.CertPath, KeyFile: serverSide.KeyPath, ClientCAFile: caFiles.CertPath,
		})
		require.NoError(t, err)
		client, err := tlsconfig.Client(tlsconfig.Internal, tlsconfig.ClientConfig{
			CAFile: caFiles.CertPath, CertFile: clientSide.CertPath, KeyFile: clientSide.KeyPath,
			ServerName: serverName,
		})
		require.NoError(t, err)

		state := handshake(t, server, client)
		caller, ok := tlsconfig.Identity(state.PeerCertificates[0])
		require.True(t, ok)
		require.Equal(t, clientSide.Cert.Subject.CommonName, caller)
	}
	pair(invoice, billing, "invoice.internal") // billing calls invoice
	pair(billing, invoice, "billing.internal") // and invoice calls billing

	infos, err := certgen.Inspect(invoice.CertPath)
	require.NoError(t, err)
	require.Equal(t, "invoice", infos[0].Identity)
	require.Equal(t, []string{"invoice.internal"}, infos[0].DNSNames)

	_, err = ca.IssueService(dir, "worker", certgen.ServiceOptions{})
	require.ErrorContains(t, err, "at least one DNS name or IP")
	_, err = ca.IssueService(dir, "Not_A_Label", certgen.ServiceOptions{DNSNames: []string{"x"}})
	require.Error(t, err)
}
