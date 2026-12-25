# aioz-logger

A `slog.Handler` for Go that adds async dispatch, buffered file output, Graylog (GELF), Elasticsearch and Loki shipping, and per-level sampling on top of the standard `log/slog` pipeline. No custom logger type — create the handler, pass it to `slog.New` or `slog.SetDefault`, and use the standard `slog` API everywhere.

## Features

- **Unified format** — same `[timestamp] LEVEL msg key=value` text format (or JSON) across all outputs
- **Non-blocking** — records are queued on a channel; callers never block on slow sinks
- **Log sampling** — initial burst + every-Nth rate limiting per level per time window
- **Buffered file output** — `bufio.Writer` with periodic flush, configurable buffer size, size-based rotation, and backup retention
- **Graceful shutdown** — drains the async queue, flushes buffers, then closes files
- **Graylog (GELF)** — ships structured logs to a Graylog GELF HTTP input
- **Elasticsearch** — batches structured logs into a data stream through the bulk API
- **Loki** — batches structured logs to Grafana Loki's push API, gzipped, with bounded stream labels
- **Context-aware fields** — attach attributes to a `context.Context`; they appear on every log call using that context

## Requirements

- Go 1.21+

## Installation

```sh
go get gitlab.internal/tuan.quang.tran/aioz-common
```

## Quick start

```go
package main

import (
    "context"
    "log/slog"
    "time"

    logger "gitlab.internal/tuan.quang.tran/aioz-common/logger"
)

func main() {
    h, err := logger.New(logger.Config{
        Level:  slog.LevelInfo,
        Format: logger.FormatText,
    })
    if err != nil {
        panic(err)
    }
    defer func() {
        ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
        defer cancel()
        h.Shutdown(ctx)
    }()

    slog.SetDefault(slog.New(h))

    slog.Info("server started", "port", 8080)
    slog.Warn("high memory usage", "used_mb", 512)
    slog.Error("request failed", "status", 500, "path", "/api/v1/users")
}
```

Output (colorized on terminals):

```
[2026-05-08 12:00:00.000] INF server started port=8080
[2026-05-08 12:00:00.001] WRN high memory usage used_mb=512
[2026-05-08 12:00:00.002] ERR request failed status=500 path=/api/v1/users
```

## Configuration reference

```go
logger.Config{
    // Minimum level to emit. Accepts slog.LevelDebug/Info/Warn/Error
    // or a *slog.LevelVar for runtime level changes.
    Level: slog.LevelInfo,

    // FormatText: colorized "key=value" on stdout, plain text to file.
    // FormatJSON: JSON objects on stdout and to file.
    Format: logger.FormatText,

    // Include caller file:line in every record.
    AddSource: false,

    // Optional: rewrite or drop each attribute before any output sees it.
    // Applied to attributes from With, the context and the record alike,
    // with their group path; an empty Key drops the attribute.
    // logging.New installs logging.RedactAttr here.
    ReplaceAttr: logging.RedactAttr(),

    // Channel capacity for async dispatch. 0 → 4096.
    // Records are dropped (never blocked) when the channel is full.
    AsyncBufferSize: 4096,

    // Optional: rate-limit logs per level.
    Sampling: &logger.SamplingConfig{...},

    // Optional: write logs to a rotating file.
    File: &logger.FileConfig{...},

    // Optional: ship logs to Graylog.
    Graylog: &logger.GraylogConfig{...},

    // Optional: ship logs to Elasticsearch.
    Elasticsearch: &logger.ElasticsearchConfig{...},

    // Optional: ship logs to Grafana Loki.
    Loki: &logger.LokiConfig{...},

    // Optional: what this process is. Stamped as "service", "role" and "env"
    // on JSON console and file records, and used by the Elasticsearch and
    // Loki sinks where their own fields are blank.
    // logging.New fills these from logging.WithInfo.
    Service: "backend",
    Role:    "api",
    Env:     "production",
}
```

## Handler API

