# aiozkey

Makes the keys and secrets aioz-common's packages load, so what it writes is exactly what they read back.

It is a thin shell over the library: everything that decides what a key looks like lives in [`jwt`](../../jwt/README.md) and [`tlsconfig/certgen`](../../tlsconfig/certgen/certgen.go), and is tested there.
A hand-rolled `openssl` recipe drifts from what `jwt.LoadKeyRing` expects, and a service finds out only when it fails to start.

## Install

```bash
go install gitlab.internal/tuan.quang.tran/aioz-common/tools/aiozkey@latest
```

It needs Go 1.26 or newer and the setup every private module here needs: `GOPRIVATE=gitlab.internal` and git access to `gitlab.internal`.
`@latest` is the newest `tools/aiozkey/v*` tag; pin one, such as `@v0.1.0`, to get the same binary every time.
`aiozkey version` prints the version that was installed.

It is a module of its own, apart from aioz-common's root module, because the root `go.mod` carries a `replace` directive (gogo/protobuf, for depin's go-sdk) and `go install <path>@<version>` refuses any module that has one.
It requires a released aioz-common, so what it builds is what its tests ran against.

## jwt keygen

```bash
aiozkey jwt keygen --dir /etc/coord/jwt --name 2026-10
```

```
name:    2026-10
kid:     PpibHNGWrO8dTCtm_FC1Zu4V0MM0pbAAmIkrJ6DLEkQ
alg:     EdDSA
private: /etc/coord/jwt/2026-10.pem
public:  /etc/coord/jwt/2026-10.pub.pem
```

It writes a signing key pair in the layout `jwt.LoadKeyRing` reads: `<name>.pem` with mode 0600 and `<name>.pub.pem` with mode 0644.
The `kid` is the key's RFC 7638 thumbprint, the one `LoadKeyRing` assigns and every token it signs carries.
The name is what you pass to `LoadKeyRing` as the active key.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--dir` | required | Directory for the private key, created with mode 0700. |
| `--name` | required | Key name, for example `2026-10`. |
| `--public-dir` | `--dir` | Directory for the public key; a separate one is a verify-only key ring. |
| `--type` | `ed25519` | `ed25519`; `rsa` for verifiers without EdDSA support; or the post-quantum `ml-dsa-65` (tokens about 4.6 KB) or `ml-dsa-44` (about 3.4 KB). ML-DSA needs aiozkey built with Go 1.27, and every verifier of the tokens must support it. |
| `--rsa-bits` | `3072` | RSA size; under 3072 is refused. |

An existing file is never overwritten, because it may be the only copy of a key whose tokens are still in flight; pick a new name.
If the public key cannot be written, the private key this run just created is removed again, so a run leaves both files or neither.
For rotating keys, see the three-step procedure in the [`jwt` README](../../jwt/README.md).

## jwt secret

```bash
aiozkey jwt secret --alg HS256
```

It prints a random HMAC secret of exactly the length `jwt.NewHMACSigner` requires (32 bytes for HS256, 48 for HS384, 64 for HS512) once, on stdout.
Nothing else keeps a copy, so pipe it straight into the secret store.
The secret is never a flag value, so it never lands in shell history.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--alg` | `HS256` | `HS256`, `HS384` or `HS512`. |
| `--encoding` | `base64` | `base64` (standard, padded) or `hex`. The service must decode with the same one. |

## tls

Certificates for [`tlsconfig`](../../tlsconfig/README.md): an internal CA, server certificates, and client certificates for mutual TLS.
For development, tests and small deployments; production certificates come from cert-manager or Vault in the same layout, so a service does not care which one issued its files.

```bash
aiozkey tls ca      --dir ./tls                                  # ./tls/ca.pem, ./tls/ca.key.pem
aiozkey tls service --ca ./tls/ca.pem --dir ./tls --name invoice --dns invoice.internal --ip 10.0.0.7
aiozkey tls service --ca ./tls/ca.pem --dir ./tls --name billing --dns billing.internal
aiozkey tls inspect ./tls/billing.pem
```

