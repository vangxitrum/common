# grpcclient

Builds a configured gRPC client connection: TLS or mutual TLS, keepalive, message sizes, a default call deadline, request-id propagation and metrics.
It is the gRPC counterpart of [`httpclient`](../httpclient/README.md), and the client half of [`grpcapi`](../grpcapi/README.md).

```go
import "gitlab.internal/tuan.quang.tran/aioz-common/grpcclient"
```

## Usage

```go
conn, err := grpcclient.New(log, cfg.Invoice, grpcclient.WithInfo(cfg.Debug.Info))
defer conn.Close()
client := invoicepb.NewInvoiceServiceClient(conn)
```

One connection per dependency, kept for the life of the process: it multiplexes every call over HTTP/2.
Like `grpc.NewClient`, `New` does not dial; the first call connects.

```yaml
invoice.target: dns:///invoice.internal:9090
invoice.tls.mode: mtls
invoice.tls.ca-file: /etc/billing/tls/ca.pem
invoice.tls.cert-file: /etc/billing/tls/billing.pem   # billing's own certificate, the one its server uses too
invoice.tls.key-file: /etc/billing/tls/billing.key.pem
```

## TLS

`tls.mode` is `off`, `tls` or `mtls`, and has no default in a release build. `off` logs a warning and is refused in production.
`tls` and `mtls` use [`tlsconfig.Internal`](../tlsconfig/README.md): TLS 1.3 only, and with `mtls` only a post-quantum key exchange.
With `mtls` the client presents `cert-file`; the service name in its `spiffe://aioz/<name>` URI SAN is what the server's `allowed-clients` checks.
It is the same certificate the service's own `grpcapi` server presents: `aiozkey tls service --name <service>` makes it.

## Deadlines

A call whose context has no deadline gets `call-timeout` (30s). A gRPC call with no deadline waits forever on a server that accepted it and never answers.
A caller that sets its own deadline keeps it.

## Request ids and metrics

The request id on the context (`httpclient.WithRequestID`, which `grpcapi` and `httpapi` set for every incoming request) goes out as `x-request-id` metadata, unless the caller already set one.
`grpc_client_calls` (tagged by `name`, `method` and `code`) and `grpc_client_call_duration` (by `name` and `method`) record every unary call.

`WithDialOptions` appends anything else - a resolver, a balancing policy, a tracing interceptor - after the options `New` sets.