`Handler` implements `slog.Handler` and additionally exposes:

| Method | Description |
|--------|-------------|
| `Shutdown(ctx) error` | Drains the async queue, flushes and closes all sinks |
| `Dropped() uint64` | Count of records dropped due to a full async buffer |

Keep the `*Handler` reference for lifecycle management; use `*slog.Logger` (from `slog.New(h)`) for logging.

## Async dispatch

All log calls return immediately. Records are processed by a single background goroutine that calls sinks (file, Graylog, Elasticsearch, Loki) sequentially. When the channel is full, new records are dropped rather than blocking the caller.

```go
slog.Info("this returns immediately regardless of sink speed")

fmt.Println("dropped:", h.Dropped())
```

## Log sampling

Sampling limits throughput per log level using a sliding time window. Useful for high-frequency paths (e.g. per-request info logs) where full fidelity is unnecessary.

```go
h, _ := logger.New(logger.Config{
    Level: slog.LevelDebug,
    Sampling: &logger.SamplingConfig{
        Tick:       time.Second, // window size
        Initial:    100,         // first 100 records per window pass unconditionally
        Thereafter: 10,          // after that, every 10th record passes
    },
})
```

Sampling is applied per level independently — a burst of errors does not consume the info quota.

### Per-level overrides

Use `Levels` to apply different parameters to specific log levels. Any zero field in a level entry inherits the global value.

```go
Sampling: &logger.SamplingConfig{
    Tick:       time.Second,
    Initial:    100,
    Thereafter: 100,

    Levels: map[slog.Level]logger.LevelSamplingConfig{
        slog.LevelDebug: {Initial: 10, Thereafter: 5},    // aggressive: 10/s then every 5th
        slog.LevelWarn:  {Tick: 5 * time.Second, Initial: 500}, // wider window for warnings
        slog.LevelError: {Initial: 10_000, Thereafter: 1}, // near-unlimited for errors
    },
},
```

## File output

```go
h, _ := logger.New(logger.Config{
    File: &logger.FileConfig{
        Path:   "/var/log/myapp/app.log",
        Format: logger.FormatJSON,

        // Write buffer size. bufio flushes automatically when full,
        // bounding peak memory usage to this value. Default: 64 KB.
        BufferSize: 64 * 1024,

        // How often the buffer is flushed to disk. Default: 5s.
        FlushInterval: 5 * time.Second,

        // Rotate when the file reaches this size. Default: 100 MB.
        MaxSize: 100 * 1024 * 1024,

        // Number of rotated backup files to keep (app.log.1, app.log.2, …).
        // 0 = unlimited backups with timestamp suffixes.
        MaxBackups: 7,
    },
})
```

### Rotation behavior

When the file reaches `MaxSize`:

1. The buffer is flushed and the current file is closed.
2. If `MaxBackups > 0`: `app.log.N` (oldest) is deleted, backups are shifted (`app.log.N-1` → `app.log.N`), then the current file is renamed to `app.log.1`.
3. If `MaxBackups == 0`: the current file is renamed with a UTC timestamp suffix (e.g. `app.log.20260508-120000.000`).
4. A new `app.log` is opened.

### Graceful shutdown

Always call `Shutdown` before exiting to flush buffered data and close files:

```go
ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
defer cancel()
if err := h.Shutdown(ctx); err != nil {
    fmt.Fprintln(os.Stderr, "logger shutdown:", err)
}
```

`Shutdown` drains the async queue first (all queued records are written to sinks), then flushes and closes the file. No records are lost as long as the context does not expire.

## Graylog

```go
h, _ := logger.New(logger.Config{
    Graylog: &logger.GraylogConfig{
        URL:      "http://graylog.internal:12201/gelf",
        Facility: "backend",
        Service:  "payment-service",
        Timeout:  5 * time.Second,
    },
})
```