Each service gets **one** certificate, from `service`: it serves under the names other services dial and calls as `spiffe://aioz/<name>`, so the same `<name>.pem` and `<name>.key.pem` go into the service's gRPC server and its gRPC clients.
Every server trusts the root, `ca.pem`, so adding a service never changes another service's config.

With an intermediate, the root key signs once and goes back into the vault:

```bash
aiozkey tls intermediate --ca ./tls/ca.pem --dir ./tls --name services-ca
aiozkey tls service --ca ./tls/services-ca.pem --dir ./tls --name invoice --dns invoice.internal
```

```
cert file: tls/billing.pem
key file:  tls/billing.key.pem
subject:   CN=billing
issuer:    CN=ca
serial:    5f0c...
key:       ECDSA P-256
ca:        false
valid:     2026-12-07T09:55:00Z to 2027-03-07T10:00:00Z
uri:       spiffe://aioz/billing
identity:  billing
```

Every certificate is `<name>.pem` (mode 0644) and its PKCS#8 key `<name>.key.pem` (mode 0600), in a directory created with mode 0700.
An existing file is never overwritten, and a run that fails leaves neither file behind.

- **ca** makes a self-signed root CA, valid 5 years by default. It signs service certificates, or one level of intermediate CA (path length one). Its key must stay on the machine that issues certificates; services need only `ca.pem`.
- **intermediate** issues an intermediate CA from the root, valid 1 year by default and never past the root. It signs service certificates only (path length zero). Pass it as `--ca` to `service`, `server` and `client`: what it issues is written with the intermediate after the certificate, so `<name>.pem` carries the chain and services keep trusting only the root's `ca.pem`. A root made by an earlier aiozkey (path length zero) cannot sign one.
- **service** is the usual one. `--name` is the identity, carried as the URI SAN `spiffe://aioz/<name>`: what `tlsconfig.Identity` reads and a gRPC server's `allowed-clients` lists, so it must be a DNS label (lowercase letters, digits and `-`). It needs at least one `--dns` or `--ip` (repeatable, or comma-separated): the names other services dial.
- **server** and **client** issue a server-only or client-only certificate, for a process that only serves (a third-party caller with its own identity) or only calls (a worker with no port).
- **inspect** prints every certificate in a PEM file: subject, SANs, validity, key type, and the client identity if there is one.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--dir` | required | Directory to write to. |
| `--name` | `ca` for `ca`, required otherwise | File name without extension; for `service` and `client`, the service name. |
| `--ca` | required for `intermediate`, `service`, `server`, `client` | The issuing CA certificate: the root, or an intermediate. |
| `--ca-key` | `--ca` with `.pem` replaced by `.key.pem` | The CA private key. |
| `--type` | `ecdsa` | `ecdsa` (P-256) or `rsa` (3072 bits). |
| `--validity` | `43800h` (CA), `8760h` (intermediate), `2160h` (others) | How long the certificate is valid. A certificate may not outlive its CA. |

The certificates are classical (ECDSA or RSA) on purpose.
A post-quantum signature only matters once a quantum computer exists, and TLS stacks do not accept ML-DSA certificates yet; the key exchange, which protects traffic recorded today, is already post-quantum through `tlsconfig`.

## version

`aiozkey version` prints the build stamp from [`version`](../../version/README.md): version, commit, build time and Go version.

## Releasing

Tag the commit with `tools/aiozkey/vX.Y.Z`, the prefix Go looks for in a nested module, and push the tag; `@latest` moves to it.
The root module's `vX.Y.Z` tags do not release aiozkey, and its tags do not release aioz-common.

CI lints and tests it with `GOWORK=off` (`make lint-modules test-tools`), against the aioz-common version its `go.mod` requires.
When it needs a change to aioz-common that is not released yet, build against the checkout with a local workspace, which `.gitignore` keeps out of commits:

```bash
go work init . ./tools/aiozkey
```

Release aioz-common first, then `go get gitlab.internal/tuan.quang.tran/aioz-common@<that tag>` here, then tag aiozkey.
