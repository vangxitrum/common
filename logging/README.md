# logging

Builds the process logger from its own configuration. This is the config layer
over [`logger`](../logger/README.md): `logger` is the `slog.Handler`, `logging`
is the `Config` that constructs one and the parsing that validates it.

The `Config` lives here, next to the code that consumes it, rather than in a
central config package: a package owns its settings, and the root `Config`
composes them.

```go
import "gitlab.internal/tuan.quang.tran/aioz-common/logging"
```

## Usage

```go
log := logging.Bootstrap()   // stderr, text, info, redacting - for use before config loads

handler, levelVar, err := logging.New(cfg.Logging)
if err != nil {
    return err
}
slog.SetDefault(slog.New(handler))
defer handler.Shutdown(ctx)
```

`levelVar` is a live `*slog.LevelVar`, so the level can be retuned on a running
process - that is what the debug server's `/logging` endpoint writes to.

## Configuration

The struct tags are read by [`config`](../config/README.md), so these become
flags, YAML keys and generated documentation without further wiring. The `log`
prefix below is the name the embedding struct gives the field, not something
this package chooses.

| key | default | meaning |
| --- | --- | --- |
| `log.level` | `info` (`debug` in dev) | minimum level: debug, info, warn, error |
| `log.format` | `text` (`json` in release) | encoding: text or json |
| `log.add-source` | `false` (`true` in dev) | annotate records with `file:line` |
| `log.async-buffer-size` | `4096` | records buffered before dropping starts |
| `log.redact` | (none) | attribute keys logged as `[redacted]`, beyond the built-in list |

