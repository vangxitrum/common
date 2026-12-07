package tlsconfig_test

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"gitlab.internal/tuan.quang.tran/aioz-common/tlsconfig"
)

// handshake runs one TLS handshake over an in-memory pipe and returns what the
// client saw, or the first error either side hit.
func handshake(t *testing.T, server, client *tls.Config) (tls.ConnectionState, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	serverConn, clientConn := net.Pipe()
	defer func() { _ = serverConn.Close() }()
	defer func() { _ = clientConn.Close() }()

	if client.ServerName == "" && !client.InsecureSkipVerify {
		client = client.Clone()
		client.ServerName = "localhost"
	}

	serverTLS := tls.Server(serverConn, server)
	clientTLS := tls.Client(clientConn, client)

	serverErr := make(chan error, 1)
	go func() {
		err := serverTLS.HandshakeContext(ctx)
		if err != nil {
			// Unblock a client still waiting for the server's next flight.
			_ = serverConn.Close()
		}
		serverErr <- err
	}()

	clientErr := clientTLS.HandshakeContext(ctx)
	if clientErr != nil {
		_ = clientConn.Close()
	} else {
		// In TLS 1.3 the client is done before the server has checked its
		// certificate. net.Pipe is unbuffered, so read whatever the server
		// sends next - a rejection alert - or the server blocks writing it.
		go func() { _, _ = io.Copy(io.Discard, clientTLS) }()
	}
	if err := <-serverErr; err != nil {
		return tls.ConnectionState{}, err
	}
	if clientErr != nil {
		return tls.ConnectionState{}, clientErr
	}
	return clientTLS.ConnectionState(), nil
}

type pki struct {
	ca                    *testCA
	serverCert, serverKey string
	clientCert, clientKey string
}

func newPKI(t *testing.T) pki {
	t.Helper()
	ca := newTestCA(t)
	serverCert, serverKey := ca.issue(leafOptions{name: "server"})
	clientCert, clientKey := ca.issue(leafOptions{name: "client", client: true, serial: 3})
	return pki{ca, serverCert, serverKey, clientCert, clientKey}
}

func (p pki) mtlsServer(t *testing.T, policy tlsconfig.Policy) *tls.Config {
	t.Helper()
	config, err := tlsconfig.Server(policy, tlsconfig.ServerConfig{
		CertFile: p.serverCert, KeyFile: p.serverKey, ClientCAFile: p.ca.file,
	})
	require.NoError(t, err)
	return config
}

func (p pki) mtlsClient(t *testing.T, policy tlsconfig.Policy) *tls.Config {
	t.Helper()
	config, err := tlsconfig.Client(policy, tlsconfig.ClientConfig{
		CAFile: p.ca.file, CertFile: p.clientCert, KeyFile: p.clientKey,
	})
	require.NoError(t, err)
	return config
}

func TestInternalMutualTLSNegotiatesPostQuantum(t *testing.T) {
	p := newPKI(t)

	state, err := handshake(t, p.mtlsServer(t, tlsconfig.Internal), p.mtlsClient(t, tlsconfig.Internal))
	require.NoError(t, err)

	require.Equal(t, uint16(tls.VersionTLS13), state.Version)
	require.Equal(t, tls.X25519MLKEM768, state.CurveID)
	require.Equal(t, tlsconfig.Connection{Version: "1.3", Group: "pq"}, tlsconfig.Describe(state))
}

func TestInternalMutualTLSRefusesClassicalKeyExchange(t *testing.T) {
	p := newPKI(t)

	client := p.mtlsClient(t, tlsconfig.Internal)
	client.CurvePreferences = []tls.CurveID{tls.X25519}

	_, err := handshake(t, p.mtlsServer(t, tlsconfig.Internal), client)
	require.Error(t, err)
}

func TestInternalRefusesTLS12(t *testing.T) {
	p := newPKI(t)

	server, err := tlsconfig.Server(tlsconfig.Internal, tlsconfig.ServerConfig{
		CertFile: p.serverCert, KeyFile: p.serverKey,
	})
	require.NoError(t, err)

	client, err := tlsconfig.Client(tlsconfig.Public, tlsconfig.ClientConfig{CAFile: p.ca.file})
	require.NoError(t, err)
	client.MaxVersion = tls.VersionTLS12

	_, err = handshake(t, server, client)
	require.Error(t, err)
}

func TestInternalWithoutMutualTLSKeepsDefaultGroups(t *testing.T) {
	// redis and rabbitmq: TLS 1.3 is required, but the server's TLS stack
	// may not do ML-KEM yet, so the classical groups stay allowed.
	p := newPKI(t)

	client, err := tlsconfig.Client(tlsconfig.Internal, tlsconfig.ClientConfig{CAFile: p.ca.file})
	require.NoError(t, err)
	require.Empty(t, client.CurvePreferences)
	require.Equal(t, uint16(tls.VersionTLS13), client.MinVersion)

	classicalServer, err := tlsconfig.Server(tlsconfig.Public, tlsconfig.ServerConfig{
		CertFile: p.serverCert, KeyFile: p.serverKey,
	})
	require.NoError(t, err)
	classicalServer.CurvePreferences = []tls.CurveID{tls.X25519}

	state, err := handshake(t, classicalServer, client)
	require.NoError(t, err)
	require.Equal(t, tlsconfig.Connection{Version: "1.3", Group: "classical"}, tlsconfig.Describe(state))
}

