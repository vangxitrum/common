# grpcapi

Builds a configured gRPC server: listener, TLS or mutual TLS, the interceptor chain, health, keepalive and reflection.
It is the gRPC counterpart of [`httpapi`](../httpapi/README.md); [`grpcclient`](../grpcclient/README.md) is the client half.

```go
import "gitlab.internal/tuan.quang.tran/aioz-common/grpcapi"
```

## Usage

```go
server, err := grpcapi.New(ctx, log, cfg.RPC, []grpcapi.Module{helloEndpoint, invoiceRPC},
	grpcapi.WithInfo(cfg.Debug.Info),   // refuses tls.mode off in production
	grpcapi.WithDomain("aioz-invoice"), // scopes error reasons; defaults to Info.Service
)
// lifecycle: server.Run(ctx), server.Close()
```

A slice implements `Module` (`Name`, `Register(grpc.ServiceRegistrar)`) next to its HTTP endpoint.
A blank `address` disables the server: check `cfg.Enabled()` before calling `New`.

## TLS

| `tls.mode` | Server                                                          | Use                                                  |
| ---------- | --------------------------------------------------------------- | ---------------------------------------------------- |
| `off`      | plaintext; logs a warning at startup; **refused in production** | local development                                    |
| `tls`      | presents `cert-file`                                            | a server whose callers are identified some other way |
| `mtls`     | also requires a client certificate chaining to `client-ca-file` | service to service, the house default                |

In a release build `tls.mode` has no default: whether traffic is encrypted is a decision each deployment makes.
A dev build defaults to `off`.

`tls` and `mtls` use [`tlsconfig.Internal`](../tlsconfig/README.md): TLS 1.3 only, and with `mtls` only the hybrid post-quantum key exchanges (X25519MLKEM768 and friends).
Every caller is one of our Go services, so nothing has to stay compatible with a peer that cannot do them.
Certificates are checked at startup and re-read when they change on disk, so cert-manager rotation needs no restart.

With `mtls`, a client's identity is the service name in its certificate's `spiffe://aioz/<name>` URI SAN, the shape `aiozkey tls service` and cert-manager's csi-driver-spiffe issue.
Each service has one certificate (`aiozkey tls service`) that it both serves and calls with, and every server trusts the root CA, so adding a service changes no other service's config.
`tls.allowed-clients` lists the names that may call; empty allows any certificate the CA issued.
The check runs in the TLS handshake, so a caller that is not allowed reaches nothing: no handler, stream, health check or reflection.
A handler reads the caller with `grpcapi.CallerFrom(ctx)`, and every call's log line carries it as `caller`.

```yaml
rpc.address: 0.0.0.0:9090
rpc.tls.mode: mtls
rpc.tls.cert-file: /etc/invoice/tls/invoice.pem # from aiozkey tls service --name invoice
rpc.tls.key-file: /etc/invoice/tls/invoice.key.pem
rpc.tls.client-ca-file: /etc/invoice/tls/ca.pem # the root: trusts every service it issued
rpc.tls.allowed-clients: [billing, worker]
```

To call it with grpcurl:

```bash
grpcurl -cacert ca.pem -cert billing.pem -key billing.key.pem invoice.internal:9090 list   # as the billing service
```

## Health

The standard `grpc.health.v1` service answers on the main port: `SERVING` once `Run` starts, `NOT_SERVING` as soon as shutdown begins, so a load balancer drains the instance first.

A Kubernetes gRPC probe cannot speak TLS. `health-address` adds a plaintext listener that serves the health service and nothing else, sharing the main port's status.
The kubelet probes the pod IP, so bind it where the probe reaches it (`0.0.0.0:9091`), and point the probe at that port.
Alternatively, probe the HTTP server's `/healthz`.

## Interceptors

Outermost first: request id, metrics, logger, recovery, errors.

- **Request id.** Taken from the `x-request-id` metadata or made, sent back in the response header, and stored where `httpclient` and `grpcclient` find it, so every call the handler makes onward carries the same id. `RequestIDFrom(ctx)` reads it.
- **Metrics.** `calls`, `call_duration` and `call_codes`, tagged by method.
- **Logger.** One record per call, at error for `Internal`, `Unknown`, `DataLoss` and `Unavailable`, warn for any other failure.
- **Recovery.** A panic becomes `Internal` and a log line with the stack, not a dead process.
- **Errors.** An `apierr` error becomes the gRPC code for its HTTP status, with its reason slug in a `google.rpc.ErrorInfo` detail (`ReasonOf(err)` reads it); a 5xx message never reaches the client; an unclassified error is `Internal`.

## Keepalive

The server pings an idle client after `keep-alive-time` (2h) and drops it after `keep-alive-timeout` (20s) without an answer.
A client may ping no more often than `keep-alive-min-time` (1m); `grpcclient` pings every 5 minutes by default.