Every console and file timestamp is UTC, whatever the host's `TZ`. The `json`
format writes `time` as RFC 3339 with nanoseconds, ending in `Z`, and `level`
as the full word: `DEBUG`, `INFO`, `WARN`, `ERROR` or `CRITICAL`. The `text`
format keeps the three-letter codes. See
[Output formats](../logger/README.md#output-formats).

Each optional sink is gated by its own `Enabled` flag rather than by a nil
pointer, because `config` cannot bind pointer fields.

**File sink** (`log.file.*`): `enabled`, `path`, `format`, `buffer-size`,
`flush-interval`, `max-size` (rotate above this many bytes), `max-backups`
(`0` keeps all).

**Graylog GELF sink** (`log.graylog.*`): `enabled`, `url`, `facility`,
`service` (blank uses the info's service, then the hostname), `timeout`,
`index-fields` (blank sends all).

**Elasticsearch sink** (`log.elasticsearch.*`): `enabled`, `url` (base URL, no
path), `data-stream`, `bearer-token` / `api-key` / `username` + `password`,
`batch-size`, `flush-interval`, `timeout`, `index-fields`. `host.name` is
always the hostname.

**Loki sink** (`log.loki.*`): pushes batches to Grafana Loki. See
[the sink](../logger/README.md#loki) for what a record becomes.

| key | default | meaning |
| --- | --- | --- |
| `log.loki.enabled` | `false` | ship logs to Loki |
| `log.loki.url` | (none) | base URL, required when enabled; the sink appends `/loki/api/v1/push` |
| `log.loki.bearer-token` | (none) | bearer token; wins over basic auth |
| `log.loki.username` / `log.loki.password` | (none) | basic auth |
| `log.loki.tenant-id` | (none) | sent as `X-Scope-OrgID`; blank sends no header |
| `log.loki.batch-size` | `500` | records buffered before a push |
| `log.loki.max-batch-bytes` | `1048576` | bytes buffered before a push |
| `log.loki.max-line-bytes` | `262144` | longest log line; a longer one is truncated |
| `log.loki.flush-interval` | `5s` | how often a partial batch is pushed anyway |
| `log.loki.timeout` | `10s` | HTTP request timeout |
| `log.loki.stream-labels` | (none) | attributes promoted to stream labels; blank promotes `component` |
| `log.loki.structured-metadata` | `true` | attach structured metadata; needs Loki 3.x |
| `log.loki.disable-gzip` | `false` | send push bodies uncompressed |

`url` and `bearer-token` are read from the configuration but are not
command-line flags. `Validate` rejects a `url` that is blank, has no `http://`
or `https://` scheme, names no host, or already ends in `/loki/api/v1/push`.

Keep `stream-labels` to attributes with a small, fixed set of values. Every
distinct combination of label values is a separate stream in Loki, so an id
there degrades the whole server.

A `LokiConfig` built in Go rather than bound by `config` has
`StructuredMetadata` false unless it is set.

**What a document says the process is** comes from the process's
`deployenv.Info` (`debug.info.*`, see [`stats`](../stats/README.md)), passed
with `logging.WithInfo`. It is the record the debug server labels `/metrics`
with, so logs and metrics of one process cannot disagree:

| Elasticsearch field | Loki label | JSON console and file | from | without `WithInfo` |
| --- | --- | --- | --- | --- |
| `service.name` | `app` | `service` | `info.service` | the hostname; no field in JSON |
| `service.role` | `role` | `role` | `info.role` | no field |
| `service.environment` | `env` | `env` | `info.env` ([`deployenv`](../deployenv/README.md)) | no field |

The Loki labels have the names and values of the `/metrics` labels, so one
selector finds a process in both. In JSON console and file output a record's
own `service`, `role` or `env` attribute wins. The text format is not stamped.

The env must be `staging`, `production` or blank: staging and production of
one service share a data stream, and this is the field that tells them apart.
Anything else fails `New`.

```go
info, err := cfg.Debug.Info.Resolve()
handler, levelVar, err := logging.New(cfg.Logging, logging.WithInfo(info))
```

**Sampling** (`log.sampling.*`): `enabled`, `tick` (the window), `initial`
(records that always pass per window), `thereafter` (after the burst, every
Nth record passes).

## Redaction

`New` and `Bootstrap` log the value of a sensitive attribute as `[redacted]`,
in every output - stdout, file, Graylog, Elasticsearch and Loki - and whether the attribute came
from `With`, from the context or from the record:

```go
log.Info("login", "email", email, "password", pw)
// ... email=alice@example.com password=[redacted]
```

A key is sensitive when, lowercased and with `-` written as `_`, it is one of
`RedactKeys()` or `log.redact` **exactly**: `password`, `passwd`, `secret`,
`client_secret`, `api_secret`, `secret_key`, `private_key`, `token`,
`access_token`, `refresh_token`, `id_token`, `auth_token`, `authorization`,
`proxy_authorization`, `cookie`, `set_cookie`, `otp`, `api_key`, `x_api_key`.
Every attribute inside a group with one of those names is redacted too.

Exact, not substring: `passwordless` and `token_count` are not secrets, and a
logger that redacts them teaches people to ignore `[redacted]`. `code`, `key`
and `session` are too common to claim; add them to `log.redact` where they are
secrets. Nothing is allocated for an attribute that is left alone.

This is a **safety net**, not the control. It sees keys, not values: a token
inside an `http.Header`, a struct or a request body is logged as it is. Keep
secrets in [`secret.Token`](../secret/README.md), which redacts itself
wherever it is formatted, and never log whole headers or bodies. A public
value under a sensitive name (a public key logged as `api_key`) is redacted:
rename the attribute.

## API

| | |
| --- | --- |
| `Bootstrap() *slog.Logger` | a plain, redacting stderr logger for use before configuration is loaded |
| `New(Config) (*logger.Handler, *slog.LevelVar, error)` | build the configured, redacting handler |
| `(Config) Validate() error` | check level, format and sink settings |
| `Levels()` / `Formats()` | accepted names, for shell completion |
| `ParseLevel` / `ParseFormat` | name to `slog.Level` / `logger.Format` |
| `RedactAttr(extra ...string)` | the `ReplaceAttr` that `New` and `Bootstrap` install, for a handler built by hand |
| `RedactKeys() []string` | the built-in sensitive keys |
| `Redacted` | `"[redacted]"` |
| `Error` | the `errs.Tag` this package wraps failures with |
