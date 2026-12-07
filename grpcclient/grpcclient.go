// Package grpcclient builds a configured gRPC client connection: TLS or
// mutual TLS, keepalive, message sizes, a default call deadline, request-id
// propagation and metrics. It is the gRPC counterpart of httpclient, and the
// client half of grpcapi.
//
// # TLS
//
// tls.mode is off, tls or mtls, and in a release build it has no default. tls
// and mtls use tlsconfig.Internal: TLS 1.3 only, and with mtls only a
// post-quantum key exchange, because the server is one of our services. With
// mtls the client presents tls.cert-file, whose spiffe://aioz/<name> URI SAN
// is the identity the server's allowed-clients checks. off logs a warning and
// is refused in production (WithInfo).
//
// # Deadlines
//
// A call whose context has no deadline gets call-timeout. A gRPC call with no
// deadline waits forever on a server that accepted it and never answers,
// which is the failure httpclient's timeout exists for too.
package grpcclient

import (
	"context"
	"log/slog"
	"time"

	"github.com/spacemonkeygo/monkit/v3"
	"github.com/zeebo/errs/v2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"gitlab.internal/tuan.quang.tran/aioz-common/deployenv"
	"gitlab.internal/tuan.quang.tran/aioz-common/httpclient"
	"gitlab.internal/tuan.quang.tran/aioz-common/tlsconfig"
)

// Error tags every failure this package produces.
var Error = errs.Tag("grpcclient")

var mon = monkit.Package()

// requestIDKey is the metadata key grpcapi reads a correlation id from.
const requestIDKey = "x-request-id"

// Config describes one client connection.
type Config struct {
	Name string `help:"client name; tags this client's metrics so two clients can be told apart" default:"grpc"`

	// Target is anything grpc.NewClient accepts, such as
	// dns:///invoice.internal:9090.
	Target string `help:"server to call, e.g. dns:///invoice.internal:9090" default:""`

	TLS TLSConfig

	CallTimeout time.Duration `help:"deadline for a call whose context has none; 0 disables" default:"30s"`

	MaxRecvMsgSize int `help:"largest accepted response message, in bytes" default:"4194304"`
	MaxSendMsgSize int `help:"largest sent request message, in bytes"      default:"4194304"`

	// The default matches grpcapi's keepalive-min-time of 1 minute with room
	// to spare: a client pinging faster than the server accepts is sent a
	// GOAWAY and its calls fail.
	KeepAliveTime    time.Duration `help:"idle time before the client pings the server; 0 disables" default:"5m"`
	KeepAliveTimeout time.Duration `help:"time to wait for a keepalive ping reply"                  default:"20s"`

	Metrics bool `help:"record monkit series for calls" default:"true"`
}

// TLSConfig is the client's TLS.
type TLSConfig struct {
	Mode string `help:"off, tls or mtls; release builds must choose" devDefault:"off" releaseDefault:""`

	CAFile     string `help:"PEM CA bundle the server certificate must chain to; empty uses the system roots" default:""`
	CertFile   string `help:"PEM client certificate chain; required for mtls"                                 default:""`
	KeyFile    string `help:"PEM private key for cert-file"                                                   default:""`
	ServerName string `help:"name the server certificate must carry; empty uses the target's host"            default:""`
}

// Validate reports configuration that binds and parses but cannot work.
func (c Config) Validate() error {
	if c.Target == "" {
		return Error.Errorf("target is empty")
	}
	if c.CallTimeout < 0 || c.KeepAliveTime < 0 || c.KeepAliveTimeout < 0 {
		return Error.Errorf(
			"call-timeout, keep-alive-time and keep-alive-timeout must not be negative",
		)
	}
	if c.MaxRecvMsgSize <= 0 || c.MaxSendMsgSize <= 0 {
		return Error.Errorf(
			"max-recv-msg-size and max-send-msg-size must be positive",
		)
	}
	mode, err := tlsconfig.ParseMode("tls.mode", c.TLS.Mode)
	if err != nil {
		return Error.Wrap(err)
	}
	hasCert := c.TLS.CertFile != "" || c.TLS.KeyFile != ""
	switch {
	case mode == tlsconfig.ModeOff && (hasCert || c.TLS.CAFile != ""):
		return Error.Errorf(
			"tls.mode is off but TLS files are set; set tls.mode or remove them",
		)
	case mode == tlsconfig.ModeTLS && hasCert:
		return Error.Errorf("tls.cert-file and tls.key-file need tls.mode mtls")
	case mode == tlsconfig.ModeMutual && (c.TLS.CertFile == "" || c.TLS.KeyFile == ""):
		return Error.Errorf(
			"tls.mode mtls needs tls.cert-file and tls.key-file",
		)
	}
	return nil
}

// Option adjusts New.
type Option func(*options)

type options struct {
	info     deployenv.Info
	dialOpts []grpc.DialOption
}

// WithInfo tells the client what process it runs in. With Env production,
// tls.mode off is refused.
func WithInfo(info deployenv.Info) Option {
	return func(o *options) { o.info = info }
}

// WithDialOptions appends grpc.DialOptions after the ones New sets, for a
// requirement this package does not cover: a resolver, a balancing policy, a
// tracing interceptor.
func WithDialOptions(dialOpts ...grpc.DialOption) Option {
	return func(o *options) { o.dialOpts = append(o.dialOpts, dialOpts...) }
}