Records are sent as GELF 1.1 JSON over HTTP. All `slog` attributes are forwarded as additional GELF fields (prefixed with `_`). ANSI color codes are stripped automatically. Graylog HTTP calls run inside the async consumer goroutine, so they never block log callers.

### Custom index fields

By default every log attribute is forwarded to Graylog. Use `IndexFields` to restrict which attributes are sent — useful for keeping the Graylog index lean and avoiding high-cardinality fields (e.g. full stack traces, large payloads).

```go
Graylog: &logger.GraylogConfig{
    URL:     "http://graylog.internal:12201/gelf",
    Service: "api-server",
    // Only these attributes are forwarded as GELF additional fields.
    // Everything else (stacktrace, request_body, …) is omitted.
    IndexFields: []string{"trace_id", "user_id", "env", "region", "status"},
},
```

When `IndexFields` is empty (the default), all attributes are forwarded.

## Elasticsearch

```go
logger.Config{
    Elasticsearch: &logger.ElasticsearchConfig{
        URL:         "https://logs.example.com", // base URL; /_bulk is appended
        DataStream:  "logs-aioz-backend",
        BearerToken: "...",       // or APIKey, or Username/Password
        Service:     "backend",   // service.name on every document
        Role:        "api",       // service.role on every document
        Host:        "vps-1",     // host.name on every document

        // The attributes worth a permanent mapping entry. Everything else
        // still ships, under log.extra, unmapped.
        IndexFields: []string{"service", "role", "env", "region"},
    },
}
```

Documents are ECS-shaped, so a Kibana data view over `logs-aioz-*` works
without configuring fields: `@timestamp`, `message`, `log.level`
(`DEBUG`/`INFO`/`WARN`/`ERROR`/`CRITICAL`), `log.origin.file.name` from
`AddSource`, `log.origin.stack_trace` from a `callstack`, `error.message` from
an `error` attribute, and `trace.id` from a `trace_id` attribute. ANSI
coloring is stripped.

### A service declares what it searches by

The record's attributes are flattened into key-value pairs before they reach a
sink - a group logs as `outer.inner`, a `LogValuer` is resolved, `ReplaceAttr`
has already run - and the sink then has to decide where each pair goes.

`IndexFields` is that decision. A declared attribute is written where
Elasticsearch maps it, as `labels.<name>` or, for a name with an ECS home, that
field. Everything else is written to `log.extra`, which the index template maps
with `"enabled": false`.

```
{
  "@timestamp": "...",
  "message": "upload failed",
  "service": { "name": "backend", "role": "api" },
  "labels":  { "env": "prod" },            <- declared: keyword, filterable
  "log": { "level": "ERROR", "extra": {    <- everything else: stored, unmapped
      "attempt": 3,
      "part_number": 7
  }}
}
```

Both halves are shipped. The difference is the mapping: a field Elasticsearch
maps is a field that stays in the mapping for ever, and an index has a field
limit - a thousand by default - that a service inventing attribute names at
runtime will eventually reach. `log.extra` is in `_source`, so it is there in
Discover and in an API response; it just cannot be filtered or aggregated on.

