// Package grpcapi builds a configured gRPC server: the listener, TLS or mutual
// TLS, the interceptor chain, health, keepalive and reflection. It is the gRPC
// counterpart of httpapi, and grpcclient is the counterpart of httpclient.
//
// A service hands New its slices as Modules and gets back a server with Run
// and Close; what TLS it speaks, who may call it and how a call is logged are
// decided here, once, rather than in each service.
//
// # TLS
//
// tls.mode is off, tls or mtls, and in a release build it has no default:
// whether traffic is encrypted is a decision every deployment makes. off logs
// a warning at startup and is refused when the process runs in production
// (WithInfo). tls and mtls use tlsconfig.Internal: TLS 1.3 only, and with
// mtls only a post-quantum key exchange, because every caller is one of our
// services.
//
// With mtls, a client certificate must chain to tls.client-ca-file, and if
// tls.allowed-clients is set, the service name in its spiffe://aioz/<name> URI
// SAN must be listed. The check is made in the handshake, so a caller that is
// not allowed never reaches a handler, a stream, health or reflection.
// CallerFrom returns the name to a handler.
//
// # Health
//
// The standard health service answers on the main port. A Kubernetes gRPC
// probe cannot speak TLS, so health-address adds a plaintext listener that
// serves health and nothing else.
package grpcapi

import (
	"context"
	"log/slog"
	"net"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/reflection"

	"gitlab.internal/tuan.quang.tran/aioz-common/deployenv"
	"gitlab.internal/tuan.quang.tran/aioz-common/tlsconfig"
)

// Config configures the gRPC server.
type Config struct {
	Address string `help:"address the gRPC API listens on; blank disables it" default:"127.0.0.1:9090" user:"true"`

	TLS TLSConfig

	// HealthAddress is for probes that cannot speak TLS, such as the
	// Kubernetes gRPC probe. It serves the health service and nothing else,
	// so it can listen where the probe reaches it.
	HealthAddress string `help:"address of a plaintext listener serving only the health service, for probes that cannot speak TLS; blank disables it" default:""`

	MaxRecvMsgSize int `help:"largest accepted request message, in bytes" default:"4194304"`
	MaxSendMsgSize int `help:"largest sent response message, in bytes"    default:"4194304"`

	ConnectionTimeout time.Duration `help:"max time to establish a connection, including TLS and the HTTP/2 handshake" default:"20s"`
	ShutdownTimeout   time.Duration `help:"grace period for in-flight calls"                                           default:"20s"`

	// A client that vanishes without a FIN leaves a stream that a server with
	// no keepalive holds forever. These are the two settings that end it.
	KeepAliveTime    time.Duration `help:"idle time before the server pings a client" default:"2h"`
	KeepAliveTimeout time.Duration `help:"time to wait for a keepalive ping reply"    default:"20s"`

	// KeepAliveMinTime is how often a client may ping. grpcclient pings every
	// 5 minutes by default; a client pinging faster than this is sent a
	// GOAWAY and its calls fail.
	KeepAliveMinTime time.Duration `help:"shortest client keepalive ping interval the server accepts" default:"1m"`

	// Reflection lets grpcurl discover the schema from a running server. It
	// publishes the whole surface, so turn it off on anything reachable from
	// outside.
	Reflection bool `help:"serve the gRPC reflection service" default:"true"`
}

// TLSConfig is the server's TLS.
type TLSConfig struct {
	Mode string `help:"off, tls or mtls; release builds must choose" devDefault:"off" releaseDefault:""`

	CertFile     string `help:"PEM certificate chain the server presents"                          default:""`
	KeyFile      string `help:"PEM private key for cert-file"                                      default:""`
	ClientCAFile string `help:"PEM CA bundle client certificates must chain to; required for mtls" default:""`

	AllowedClients []string `help:"with mtls, the service names allowed to call (from spiffe://aioz/<name>); empty allows any certificate the CA issued" default:""`
}

func (c TLSConfig) server() tlsconfig.ServerConfig {
	return tlsconfig.ServerConfig{
		CertFile:     c.CertFile,
		KeyFile:      c.KeyFile,
		ClientCAFile: c.ClientCAFile,
	}
}

// Enabled reports whether the gRPC server should run. A blank address turns it
// off, which is how a service that only serves HTTP drops the port without
// deleting any code.
func (c Config) Enabled() bool { return c.Address != "" }