// New returns a connection to keep for the life of the process. Like
// grpc.NewClient it does not dial: the first call connects.
func New(
	log *slog.Logger,
	cfg Config,
	opts ...Option,
) (*grpc.ClientConn, error) {
	if log == nil {
		return nil, Error.Errorf("logger is nil")
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	var o options
	for _, opt := range opts {
		opt(&o)
	}

	creds, err := transportCredentials(log, cfg, o.info)
	if err != nil {
		return nil, err
	}

	interceptors := []grpc.UnaryClientInterceptor{
		defaultDeadline(cfg.CallTimeout),
		propagateRequestID,
	}
	if cfg.Metrics {
		interceptors = append(interceptors, unaryMetrics(cfg.Name))
	}

	dialOpts := []grpc.DialOption{
		grpc.WithTransportCredentials(creds),
		grpc.WithChainUnaryInterceptor(interceptors...),
		grpc.WithStreamInterceptor(streamRequestID),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(cfg.MaxRecvMsgSize),
			grpc.MaxCallSendMsgSize(cfg.MaxSendMsgSize),
		),
	}
	if cfg.KeepAliveTime > 0 {
		dialOpts = append(
			dialOpts,
			grpc.WithKeepaliveParams(keepalive.ClientParameters{
				Time:    cfg.KeepAliveTime,
				Timeout: cfg.KeepAliveTimeout,
			}),
		)
	}
	dialOpts = append(dialOpts, o.dialOpts...)

	conn, err := grpc.NewClient(cfg.Target, dialOpts...)
	if err != nil {
		return nil, Error.Wrap(err)
	}
	return conn, nil
}

// transportCredentials is the factory: the mode picks plaintext, TLS or
// mutual TLS, and everything else about TLS comes from tlsconfig.Internal.
func transportCredentials(
	log *slog.Logger,
	cfg Config,
	info deployenv.Info,
) (credentials.TransportCredentials, error) {
	mode, err := tlsconfig.ParseMode("tls.mode", cfg.TLS.Mode)
	if err != nil {
		return nil, Error.Wrap(err)
	}
	if mode == tlsconfig.ModeOff {
		if info.Env == deployenv.Production {
			return nil, Error.Errorf(
				"tls.mode off is refused in production; use tls or mtls",
			)
		}
		log.Warn(
			"grpc client is plaintext (tls.mode off); calls cross the network unencrypted",
			"client",
			cfg.Name,
			"target",
			cfg.Target,
		)
		return insecure.NewCredentials(), nil
	}

	config, err := tlsconfig.Client(tlsconfig.Internal, tlsconfig.ClientConfig{
		CAFile:     cfg.TLS.CAFile,
		CertFile:   cfg.TLS.CertFile,
		KeyFile:    cfg.TLS.KeyFile,
		ServerName: cfg.TLS.ServerName,
	})
	if err != nil {
		return nil, Error.Wrap(err)
	}
	return credentials.NewTLS(config), nil
}

func defaultDeadline(timeout time.Duration) grpc.UnaryClientInterceptor {
	return func(
		ctx context.Context,
		method string,
		req, reply any,
		cc *grpc.ClientConn,
		invoker grpc.UnaryInvoker,
		opts ...grpc.CallOption,
	) error {
		if _, ok := ctx.Deadline(); !ok && timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, timeout)
			defer cancel()
		}
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}

// withRequestID adds the context's request id to the outgoing metadata, unless
// the caller already put one there.
func withRequestID(ctx context.Context) context.Context {
	id := httpclient.RequestID(ctx)
	if id == "" {
		return ctx
	}
	if md, ok := metadata.FromOutgoingContext(
		ctx,
	); ok &&
		len(md.Get(requestIDKey)) > 0 {
		return ctx
	}
	return metadata.AppendToOutgoingContext(ctx, requestIDKey, id)
}

func propagateRequestID(
	ctx context.Context,
	method string,
	req, reply any,
	cc *grpc.ClientConn,
	invoker grpc.UnaryInvoker,
	opts ...grpc.CallOption,
) error {
	return invoker(withRequestID(ctx), method, req, reply, cc, opts...)
}

func streamRequestID(
	ctx context.Context,
	desc *grpc.StreamDesc,
	cc *grpc.ClientConn,
	method string,
	streamer grpc.Streamer,
	opts ...grpc.CallOption,
) (grpc.ClientStream, error) {
	return streamer(withRequestID(ctx), desc, cc, method, opts...)
}

// unaryMetrics times and counts calls, tagged by client name, method and
// code. A method name comes from generated code, so the set is bounded.
func unaryMetrics(name string) grpc.UnaryClientInterceptor {
	nameTag := monkit.NewSeriesTag("name", name)
	return func(
		ctx context.Context,
		method string,
		req, reply any,
		cc *grpc.ClientConn,
		invoker grpc.UnaryInvoker,
		opts ...grpc.CallOption,
	) error {
		started := time.Now()
		err := invoker(ctx, method, req, reply, cc, opts...)

		methodTag := monkit.NewSeriesTag("method", method)
		mon.DurationVal("grpc_client_call_duration", nameTag, methodTag).
			Observe(time.Since(started))
		mon.Counter("grpc_client_calls", nameTag, methodTag,
			monkit.NewSeriesTag("code", status.Code(err).String())).Inc(1)
		return err
	}
}
