package grpcapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/spacemonkeygo/monkit/v3"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"gitlab.internal/tuan.quang.tran/aioz-common/apierr"
	"gitlab.internal/tuan.quang.tran/aioz-common/httpclient"
)

// requestIDKey is the metadata key a caller can send a correlation id in, and
// the one this server sends back. It matches the HTTP transport's header, so
// one request crossing both transports keeps one id.
const requestIDKey = "x-request-id"

// RequestIDFrom returns the correlation id for the call, if there is one.
//
// It is stored where httpclient and grpcclient look for it, so every call a
// handler makes onward carries the same id.
func RequestIDFrom(ctx context.Context) string {
	return httpclient.RequestID(ctx)
}

// requestID takes the caller's correlation id, or makes one, and puts it both
// in the handler's context and in the response metadata.
func requestID(
	ctx context.Context,
	req any,
	_ *grpc.UnaryServerInfo,
	handler grpc.UnaryHandler,
) (any, error) {
	id := ""
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if values := md.Get(requestIDKey); len(values) > 0 {
			id = values[0]
		}
	}
	if id == "" {
		id = newRequestID()
	}

	// SetHeader rather than SendHeader: sending the header here would commit
	// the response before the handler has run, and a handler that fails would
	// then have no way to add anything of its own.
	_ = grpc.SetHeader(ctx, metadata.Pairs(requestIDKey, id))

	return handler(httpclient.WithRequestID(ctx, id), req)
}

// unaryMetrics counts and times every call into monkit, the registry the debug
// server exposes on /metrics. It is the gRPC counterpart of the HTTP
// transport's metrics middleware, and tags by method so one slow RPC is
// visible rather than averaged away.
func unaryMetrics(
	ctx context.Context,
	req any,
	info *grpc.UnaryServerInfo,
	handler grpc.UnaryHandler,
) (_ any, err error) {
	defer mon.Task()(&ctx)(&err)

	started := time.Now()
	resp, err := handler(ctx, req)

	tag := monkit.NewSeriesTag("method", info.FullMethod)
	mon.DurationVal("call_duration", tag).Observe(time.Since(started))
	mon.Counter("calls", tag).Inc(1)
	mon.Counter("call_codes",
		tag, monkit.NewSeriesTag("code", status.Code(err).String())).Inc(1)

	return resp, err
}

// unaryLogger logs one record per call, at a level chosen by the status the
// error interceptor below finally produced.
func unaryLogger(log *slog.Logger) grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (any, error) {
		started := time.Now()
		resp, err := handler(ctx, req)
		code := status.Code(err)

		level := slog.LevelInfo
		switch {
		case code == codes.Internal || code == codes.Unknown ||
			code == codes.DataLoss || code == codes.Unavailable:
			level = slog.LevelError
		case code != codes.OK:
			level = slog.LevelWarn
		}

		attrs := []any{
			"method",
			info.FullMethod,
			"code",
			code.String(),
			"latency_ms",
			float64(
				time.Since(started).Nanoseconds(),
			) / float64(
				time.Millisecond,
			),
			"request_id",
			RequestIDFrom(ctx),
		}
		if caller, ok := CallerFrom(ctx); ok {
			attrs = append(attrs, "caller", caller)
		}
		if err != nil {
			// The string, not the error: a JSON handler renders an error value
			// as "{}", because error implementations have unexported fields.
			attrs = append(attrs, "err", err.Error())
		}

		log.Log(ctx, level, "grpc call", attrs...)

		return resp, err
	}
}

// unaryRecovery turns a panic into an Internal status. Without it a panic in a
// handler takes the process down, and the call the client was making is the
// one piece of evidence that goes with it.
func unaryRecovery(log *slog.Logger) grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (resp any, err error) {
		defer func() {
			if recovered := recover(); recovered != nil {
				log.ErrorContext(ctx, "grpc handler panicked",
					"method", info.FullMethod,
					"request_id", RequestIDFrom(ctx),
					"panic", recovered,
					"stack", string(debug.Stack()),
				)
				err = status.Error(
					codes.Internal,
					"an unexpected error occurred",
				)
			}
		}()

		return handler(ctx, req)
	}
}

