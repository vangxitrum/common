package grpcapi_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	"gitlab.internal/tuan.quang.tran/aioz-common/apierr"
	"gitlab.internal/tuan.quang.tran/aioz-common/deployenv"
	"gitlab.internal/tuan.quang.tran/aioz-common/grpcapi"
)

// cfg is the server's configuration at its defaults, plaintext, on an
// ephemeral port so the suite can run in parallel with anything else.
func cfg() grpcapi.Config {
	return grpcapi.Config{
		Address:           "127.0.0.1:0",
		TLS:               grpcapi.TLSConfig{Mode: "off"},
		MaxRecvMsgSize:    4 << 20,
		MaxSendMsgSize:    4 << 20,
		ConnectionTimeout: 20 * time.Second,
		ShutdownTimeout:   5 * time.Second,
		KeepAliveTime:     2 * time.Hour,
		KeepAliveTimeout:  20 * time.Second,
		KeepAliveMinTime:  time.Minute,
		Reflection:        true,
	}
}

// probe is a module whose one method runs whatever a test hands it, which is
// how the interceptors are exercised against a real connection rather than by
// calling them directly.
type probe struct {
	handle func(ctx context.Context) error
}

func failing(err error) *probe {
	return &probe{handle: func(context.Context) error { return err }}
}

func (p *probe) Name() string { return "probe" }

func (p *probe) Register(registrar grpc.ServiceRegistrar) {
	registrar.RegisterService(&grpc.ServiceDesc{
		ServiceName: "test.v1.Probe",
		HandlerType: (*any)(nil),
		Methods: []grpc.MethodDesc{{
			MethodName: "Call",
			Handler: func(
				_ any,
				ctx context.Context,
				decode func(any) error,
				interceptor grpc.UnaryServerInterceptor,
			) (any, error) {
				var empty grpc_health_v1.HealthCheckRequest
				if err := decode(&empty); err != nil {
					return nil, err
				}
				handler := func(ctx context.Context, _ any) (any, error) {
					if err := p.handle(ctx); err != nil {
						return nil, err
					}
					return &grpc_health_v1.HealthCheckResponse{}, nil
				}
				if interceptor == nil {
					return handler(ctx, &empty)
				}
				return interceptor(ctx, &empty, &grpc.UnaryServerInfo{
					FullMethod: "/test.v1.Probe/Call",
				}, handler)
			},
		}},
		Metadata: "test.proto",
	}, p)
}

func call(ctx context.Context, conn *grpc.ClientConn) error {
	return conn.Invoke(ctx, "/test.v1.Probe/Call",
		&grpc_health_v1.HealthCheckRequest{},
		&grpc_health_v1.HealthCheckResponse{})
}

// start runs a server until the test ends.
func start(t *testing.T, config grpcapi.Config, modules []grpcapi.Module, opts ...grpcapi.Option) *grpcapi.Server {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	server, err := grpcapi.New(ctx, slog.New(slog.DiscardHandler), config, modules, opts...)
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()

	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(10 * time.Second):
			t.Fatal("the server did not stop within ten seconds")
		}
	})
	return server
}

// serve starts a plaintext server and returns a connection to it.
func serve(t *testing.T, modules ...grpcapi.Module) *grpc.ClientConn {
	t.Helper()
	server := start(t, cfg(), modules)

	conn, err := grpc.NewClient(server.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	return conn
}

func requireServing(t *testing.T, conn *grpc.ClientConn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// The server sets SERVING at the top of Run, which races this call by
	// microseconds on a loaded machine, so poll rather than assert once.
	client := grpc_health_v1.NewHealthClient(conn)
	require.Eventually(t, func() bool {
		resp, err := client.Check(ctx, &grpc_health_v1.HealthCheckRequest{})
		return err == nil &&
			resp.GetStatus() == grpc_health_v1.HealthCheckResponse_SERVING
	}, 5*time.Second, 10*time.Millisecond)
}

// TestHealthIsServing: the standard health service is what a platform probe
// checks, and it must answer SERVING only once the server is actually up.
func TestHealthIsServing(t *testing.T) {
	t.Parallel()
	requireServing(t, serve(t))
}

// TestClassifiedErrorBecomesItsStatus is the point of the error interceptor: a
// slice classifies a failure once, in HTTP terms, and each transport renders
// that same decision. The reason slug survives the translation, because that
// is the half of the contract a client branches on.
func TestClassifiedErrorBecomesItsStatus(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		err     error
		code    codes.Code
		reason  string
		message string
	}{
		{
			name:    "not found",
			err:     apierr.NotFound("invoice-not-found", "no invoice with that id"),
			code:    codes.NotFound,
			reason:  "invoice-not-found",
			message: "no invoice with that id",
		},
		{
			name:    "bad request",
			err:     apierr.BadRequest("customer-empty", "a customer is required"),
			code:    codes.InvalidArgument,
			reason:  "customer-empty",
			message: "a customer is required",
		},
		{
			name:    "conflict",
			err:     apierr.Conflict("invoice-already-paid", "the invoice is already paid"),
			code:    codes.AlreadyExists,
			reason:  "invoice-already-paid",
			message: "the invoice is already paid",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			conn := serve(t, failing(tc.err))

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			err := call(ctx, conn)

			require.Equal(t, tc.code, status.Code(err))
			require.Equal(t, tc.reason, grpcapi.ReasonOf(err))
			require.Contains(t, status.Convert(err).Message(), tc.message)
		})
	}
}

