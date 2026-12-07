package main_test

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"gitlab.internal/tuan.quang.tran/aioz-common/tlsconfig"
)

// What an operator does: make a CA, a server and a client certificate, and
// point a mutual-TLS server and client at the files.
func TestTLSFilesCompleteAMutualTLSHandshake(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "tls")

	_, stderr, code := run(t, "tls", "ca", "--dir", dir)
	require.Zero(t, code, stderr)
	ca := filepath.Join(dir, "ca.pem")

	stdout, stderr, code := run(t, "tls", "server", "--ca", ca, "--dir", dir,
		"--name", "invoice", "--dns", "invoice.internal", "--ip", "127.0.0.1")
	require.Zero(t, code, stderr)
	require.Contains(t, stdout, "dns:       invoice.internal")
	require.Contains(t, stdout, "ip:        127.0.0.1")

	stdout, stderr, code = run(t, "tls", "client", "--ca", ca, "--dir", dir, "--name", "billing")
	require.Zero(t, code, stderr)
	require.Contains(t, stdout, "identity:  billing")

	server, err := tlsconfig.Server(tlsconfig.Internal, tlsconfig.ServerConfig{
		CertFile:     filepath.Join(dir, "invoice.pem"),
		KeyFile:      filepath.Join(dir, "invoice.key.pem"),
		ClientCAFile: ca,
	})
	require.NoError(t, err)
	client, err := tlsconfig.Client(tlsconfig.Internal, tlsconfig.ClientConfig{
		CAFile:     ca,
		CertFile:   filepath.Join(dir, "billing.pem"),
		KeyFile:    filepath.Join(dir, "billing.key.pem"),
		ServerName: "invoice.internal",
	})
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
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

	identity, ok := tlsconfig.Identity(serverConn.ConnectionState().PeerCertificates[0])
	require.True(t, ok)
	require.Equal(t, "billing", identity)
}

func TestTLSRefusesToOverwrite(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	_, stderr, code := run(t, "tls", "ca", "--dir", dir)
	require.Zero(t, code, stderr)

	_, stderr, code = run(t, "tls", "ca", "--dir", dir)
	require.NotZero(t, code)
	require.Contains(t, stderr, "refusing to overwrite a key")
}

func TestTLSServerNeedsAName(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	_, stderr, code := run(t, "tls", "ca", "--dir", dir)
	require.Zero(t, code, stderr)

	_, stderr, code = run(t, "tls", "server", "--ca", filepath.Join(dir, "ca.pem"), "--dir", dir, "--name", "x")
	require.NotZero(t, code)
	require.Contains(t, stderr, "at least one DNS name or IP")
}

func TestTLSInspect(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	_, stderr, code := run(t, "tls", "ca", "--dir", dir, "--common-name", "aioz dev CA", "--type", "rsa")
	require.Zero(t, code, stderr)

	stdout, stderr, code := run(t, "tls", "inspect", filepath.Join(dir, "ca.pem"))
	require.Zero(t, code, stderr)
	require.Contains(t, stdout, "subject:   CN=aioz dev CA")
	require.Contains(t, stdout, "key:       RSA-3072")
	require.Contains(t, stdout, "ca:        true")
}

// The house default: one certificate per service, used to serve and to call.
func TestTLSServiceCertificateServesAndCalls(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "tls")

	_, stderr, code := run(t, "tls", "ca", "--dir", dir)
	require.Zero(t, code, stderr)
	ca := filepath.Join(dir, "ca.pem")

	stdout, stderr, code := run(t, "tls", "service", "--ca", ca, "--dir", dir,
		"--name", "invoice", "--dns", "invoice.internal")
	require.Zero(t, code, stderr)
	require.Contains(t, stdout, "identity:  invoice")
	require.Contains(t, stdout, "dns:       invoice.internal")

	cert, key := filepath.Join(dir, "invoice.pem"), filepath.Join(dir, "invoice.key.pem")
	_, err := tlsconfig.Server(tlsconfig.Internal, tlsconfig.ServerConfig{CertFile: cert, KeyFile: key, ClientCAFile: ca})
	require.NoError(t, err)
	_, err = tlsconfig.Client(tlsconfig.Internal, tlsconfig.ClientConfig{CAFile: ca, CertFile: cert, KeyFile: key})
	require.NoError(t, err)

	_, stderr, code = run(t, "tls", "service", "--ca", ca, "--dir", dir, "--name", "worker")
	require.NotZero(t, code)
	require.Contains(t, stderr, "at least one DNS name or IP")
}

// Root signs an intermediate once; the intermediate issues the services, and
// they still trust only the root.
func TestTLSIntermediateIssuesServices(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "tls")

	_, stderr, code := run(t, "tls", "ca", "--dir", dir)
	require.Zero(t, code, stderr)
	ca := filepath.Join(dir, "ca.pem")

	stdout, stderr, code := run(t, "tls", "intermediate", "--ca", ca, "--dir", dir, "--name", "services-ca")
	require.Zero(t, code, stderr)
	require.Contains(t, stdout, "ca:        true")
	inter := filepath.Join(dir, "services-ca.pem")

	for _, name := range []string{"invoice", "billing"} {
		_, stderr, code = run(t, "tls", "service", "--ca", inter, "--dir", dir,
			"--name", name, "--dns", name+".internal")
		require.Zero(t, code, stderr)
	}

	stdout, stderr, code = run(t, "tls", "inspect", filepath.Join(dir, "invoice.pem"))
	require.Zero(t, code, stderr)
	require.Contains(t, stdout, "subject:   CN=services-ca", "the intermediate follows the leaf")

	server, err := tlsconfig.Server(tlsconfig.Internal, tlsconfig.ServerConfig{
		CertFile: filepath.Join(dir, "invoice.pem"), KeyFile: filepath.Join(dir, "invoice.key.pem"),
		ClientCAFile: ca,
	})
	require.NoError(t, err)
	client, err := tlsconfig.Client(tlsconfig.Internal, tlsconfig.ClientConfig{
		CAFile: ca, CertFile: filepath.Join(dir, "billing.pem"), KeyFile: filepath.Join(dir, "billing.key.pem"),
		ServerName: "invoice.internal",
	})
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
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
	identity, ok := tlsconfig.Identity(serverConn.ConnectionState().PeerCertificates[0])
	require.True(t, ok)
	require.Equal(t, "billing", identity)

	// The intermediate cannot make another CA.
	_, stderr, code = run(t, "tls", "intermediate", "--ca", inter, "--dir", dir, "--name", "deeper")
	require.NotZero(t, code)
	require.Contains(t, stderr, "path length zero")
}
