# tlsconfig

Builds the `*tls.Config` every aioz-common client and server uses, so the TLS policy lives in one place.

```go
import "gitlab.internal/tuan.quang.tran/aioz-common/tlsconfig"
```

## Why

Go negotiates the hybrid post-quantum key exchanges (`X25519MLKEM768`, and from Go 1.26 `SecP256r1MLKEM768` and `SecP384r1MLKEM1024`) only while `tls.Config.CurvePreferences` is left empty.
A package that sets it, even to "harden" TLS, silently turns post-quantum off.
Traffic recorded today could then be decrypted once a quantum computer exists ("harvest now, decrypt later").
Building every config here keeps that from happening.

## Policies

| Policy | For | TLS version | Key exchange |
| --- | --- | --- | --- |
| `Internal` | Connections whose both ends we run: gRPC, redis, rabbitmq | 1.3 only | Go defaults (post-quantum preferred). With **mutual TLS**: post-quantum hybrids **only**. |
| `Public` | Parties we do not control | 1.2 and 1.3 | Go defaults: post-quantum preferred, classical allowed |

`Internal` restricts the key exchange only when the connection uses mutual TLS.
With mutual TLS both ends are our Go services.
Without it, the server may be a redis or rabbitmq whose TLS library does not do ML-KEM yet (OpenSSL before 3.5), and requiring it would only break the connection.

Keeping the classical groups enabled under `Public` does not let an attacker downgrade a peer that can do post-quantum: TLS 1.3 signs the whole handshake.

## Usage

```go
// A gRPC server that requires client certificates.
serverTLS, err := tlsconfig.Server(tlsconfig.Internal, tlsconfig.ServerConfig{
	CertFile:     "/etc/svc/tls/server.pem",
	KeyFile:      "/etc/svc/tls/server.key.pem",
	ClientCAFile: "/etc/svc/tls/ca.pem", // set: mutual TLS
})

// A client presenting its own certificate.
clientTLS, err := tlsconfig.Client(tlsconfig.Internal, tlsconfig.ClientConfig{
	CAFile:   "/etc/svc/tls/ca.pem",
	CertFile: "/etc/svc/tls/billing.pem",
	KeyFile:  "/etc/svc/tls/billing.key.pem",
})
```

`ServerConfig` and `ClientConfig` carry `help` and `default` tags, so they embed in a service config and bind like every other aioz-common config.

## Certificates

- **Checked at startup.** A missing file, a key that does not match its certificate, a certificate that is expired or not yet valid, or a CA file with no PEM certificate in it is an error from `Server` or `Client`. It is never the first handshake that finds out.
- **Reloaded on change.** The certificate and key are re-read when either file's modification time changes, checked at most every 5 seconds. A rotation by cert-manager, Vault or `aiozkey` needs no restart.
- **A half-finished rotation keeps the old pair.** If the new certificate is written before its key, the reload fails and the previous pair keeps serving; the next check tries again. The monkit events `tls_cert_reloaded` and `tls_cert_reload_failed` record both outcomes.
- CA bundles are read once, at startup. Rotating a CA means a restart, and in practice a period where both the old and new CA are in the bundle.

## Observing what was negotiated

```go
c := tlsconfig.Describe(resp.TLS) // or conn.ConnectionState()
// c.Version: "1.0" | "1.1" | "1.2" | "1.3" | "unknown"
// c.Group:   "pq" | "classical" | "none"
```

Both fields come from closed sets, so they are safe as metric tags.
`IsPostQuantum(tls.CurveID)` answers the same question for a raw key-exchange id.