// TestServerFaultLeaksNothing: a 5xx message is written for an operator and
// routinely names a driver, a host or a query. The client gets the generic
// text and the reason; the detail stays in the log.
func TestServerFaultLeaksNothing(t *testing.T) {
	t.Parallel()

	leak := "dial tcp 10.0.0.7:5432: connection refused"
	conn := serve(t, failing(apierr.Internal("invoice-store-unreachable", errNoDatabase(leak))))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := call(ctx, conn)

	require.Equal(t, codes.Internal, status.Code(err))
	require.NotContains(t, status.Convert(err).Message(), leak)
	require.NotContains(t, status.Convert(err).Message(), "10.0.0.7")

	// The reason still crosses, because a support conversation needs it.
	require.Equal(t, "invoice-store-unreachable", grpcapi.ReasonOf(err))
}

// TestUnclassifiedErrorIsInternal: a surprise is a server fault until someone
// says otherwise, and it must not reach the client as its own text.
func TestUnclassifiedErrorIsInternal(t *testing.T) {
	t.Parallel()

	conn := serve(t, failing(errNoDatabase("table greetings does not exist")))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := call(ctx, conn)

	require.Equal(t, codes.Internal, status.Code(err))
	require.NotContains(t, status.Convert(err).Message(), "greetings")
	require.Empty(t, grpcapi.ReasonOf(err))
}

// TestPanicIsRecovered: a panic in a handler must fail the call, not the
// process.
func TestPanicIsRecovered(t *testing.T) {
	t.Parallel()

	conn := serve(t, &probe{handle: func(context.Context) error { panic("a handler panicked") }})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := call(ctx, conn)
	require.Equal(t, codes.Internal, status.Code(err))

	// And the server is still serving afterwards.
	_, err = grpc_health_v1.NewHealthClient(conn).Check(ctx, &grpc_health_v1.HealthCheckRequest{})
	require.NoError(t, err)
}

// TestDisabledByABlankAddress: a service that serves only HTTP turns the port
// off with configuration rather than by deleting code.
func TestDisabledByABlankAddress(t *testing.T) {
	t.Parallel()

	config := cfg()
	config.Address = ""
	require.False(t, config.Enabled())
	require.NoError(t, config.Validate())
}

// TestPlaintextIsRefusedInProduction: off is for development; a production
// process cannot start with it.
func TestPlaintextIsRefusedInProduction(t *testing.T) {
	t.Parallel()

	_, err := grpcapi.New(context.Background(), slog.New(slog.DiscardHandler), cfg(), nil,
		grpcapi.WithInfo(deployenv.Info{Env: deployenv.Production}))
	require.ErrorContains(t, err, "refused in production")
}

func TestTLSConfigValidation(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]grpcapi.TLSConfig{
		"blank mode, as a release build binds it": {},
		"unknown mode":                {Mode: "on"},
		"off with files":              {Mode: "off", CertFile: "a.pem"},
		"tls without a certificate":   {Mode: "tls"},
		"tls with a client CA":        {Mode: "tls", CertFile: "a", KeyFile: "b", ClientCAFile: "c"},
		"mtls without a client CA":    {Mode: "mtls", CertFile: "a", KeyFile: "b"},
		"mtls with a bad client name": {Mode: "mtls", CertFile: "a", KeyFile: "b", ClientCAFile: "c", AllowedClients: []string{"Bad_Name"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			config := cfg()
			config.TLS = tc
			require.Error(t, config.Validate())
		})
	}
}

// errNoDatabase is a plain error standing in for a driver's.
func errNoDatabase(message string) error { return &simpleError{message} }

type simpleError struct{ message string }

func (e *simpleError) Error() string { return e.message }