func TestPublicAcceptsTLS12(t *testing.T) {
	p := newPKI(t)

	server, err := tlsconfig.Server(tlsconfig.Public, tlsconfig.ServerConfig{
		CertFile: p.serverCert, KeyFile: p.serverKey,
	})
	require.NoError(t, err)
	require.Empty(t, server.CurvePreferences)

	client, err := tlsconfig.Client(tlsconfig.Public, tlsconfig.ClientConfig{CAFile: p.ca.file})
	require.NoError(t, err)
	client.MaxVersion = tls.VersionTLS12

	state, err := handshake(t, server, client)
	require.NoError(t, err)
	require.Equal(t, "1.2", tlsconfig.Describe(state).Version)
}

func TestPublicPrefersPostQuantum(t *testing.T) {
	p := newPKI(t)

	server, err := tlsconfig.Server(tlsconfig.Public, tlsconfig.ServerConfig{
		CertFile: p.serverCert, KeyFile: p.serverKey,
	})
	require.NoError(t, err)
	client, err := tlsconfig.Client(tlsconfig.Public, tlsconfig.ClientConfig{CAFile: p.ca.file})
	require.NoError(t, err)

	state, err := handshake(t, server, client)
	require.NoError(t, err)
	require.True(t, tlsconfig.IsPostQuantum(state.CurveID), "negotiated %s", state.CurveID)
}

func TestMutualTLSRequiresClientCertificate(t *testing.T) {
	p := newPKI(t)

	client, err := tlsconfig.Client(tlsconfig.Internal, tlsconfig.ClientConfig{CAFile: p.ca.file})
	require.NoError(t, err)

	_, err = handshake(t, p.mtlsServer(t, tlsconfig.Internal), client)
	require.Error(t, err)
}

func TestMutualTLSRefusesClientFromAnotherCA(t *testing.T) {
	p := newPKI(t)
	other := newTestCA(t)
	cert, key := other.issue(leafOptions{name: "intruder", client: true})

	client, err := tlsconfig.Client(tlsconfig.Internal, tlsconfig.ClientConfig{
		CAFile: p.ca.file, CertFile: cert, KeyFile: key,
	})
	require.NoError(t, err)

	_, err = handshake(t, p.mtlsServer(t, tlsconfig.Internal), client)
	require.Error(t, err)
}

func TestStartupFailures(t *testing.T) {
	p := newPKI(t)
	expiredCert, expiredKey := p.ca.issue(leafOptions{
		name:      "expired",
		notBefore: time.Now().Add(-2 * time.Hour),
		notAfter:  time.Now().Add(-time.Hour),
		serial:    4,
	})
	futureCert, futureKey := p.ca.issue(leafOptions{
		name:      "future",
		notBefore: time.Now().Add(time.Hour),
		notAfter:  time.Now().Add(2 * time.Hour),
		serial:    5,
	})
	notPEM := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(notPEM, []byte("not a certificate"), 0o600))

	for name, config := range map[string]tlsconfig.ServerConfig{
		"no files":              {},
		"missing cert":          {CertFile: filepath.Join(t.TempDir(), "nope.pem"), KeyFile: p.serverKey},
		"key of another cert":   {CertFile: p.serverCert, KeyFile: p.clientKey},
		"expired":               {CertFile: expiredCert, KeyFile: expiredKey},
		"not yet valid":         {CertFile: futureCert, KeyFile: futureKey},
		"client CA not PEM":     {CertFile: p.serverCert, KeyFile: p.serverKey, ClientCAFile: notPEM},
		"client CA not present": {CertFile: p.serverCert, KeyFile: p.serverKey, ClientCAFile: filepath.Join(t.TempDir(), "x")},
	} {
		t.Run("server/"+name, func(t *testing.T) {
			_, err := tlsconfig.Server(tlsconfig.Internal, config)
			require.Error(t, err)
		})
	}

	for name, config := range map[string]tlsconfig.ClientConfig{
		"cert without key": {CertFile: p.clientCert},
		"key without cert": {KeyFile: p.clientKey},
		"CA not PEM":       {CAFile: notPEM},
	} {
		t.Run("client/"+name, func(t *testing.T) {
			_, err := tlsconfig.Client(tlsconfig.Internal, config)
			require.Error(t, err)
		})
	}

	_, err := tlsconfig.Client(tlsconfig.Policy(0), tlsconfig.ClientConfig{})
	require.Error(t, err)
}

func TestDescribe(t *testing.T) {
	require.Equal(t, tlsconfig.Connection{Version: "1.2", Group: "none"},
		tlsconfig.Describe(tls.ConnectionState{Version: tls.VersionTLS12}))
	require.Equal(t, tlsconfig.Connection{Version: "unknown", Group: "classical"},
		tlsconfig.Describe(tls.ConnectionState{Version: 1, CurveID: tls.CurveP256}))
	require.True(t, tlsconfig.IsPostQuantum(tls.SecP256r1MLKEM768))
	require.False(t, tlsconfig.IsPostQuantum(tls.X25519))
}