// Validate reports settings that bind and parse but cannot work.
func (c Config) Validate() error {
	if !c.Enabled() {
		return nil
	}
	if c.MaxRecvMsgSize <= 0 || c.MaxSendMsgSize <= 0 {
		return Error.Errorf(
			"max-recv-msg-size and max-send-msg-size must be positive",
		)
	}
	if c.ConnectionTimeout <= 0 {
		return Error.Errorf("connection-timeout must be positive")
	}
	if c.ShutdownTimeout <= 0 {
		return Error.Errorf("shutdown-timeout must be positive")
	}
	// Port 0 asks for any free port, so two of them never clash.
	if c.HealthAddress != "" && c.HealthAddress == c.Address &&
		!strings.HasSuffix(c.Address, ":0") {
		return Error.Errorf("health-address must differ from address")
	}
	return c.TLS.validate()
}

func (c TLSConfig) validate() error {
	mode, err := tlsconfig.ParseMode("tls.mode", c.Mode)
	if err != nil {
		return Error.Wrap(err)
	}
	switch mode {
	case tlsconfig.ModeOff:
		if c.CertFile != "" || c.KeyFile != "" || c.ClientCAFile != "" ||
			len(c.AllowedClients) > 0 {
			return Error.Errorf(
				"tls.mode is off but TLS files or allowed-clients are set; set tls.mode or remove them",
			)
		}
	case tlsconfig.ModeTLS:
		if c.CertFile == "" || c.KeyFile == "" {
			return Error.Errorf(
				"tls.mode tls needs tls.cert-file and tls.key-file",
			)
		}
		if c.ClientCAFile != "" || len(c.AllowedClients) > 0 {
			return Error.Errorf(
				"tls.client-ca-file and tls.allowed-clients need tls.mode mtls",
			)
		}
	case tlsconfig.ModeMutual:
		if c.CertFile == "" || c.KeyFile == "" || c.ClientCAFile == "" {
			return Error.Errorf(
				"tls.mode mtls needs tls.cert-file, tls.key-file and tls.client-ca-file",
			)
		}
		for _, name := range c.AllowedClients {
			if _, err := tlsconfig.IdentityURI(name); err != nil {
				return Error.Errorf("tls.allowed-clients: %w", err)
			}
		}
	}
	return nil
}

// Module is one vertical slice's gRPC surface. A slice implements it next to
// its HTTP endpoint and is handed to New by the composition root, so adding a
// feature never edits this package.
type Module interface {
	// Name identifies the slice in logs.
	Name() string

	// Register attaches the slice's generated service to the server. The
	// parameter is grpc.ServiceRegistrar rather than *grpc.Server so a test
	// can register into anything that accepts a service.
	Register(registrar grpc.ServiceRegistrar)
}

// Option adjusts New.
type Option func(*options)

type options struct {
	info   deployenv.Info
	domain string
}

// WithInfo tells the server what process it runs in. With Env production,
// tls.mode off is refused. Info.Service is also the default error domain.
func WithInfo(info deployenv.Info) Option {
	return func(o *options) { o.info = info }
}

// WithDomain sets the domain of the google.rpc.ErrorInfo a failed call carries,
// which scopes its reason slug to this service. It defaults to Info.Service.
func WithDomain(domain string) Option {
	return func(o *options) { o.domain = domain }
}

// Server is the gRPC API. It exposes Run(ctx) and Close, and lets the caller
// own the goroutine.
type Server struct {
	log             *slog.Logger
	server          *grpc.Server
	health          *health.Server
	listener        net.Listener
	healthServer    *grpc.Server
	healthListener  net.Listener
	shutdownTimeout time.Duration
}