// unaryErrors renders a slice's error as a gRPC status, and is the gRPC half
// of the rule that a slice classifies a failure once and neither transport
// re-decides it.
//
// It makes the same three distinctions as the HTTP error handler: an apierr is
// rendered as it asked, a status a handler produced itself is passed through,
// and anything else is Internal - a surprise is a server fault until someone
// says otherwise.
func unaryErrors(log *slog.Logger, domain string) grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (any, error) {
		resp, err := handler(ctx, req)
		if err == nil {
			return resp, nil
		}

		var apiErr *apierr.Error
		if !errors.As(err, &apiErr) {
			// A handler that built a status itself has already decided what
			// the client should see; do not second-guess it.
			if _, ok := status.FromError(err); ok {
				return nil, err
			}

			// Unclassified. The client gets nothing but Internal; the detail
			// goes to the log, where an operator can reach it.
			log.ErrorContext(ctx, "unclassified grpc failure",
				"method", info.FullMethod,
				"request_id", RequestIDFrom(ctx),
				"err", err.Error(),
				"tags", apierr.Tags(err),
				"stack", apierr.Trace(err),
			)

			return nil, status.Error(
				codes.Internal,
				"an unexpected error occurred",
			)
		}

		code := codeOf(apiErr.Status())
		message := apiErr.ClientMessage()

		if apiErr.Status() >= http.StatusInternalServerError {
			// A server fault's message was written for the operator and
			// routinely names a driver, a host or a query. The client gets a
			// generic message; the detail stays in the log.
			fields := apierr.Fields(err)
			attrs := make([]any, 0, 10+len(fields))
			attrs = append(attrs,
				"method", info.FullMethod,
				"request_id", RequestIDFrom(ctx),
				"reason", apiErr.Reason(),
				"err", err.Error(),
				"tags", apierr.Tags(err),
				"stack", apierr.Trace(err),
			)
			log.ErrorContext(
				ctx,
				"grpc call failed",
				append(attrs, fields...)...)

			message = "an unexpected error occurred"
		}

		if message == "" {
			message = code.String()
		}

		// The reason slug is the machine-readable half of the contract and it
		// survives the transport: the same failure is "invoice-not-found" over
		// HTTP and over gRPC. It travels as a status detail rather than in the
		// message, so a client branches on a field instead of parsing prose.
		return nil, statusWithReason(
			code,
			message,
			apiErr.Reason(),
			domain,
			RequestIDFrom(ctx),
		)
	}
}

// codeOf maps an HTTP status onto the gRPC code that means the same thing.
//
// The mapping is deliberately narrow. A slice classifies a failure once, in
// HTTP terms, because that is the transport most callers use; this translates
// that decision rather than inventing a second one. Where the two vocabularies
// disagree - gRPC has no 402, HTTP has no ResourceExhausted for a body that is
// too large - the closest honest code wins, and the reason slug carries the
// precision the code loses.
func codeOf(httpStatus int) codes.Code {
	switch httpStatus {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return codes.InvalidArgument
	case http.StatusUnauthorized:
		return codes.Unauthenticated
	case http.StatusForbidden:
		return codes.PermissionDenied
	case http.StatusNotFound:
		return codes.NotFound
	case http.StatusConflict:
		return codes.AlreadyExists
	case http.StatusPreconditionFailed:
		return codes.FailedPrecondition
	case http.StatusRequestEntityTooLarge, http.StatusTooManyRequests:
		return codes.ResourceExhausted
	case http.StatusRequestTimeout:
		return codes.Canceled
	case http.StatusGatewayTimeout:
		return codes.DeadlineExceeded
	case http.StatusNotImplemented:
		return codes.Unimplemented
	case http.StatusServiceUnavailable:
		return codes.Unavailable
	default:
		if httpStatus >= http.StatusInternalServerError {
			return codes.Internal
		}
		return codes.Unknown
	}
}
