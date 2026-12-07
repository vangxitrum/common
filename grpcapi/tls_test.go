package grpcapi_test

import (
	"context"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"gitlab.internal/tuan.quang.tran/aioz-common/grpcapi"
	"gitlab.internal/tuan.quang.tran/aioz-common/grpcclient"
	"gitlab.internal/tuan.quang.tran/aioz-common/httpclient"
	"gitlab.internal/tuan.quang.tran/aioz-common/tlsconfig/certgen"
)

// pki is a CA, a server certificate for localhost, and client certificates.
type pki struct {
	dir                   string
	ca                    *certgen.CA
	caFile                string
	serverCert, serverKey string
}

func newPKI(t *testing.T) pki {
	t.Helper()
	dir := t.TempDir()
	ca, caFiles, err := certgen.NewCA(dir, "ca", certgen.CAOptions{})
	require.NoError(t, err)
	server, err := ca.IssueServer(dir, "server", certgen.ServerOptions{DNSNames: []string{"localhost"}})
	require.NoError(t, err)
	return pki{dir: dir, ca: ca, caFile: caFiles.CertPath, serverCert: server.CertPath, serverKey: server.KeyPath}
}

func (p pki) client(t *testing.T, service string) (certFile, keyFile string) {
	t.Helper()
	issued, err := p.ca.IssueClient(p.dir, service, certgen.ClientOptions{})
	require.NoError(t, err)
	return issued.CertPath, issued.KeyPath
}

func clientConfig(target string) grpcclient.Config {
	return grpcclient.Config{
		Name:             "test",
		Target:           target,
		TLS:              grpcclient.TLSConfig{Mode: "off"},
		CallTimeout:      10 * time.Second,
		MaxRecvMsgSize:   4 << 20,
		MaxSendMsgSize:   4 << 20,
		KeepAliveTime:    5 * time.Minute,
		KeepAliveTimeout: 20 * time.Second,
		Metrics:          true,
	}
}

func dial(t *testing.T, config grpcclient.Config) *grpc.ClientConn {
	t.Helper()
	conn, err := grpcclient.New(slog.New(slog.DiscardHandler), config)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// localhost rather than 127.0.0.1, so the server certificate's name matches.
func target(server *grpcapi.Server) string {
	_, port, err := net.SplitHostPort(server.Addr().String())
	if err != nil {
		panic(err)
	}
	return "localhost:" + port
}

func TestTLSServesATLSClientAndRefusesPlaintext(t *testing.T) {
	t.Parallel()
	p := newPKI(t)

	config := cfg()
	config.TLS = grpcapi.TLSConfig{Mode: "tls", CertFile: p.serverCert, KeyFile: p.serverKey}
	server := start(t, config, nil)

	clientCfg := clientConfig(target(server))
	clientCfg.TLS = grpcclient.TLSConfig{Mode: "tls", CAFile: p.caFile}
	requireServing(t, dial(t, clientCfg))

	plain := dial(t, clientConfig(target(server)))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.Equal(t, codes.Unavailable, status.Code(call(ctx, plain)))
}

// The mutual-TLS path end to end: the handler sees which service called, and
// the request id the caller put on its context arrives with the call.
func TestMutualTLSNamesTheCaller(t *testing.T) {
	t.Parallel()
	p := newPKI(t)

	type seen struct{ caller, requestID string }
	calls := make(chan seen, 1)
	module := &probe{handle: func(ctx context.Context) error {
		caller, _ := grpcapi.CallerFrom(ctx)
		calls <- seen{caller, grpcapi.RequestIDFrom(ctx)}
		return nil
	}}

	config := cfg()
	config.TLS = grpcapi.TLSConfig{
		Mode: "mtls", CertFile: p.serverCert, KeyFile: p.serverKey, ClientCAFile: p.caFile,
		AllowedClients: []string{"billing"},
	}
	server := start(t, config, []grpcapi.Module{module})

	cert, key := p.client(t, "billing")
	clientCfg := clientConfig(target(server))
	clientCfg.TLS = grpcclient.TLSConfig{Mode: "mtls", CAFile: p.caFile, CertFile: cert, KeyFile: key}
	conn := dial(t, clientCfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	require.NoError(t, call(httpclient.WithRequestID(ctx, "req-42"), conn))
	require.Equal(t, seen{"billing", "req-42"}, <-calls)
}

func TestMutualTLSRefusesCallersItDoesNotAllow(t *testing.T) {
	t.Parallel()
	p := newPKI(t)

	config := cfg()
	config.TLS = grpcapi.TLSConfig{
		Mode: "mtls", CertFile: p.serverCert, KeyFile: p.serverKey, ClientCAFile: p.caFile,
		AllowedClients: []string{"billing"},
	}
	server := start(t, config, []grpcapi.Module{failing(nil)})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// A certificate from the right CA for a service that is not listed.
	cert, key := p.client(t, "worker")
	clientCfg := clientConfig(target(server))
	clientCfg.TLS = grpcclient.TLSConfig{Mode: "mtls", CAFile: p.caFile, CertFile: cert, KeyFile: key}
	require.Equal(t, codes.Unavailable, status.Code(call(ctx, dial(t, clientCfg))))

	// No certificate at all.
	clientCfg.TLS = grpcclient.TLSConfig{Mode: "tls", CAFile: p.caFile}
	require.Equal(t, codes.Unavailable, status.Code(call(ctx, dial(t, clientCfg))))

	// A certificate from another CA.
	other := newPKI(t)
	cert, key = other.client(t, "billing")
	clientCfg.TLS = grpcclient.TLSConfig{Mode: "mtls", CAFile: p.caFile, CertFile: cert, KeyFile: key}
	require.Equal(t, codes.Unavailable, status.Code(call(ctx, dial(t, clientCfg))))
}

// A Kubernetes gRPC probe cannot speak TLS: the health listener answers it in
// plaintext while the API itself requires mutual TLS.
func TestHealthListenerIsPlaintext(t *testing.T) {
	t.Parallel()
	p := newPKI(t)

	config := cfg()
	config.HealthAddress = "127.0.0.1:0"
	config.TLS = grpcapi.TLSConfig{
		Mode: "mtls", CertFile: p.serverCert, KeyFile: p.serverKey, ClientCAFile: p.caFile,
	}
	server := start(t, config, []grpcapi.Module{failing(nil)})
	require.NotNil(t, server.HealthAddr())

	probeConn, err := grpc.NewClient(server.HealthAddr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = probeConn.Close() }()
	requireServing(t, probeConn)

	// It serves health and nothing else.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.Equal(t, codes.Unimplemented, status.Code(call(ctx, probeConn)))
}

// A call with no deadline of its own gets the client's call-timeout.
func TestClientAppliesADefaultDeadline(t *testing.T) {
	t.Parallel()

	deadlines := make(chan time.Duration, 1)
	module := &probe{handle: func(ctx context.Context) error {
		deadline, ok := ctx.Deadline()
		require.True(t, ok)
		deadlines <- time.Until(deadline)
		return nil
	}}
	server := start(t, cfg(), []grpcapi.Module{module})

	clientCfg := clientConfig(server.Addr().String())
	clientCfg.CallTimeout = 3 * time.Second
	require.NoError(t, call(context.Background(), dial(t, clientCfg)))

	remaining := <-deadlines
	require.Greater(t, remaining, time.Second)
	require.LessOrEqual(t, remaining, 3*time.Second)
}