// New binds the listeners and registers every module. Binding here rather than
// in Run makes a port clash a startup error and means Addr is known before the
// server runs, which is what lets a test ask for port 0 and still find it.
func New(
	ctx context.Context,
	log *slog.Logger,
	cfg Config,
	modules []Module,
	opts ...Option,
) (_ *Server, err error) {
	if log == nil {
		return nil, Error.Errorf("logger is nil")
	}
	if !cfg.Enabled() {
		return nil, Error.Errorf(
			"address is blank; check Enabled before calling New",
		)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	if o.domain == "" {
		o.domain = o.info.Service
	}

	creds, err := serverCredentials(log, cfg.TLS, o.info)
	if err != nil {
		return nil, err
	}

	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", cfg.Address)
	if err != nil {
		return nil, Error.Wrap(err)
	}
	defer func() {
		if err != nil {
			_ = listener.Close()
		}
	}()

	// Order matters, and it is the reverse of what it looks like: the first
	// interceptor is outermost. Recovery is therefore inside the logger, so a
	// panic is logged as a call that failed rather than killing the process
	// with nothing written down; errors is innermost, so it sees the handler's
	// own error before anything else has touched it.
	server := grpc.NewServer(
		grpc.Creds(creds),
		grpc.ChainUnaryInterceptor(
			requestID,
			unaryMetrics,
			unaryLogger(log),
			unaryRecovery(log),
			unaryErrors(log, o.domain),
		),
		grpc.MaxRecvMsgSize(cfg.MaxRecvMsgSize),
		grpc.MaxSendMsgSize(cfg.MaxSendMsgSize),
		grpc.ConnectionTimeout(cfg.ConnectionTimeout),
		grpc.KeepaliveParams(keepalive.ServerParameters{
			Time:    cfg.KeepAliveTime,
			Timeout: cfg.KeepAliveTimeout,
		}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime:             cfg.KeepAliveMinTime,
			PermitWithoutStream: true,
		}),
	)

	// The standard health service, which is what a Kubernetes gRPC probe and
	// most load balancers check. It answers for the process, like /healthz on
	// the HTTP side, so it belongs to the transport rather than to a slice.
	healthService := health.NewServer()
	grpc_health_v1.RegisterHealthServer(server, healthService)

	for _, module := range modules {
		module.Register(server)
		log.Debug("module services registered", "module", module.Name())
	}

	if cfg.Reflection {
		reflection.Register(server)
	}

	s := &Server{
		log:             log,
		server:          server,
		health:          healthService,
		listener:        listener,
		shutdownTimeout: cfg.ShutdownTimeout,
	}

	if cfg.HealthAddress != "" {
		healthListener, err := lc.Listen(ctx, "tcp", cfg.HealthAddress)
		if err != nil {
			return nil, Error.Wrap(err)
		}
		// The same health service: one status, two ports.
		s.healthServer = grpc.NewServer(
			grpc.ConnectionTimeout(cfg.ConnectionTimeout),
		)
		grpc_health_v1.RegisterHealthServer(s.healthServer, healthService)
		s.healthListener = healthListener
	}

	return s, nil
}

// Addr is the address the server is bound to, which with port 0 is only known
// after New.
func (s *Server) Addr() net.Addr { return s.listener.Addr() }

// HealthAddr is the plaintext health listener's address, or nil without one.
func (s *Server) HealthAddr() net.Addr {
	if s.healthListener == nil {
		return nil
	}
	return s.healthListener.Addr()
}

// Run serves until ctx is canceled, then drains in-flight calls.
func (s *Server) Run(ctx context.Context) error {
	// SERVING is set here rather than in New because a health check should
	// only pass once the server is actually accepting calls.
	s.health.SetServingStatus("", grpc_health_v1.HealthCheckResponse_SERVING)

	if s.healthServer != nil {
		go func() {
			if err := s.healthServer.Serve(s.healthListener); err != nil {
				s.log.Error("grpc health listener stopped", "err", err.Error())
			}
		}()
		s.log.Info(
			"grpc health listener started",
			"addr",
			s.healthListener.Addr().String(),
		)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)

		<-ctx.Done()

		// NOT_SERVING first, so a load balancer stops sending new calls while
		// the ones in flight drain.
		s.health.SetServingStatus(
			"",
			grpc_health_v1.HealthCheckResponse_NOT_SERVING,
		)

		// GracefulStop waits for in-flight calls with no bound of its own, so
		// the timeout is enforced here: a call that will not finish must not
		// hold the process open past the shutdown budget.
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			s.server.GracefulStop()
		}()

		select {
		case <-stopped:
		case <-time.After(s.shutdownTimeout):
			s.log.Warn("grpc shutdown timed out, dropping in-flight calls",
				"timeout", s.shutdownTimeout)
			s.server.Stop()
		}
		if s.healthServer != nil {
			s.healthServer.Stop()
		}
	}()

	s.log.Info("grpc server started", "addr", s.listener.Addr().String())

	// Serve returns nil after a GracefulStop or a Stop, so there is no
	// ErrServerClosed to filter the way net/http needs.
	err := s.server.Serve(s.listener)
	<-done

	return Error.Wrap(err)
}

// Close stops the server immediately, dropping in-flight calls.
func (s *Server) Close() error {
	s.server.Stop()
	if s.healthServer != nil {
		s.healthServer.Stop()
	}
	return nil
}