`IndexFields` empty takes `logger.DefaultIndexFields`, which is `service`,
`role` and `component`. Each names a dimension a dashboard splits by rather
than a detail of one event, which is what earns a permanent mapping entry.
`component` - the [named logger](#named-loggers) - is written to `log.logger`,
the ECS field for a logger's name. `env`, `region` and
`group` are the usual additions. A request id is usually not one: there is one
value per request, and correlation is what `trace.id` is for.

Four attributes are always written where ECS puts them, declared or not:
`source`, `error`, the stack trace, and `trace_id`. They describe the event
rather than a dimension of it, and a stack trace filed under an unmapped object
is a stack trace nobody can search for.

`Service`, `Role` and `Host` are stamped on every document from the config. A
record attribute of the same name wins, because the call site knew something
the process-wide setting did not. `Role` is fixed for the process - `api`,
`worker`, `job-runner` - so that a service deployed as several of them can be
told apart; it is config rather than a per-record attribute because a value
that can be forgotten at a call site will be.

This is not `GraylogConfig.IndexFields`, which drops what it does not list.

Unlike the Graylog sink, which POSTs one record at a time, this one batches:
`BatchSize` records (default 500) or `FlushInterval` (default 5s), whichever
comes first, and `Close` flushes what is left. Batching matters because the
sink runs on the single async consumer goroutine, so a per-record round trip
would show up as a rising `Handler.Dropped()` rather than as slow logging.

A rejected batch is reported and dropped, not retried - buffering for an
Elasticsearch that is down is the failure mode that must not take the service
with it.

Sending the bearer token rather than a password is the point of the
`BearerToken` field: a reverse proxy in front of Elasticsearch checks the token
and swaps in the real credentials, so no Elasticsearch password is deployed
alongside the service.

## Loki

```go
logger.Config{
    Loki: &logger.LokiConfig{
        URL:         "https://logs.example.com", // base URL; /loki/api/v1/push is appended
        BearerToken: "...",        // or Username/Password
        TenantID:    "",           // X-Scope-OrgID, for a multi-tenant Loki
        Service:     "backend",    // app label
        Role:        "api",        // role label
        Env:         "production", // env label
        Host:        "vps-1",      // host label

        // Attributes promoted to stream labels. Low-cardinality only.
        StreamLabels: []string{"component"},
    },
}
```

A record is split in three:

| part | holds |
| --- | --- |
| stream labels | `app`, `role`, `env`, `host`, `level` (lowercase) and the `StreamLabels` attributes; a blank one is left out |
| structured metadata | `trace_id`, `source`, `error`; `http_method`, `http_status` and `url_path` of a `group=api` record; `db_operation` of a `group=db` record |
| log line | JSON: `time`, `level`, `msg` and every attribute, including `callstack` and the metadata fields |

```logql
{app="backend", env="production", level="error"} | trace_id="abc123" | json
```

### Stream labels must stay few

Loki keeps one stream per distinct combination of label values, and many small
streams make it slow and memory-hungry. `StreamLabels` is for an attribute with
a small, fixed set of values. **Never promote an id**: a `user_id`, `trace_id`
or URL creates a stream per value. Those are searched through structured
metadata, or with `| json` on the line.

`StreamLabels` empty takes `logger.DefaultLokiStreamLabels`, which is
`component`, the [named logger](#named-loggers). A list replaces the default,
so name `component` again to keep it. An entry cannot override a non-blank
`app`, `role`, `env`, `host` or `level`. A name must be a valid Loki label -
letters, digits and `_`, not starting with a digit - and the sink does not
check it, so an attribute inside a group (`outer.inner`) cannot be promoted.

### Structured metadata

It needs Loki 3.x with a TSDB v13 schema. Set `StructuredMetadata` to a
pointer to `false` for an older server; the same fields are still in the line.
Nil means on. A metadata value is cut at 8 KiB and a promoted label value at
1 KiB.

### Batches and size guards

| field | default | effect |
| --- | --- | --- |
| `BatchSize` | 500 | push after this many records |
| `MaxBatchBytes` | 1 MiB | push before a record would take the batch over this many bytes of lines and metadata, before compression |
| `MaxLineBytes` | 256 KiB | truncate a longer line |
| `FlushInterval` | 5s | push a partial batch anyway |
| `Timeout` | 10s | HTTP request timeout |

A truncated line is still valid JSON and carries `"truncated":true`. The
smallest attributes are kept first; long strings are cut and end in
`...[truncated]`, and a list or object that does not fit is dropped.
`MaxLineBytes` is at least 256 and never more than `MaxBatchBytes`.

Bodies are gzipped unless `DisableGzip` is set. `Close` pushes what is left.
A failed push is dropped, not retried, for the same reason as Elasticsearch's,
and the handler does not report it: check that logs arrive after changing the
URL or the credentials.

## Named loggers

A logger's name is its `component` attribute.
`logger.Named` sets it, and a name under a name is joined to it with a dot, so
a line says which part of the service wrote it:

```go
crawler := logger.Named(log, "crawler")
noaa := logger.Named(crawler, "noaa")

noaa.Info("fetched", "feed", "noaa_nwps_gauges")
// [...] INF fetched feed=noaa_nwps_gauges component=crawler.noaa
```

The line carries the full name once, not every level of it.
`With("component", ...)` still sets a name too, but replaces rather than
joins: `logger.Named(log, "crawler").With("component", "grpc")` is `grpc`.
A `component` on the record itself wins over both.

The name is what `ComponentLevels` matches (the `CustomLevel` setting in
`logging`).
A name with no entry falls back to its parent's, so one entry covers a subtree:
with `crawler=warn,crawler.grpc=debug`, `crawler.noaa` is held to warn and
`crawler.grpc` logs at debug.

In Elasticsearch the name is indexed by default, as `log.logger`, so
`log.logger : crawler.*` in Kibana finds everything the crawler's named loggers
wrote.

Name a logger before `WithGroup`: inside a group, `component` names something
else, so `Named` there is an ordinary attribute of the group.
The same holds on a logger whose handler is not a `logger.Handler`, such as
`logtest`'s, where `Named` cannot see the parent's name to join to.

## Context-aware fields

Attach fields to a `context.Context` once and they appear on every log call that uses that context — useful for per-request trace IDs.

### WithContext

Accepts `slog.Attr` values explicitly:

```go
ctx := logger.WithContext(context.Background(),
    slog.String("trace_id", "abc-123"),
    slog.String("user_id", "u-456"),
)

slog.InfoContext(ctx, "payment processed", "amount", 99.99)
// → INF payment processed trace_id=abc-123 user_id=u-456 amount=99.99
```

### AppendContext

A convenience wrapper that accepts alternating key-value pairs (the same style as `slog.Info`):

```go
ctx = logger.AppendContext(ctx, "trace_id", "abc-123", "user_id", "u-456")

// slog.Attr values are also accepted inline:
ctx = logger.AppendContext(ctx, "trace_id", "abc-123", slog.Int("attempt", 3))
```

Both functions accumulate — calling either multiple times appends to the existing set rather than replacing it:

```go
ctx = logger.AppendContext(ctx, "trace_id", traceID)
ctx = logger.AppendContext(ctx, "user_id", userID)
// both fields appear on every subsequent log call using ctx
```

## Critical logs with stack trace

`LevelCritical` sits one step above `Error`. `Critical` and `CriticalContext` capture a full stack trace at the call site and attach it as the `stacktrace` attribute before the record is queued.

```go
logger.Critical(slog.Default(), "database connection lost", "host", "postgres:5432")
// Console output:
// [2026-05-08 12:00:00.000] CRT database connection lost host=postgres:5432
//   stack:
//     main.connectDB
//     	/app/db.go:87
//     main.main
//     	/app/main.go:34

// With a child logger and context:
ctx := context.Background()
dbLog := slog.Default().With("component", "database")
logger.CriticalContext(ctx, dbLog, "connection lost")
```

The `stacktrace` field is forwarded to the file sink and Graylog as a regular attribute. In Graylog, `LevelCritical` maps to syslog severity **2** (critical), which triggers alert streams if configured.

`logger.LevelCritical` is a regular `slog.Level` constant, so it works with the standard slog API too:

```go
slog.Log(ctx, logger.LevelCritical, "manual critical", "key", "val")
slog.Default().Enabled(ctx, logger.LevelCritical)
```

For attaching a stack trace to any other log level, use `logger.Stack()`:

```go
slog.Error("unexpected nil", "callstack", logger.Stack(), "component", "router")
```

## Errors

Log an error as it is.
The handler writes its message, never the `%+v` form that glues a
[zeebo/errs](https://github.com/zeebo/errs) stack onto it, and JSON and every
sink get it as a string rather than `{}`:

```go
slog.Error("chore pass failed; retrying next interval", "err", err)
```

```
[2026-09-14 11:04:40.603] ERR chore pass failed; retrying next interval chore=user:delete-expired-refresh-tokens err=user: ERROR: relation "refresh_tokens" does not exist (SQLSTATE 42P01)
```

The error's own stack is not logged.
The one stack a record carries is the call stack of the log statement.

### The call stack of the log statement

`callstack` says how the goroutine **reached** the log statement.
Set `StacktraceLevel` and every record at or above it carries one, the way
zap's `AddStacktrace` does:

```go
logger.Config{StacktraceLevel: slog.LevelError}
```

```
log:
  level: error
  stacktrace-level: error   # blank disables it, which is the default
```

```
[2026-09-22 11:40:02.118] ERR could not fetch the file src=app/handler.go:88 err=depin: download: not_found
  callstack:
    vms-v2/internal/api.(*Handler).GetMedia:88
    vms-v2/internal/api.(*Handler).route:41
    vms-v2/internal/server.(*Server).ServeHTTP:120
```

- JSON, the file sink and Graylog get `callstack` as one `function:line` per
  line.
  Elasticsearch files it under `log.origin.stack_trace`, beside the
  `log.origin.file.name` from `AddSource`.
- The frames are trimmed.
  The host and owner are dropped from each import path
  (`10.0.0.50/tuan.quang.tran/vms-v2/...` becomes `vms-v2/...`), and the
  runtime, errgroup and lifecycle frames that start every goroutine are left
  out.
- A record that already carries a `callstack` keeps it, so
  [`Critical`](#critical) - which captures at the call site - wins over the
  automatic capture, and `logger.Stack()` lets you attach one by hand at any
  level.
- The capture is a `runtime.Callers` walk per qualifying record, on the
  caller's goroutine.
  A threshold below `warn` on a busy service is worth measuring first.
  It is off unless configured.

### In a handler built on slog.TextHandler

`slog.TextHandler` prints an error with `%+v`, and a zeebo/errs error then
appends its whole stack, which the handler quotes onto the same line with every
newline escaped:

```
err="user: ERROR: relation \"refresh_tokens\" ...\n\tvms-v2/internal/app/user...:254\n\t..."
```

A handler that wraps one, such as a service's own colorizing handler, can log
the message alone with `ErrorAttr`:

```go
inner := slog.NewTextHandler(buf, &slog.HandlerOptions{
    // After any other ReplaceAttr, such as logging.RedactAttr().
    ReplaceAttr: logger.ErrorAttr,
})
```

| Function | Description |
|----------|-------------|
| `ErrorAttr` | A `ReplaceAttr` that logs an error value as its message |

## Dynamic log level

Pass a `*slog.LevelVar` to change the minimum level at runtime without restarting:

```go
level := new(slog.LevelVar) // starts at Info
level.Set(slog.LevelDebug)

h, _ := logger.New(logger.Config{Level: level})
slog.SetDefault(slog.New(h))

// Later, in an admin endpoint:
level.Set(slog.LevelWarn)
```

## Output formats

| Format | Console | File |
|--------|---------|------|
| `FormatText` | Colorized `[timestamp] LEVEL msg key=value …` | Same, no ANSI codes |
| `FormatJSON` | `{"time":"…","level":"…","msg":"…","key":"value"}` | Same |

Timestamps are UTC in every format, whatever the host's `TZ`.

| | `FormatText` | `FormatJSON` |
|--|--------------|--------------|
| time | `[2006-01-02 15:04:05.000]` | RFC 3339 with nanoseconds, ending in `Z` |
| level | `DBG` `INF` `WRN` `ERR` `CRT` | `DEBUG` `INFO` `WARN` `ERROR` `CRITICAL` |
| `Config.Service`, `Role`, `Env` | not written | `service`, `role`, `env` when set; an attribute of the same name wins |

Attributes use the same key names in both formats.

## Integrations

### GORM

Implement GORM's `logger.Interface` backed by a `*slog.Logger`:

```go
import (
    "context"
    "errors"
    "fmt"
    "log/slog"
    "time"

    "gorm.io/gorm"
    gormlogger "gorm.io/gorm/logger"
)

type GormLogger struct {
    log   *slog.Logger
    level gormlogger.LogLevel
}

func NewGormLogger(log *slog.Logger) *GormLogger {
    return &GormLogger{log: log, level: gormlogger.Warn}
}

func (l *GormLogger) LogMode(level gormlogger.LogLevel) gormlogger.Interface {
    return &GormLogger{log: l.log, level: level}
}

func (l *GormLogger) Info(ctx context.Context, msg string, args ...any) {
    l.log.InfoContext(ctx, fmt.Sprintf(msg, args...))
}

func (l *GormLogger) Warn(ctx context.Context, msg string, args ...any) {
    l.log.WarnContext(ctx, fmt.Sprintf(msg, args...))
}

func (l *GormLogger) Error(ctx context.Context, msg string, args ...any) {
    l.log.ErrorContext(ctx, fmt.Sprintf(msg, args...))
}

func (l *GormLogger) Trace(ctx context.Context, begin time.Time, fc func() (string, int64), err error) {
    elapsed := time.Since(begin)
    sql, rows := fc()
    attrs := []slog.Attr{
        slog.String("sql", sql),
        slog.Int64("rows", rows),
        slog.Duration("elapsed", elapsed),
    }
    if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
        attrs = append(attrs, slog.Any("error", err))
        l.log.LogAttrs(ctx, slog.LevelError, "query", attrs...)
        return
    }
    l.log.LogAttrs(ctx, slog.LevelDebug, "query", attrs...)
}
```

Usage:

```go
h, _ := logger.New(logger.Config{...})
slog.SetDefault(slog.New(h))

db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{
    Logger: NewGormLogger(slog.Default()),
})
```

## Full example

```go
package main

import (
    "context"
    "fmt"
    "log/slog"
    "os"
    "os/signal"
    "syscall"
    "time"

    logger "gitlab.internal/tuan.quang.tran/aioz-common/logger"
)

func main() {
    h, err := logger.New(logger.Config{
        Level:           slog.LevelDebug,
        Format:          logger.FormatText,
        AsyncBufferSize: 8192,

        Sampling: &logger.SamplingConfig{
            Tick:       time.Second,
            Initial:    200,
            Thereafter: 20,
        },

        File: &logger.FileConfig{
            Path:          "app.log",
            Format:        logger.FormatJSON,
            BufferSize:    128 * 1024,
            FlushInterval: 3 * time.Second,
            MaxSize:       50 * 1024 * 1024,
            MaxBackups:    5,
        },

        Graylog: &logger.GraylogConfig{
            URL:      "http://graylog.internal:12201/gelf",
            Facility: "myapp",
            Service:  "api-server",
            Timeout:  3 * time.Second,
        },
    })
    if err != nil {
        panic(err)
    }
    slog.SetDefault(slog.New(h))

    // Attach request-scoped fields via context.
    ctx := logger.WithContext(context.Background(),
        slog.String("trace_id", "req-001"),
    )

    slog.InfoContext(ctx, "server started", "port", 8080)
    slog.DebugContext(ctx, "config loaded", "env", "production")

    // Child logger with permanent fields — standard slog pattern.
    dbLog := slog.Default().With("component", "database")
    dbLog.InfoContext(ctx, "connected", "host", "postgres:5432")
    logger.CriticalContext(ctx, dbLog, "connection lost")

    // Wait for signal then shut down cleanly.
    quit := make(chan os.Signal, 1)
    signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
    <-quit

    fmt.Println("dropped records:", h.Dropped())

    shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
    defer cancel()
    if err := h.Shutdown(shutCtx); err != nil {
        os.Exit(1)
    }
}
```
