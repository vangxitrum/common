# stats

The debug and observability packages of `aioz-common`. They bundle a single HTTP debug server that exposes:

- **Monkit metrics** (p50 / p95 / p99 latencies, call counts, error rates) at `/metrics` in Prometheus format, cumulative and labelled with what the process is (`debug.info`): this is what the monitor scrapes
- **Process identity** (service, env, role, instance) as JSON at `/info`, the same record `logging.WithInfo` stamps on every log document
- **pprof** CPU, heap, goroutine, and trace profiles at `/debug/pprof/`
- **Request frequency** ranked by URI at `/top`
- **Build version** JSON at `/version/`
- **Health check** at `/health`
- **Dynamic log level** at `/logging` (optional)
- **Interactive monkit viewer** at `/mon/`

---

## Installation

```bash
go get gitlab.internal/tuan.quang.tran/aioz-common
```

---

## Instrumenting your code

Use [monkit](https://github.com/spacemonkeygo/monkit) to annotate functions. One line per function is enough — monkit automatically tracks call count, error count, and latency percentiles.

```go
import "github.com/spacemonkeygo/monkit/v3"

var mon = monkit.Package() // one per package, named after the calling package

func FetchUser(ctx context.Context, id string) (_ *User, err error) {
    defer mon.Task()(&ctx)(&err) // instruments this function
    // ... your logic ...
}
```

`mon.Task()` records for every call:

| Metric field                    | Meaning                                       |
| ------------------------------- | --------------------------------------------- |
| `success_count`                 | number of error-free calls                    |
| `error_count`                   | number of calls that returned a non-nil error |
| `panics`                        | number of panics recovered                    |
| `success_times` p50/p95/p99/max | latency distribution for successful calls     |
| `failure_times` p50/p95/p99/max | latency distribution for failed calls         |

---

## Starting the debug server

```go
package main

import (
    "context"
    "log/slog"
    "net"
    "os"

    "github.com/spacemonkeygo/monkit/v3"

    "gitlab.internal/tuan.quang.tran/aioz-common/deployenv"
    "gitlab.internal/tuan.quang.tran/aioz-common/stats/debug"
)

func main() {
    ctx := context.Background()
    log := slog.New(slog.NewJSONHandler(os.Stdout, nil))

    ln, err := net.Listen("tcp", "0.0.0.0:6060")
    if err != nil {
        log.Error("listen failed", "err", err)
        os.Exit(1)
    }

    srv := debug.NewServer(log, ln, monkit.Default, debug.Config{
        Addr: "0.0.0.0:6060",
        Info: deployenv.Info{Service: "my-service", Role: "api"},
    })

    // Run alongside your main server
    go func() {
        if err := srv.Run(ctx); err != nil {
            log.Error("debug server", "err", err)
        }
    }()

    // ... start your main service ...
}
```

### With dynamic log level

Use `NewServerWithLevel` and pass a `*slog.LevelVar` that controls your handler's level.
The `/logging` endpoint then lets you change it at runtime without restarting.

```go
logLevel := &slog.LevelVar{} // defaults to INFO
log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: logLevel}))

srv := debug.NewServerWithLevel(log, ln, monkit.Default, cfg, logLevel)
```

Change the level at runtime:

```bash
# Read current level
curl http://localhost:6060/logging

# Switch to DEBUG
curl -X PUT http://localhost:6060/logging -d "DEBUG"

# Switch back to INFO
curl -X PUT http://localhost:6060/logging -d "INFO"
```

### With custom extensions

```go
type myExt struct{}

func (myExt) Description() string                          { return "My custom endpoint" }
func (myExt) Path() string                                 { return "/custom" }
func (myExt) Handler(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "hello") }

srv := debug.NewServer(log, ln, monkit.Default, cfg, myExt{})
```

### Embedding a Control Panel button

Use `debug.Cycle` to add pause/trigger/resume buttons for any background worker that implements `CycleController`:

```go
srv.Panel.Add(debug.Cycle("GC Worker", gcWorker))
```

`CycleController` requires `TriggerWait()`, `Pause()` and `Restart()`. [`aioz-common/cycle`](../cycle/README.md) satisfies this interface, as does depin's `sync2.Cycle`.

### Setting build version info

**Usually nothing.** Since Go 1.18 the toolchain embeds the commit, the commit
timestamp and whether the tree was dirty into every binary, and
[`version`](../version/README.md) reads them back, so `/version/` and
`version_info` are populated with no build wiring at all.

The one thing `go build` does not supply is the tag, because `bi.Main.Version`
is set only by `go install module@version`. That needs a single link-time flag:

```makefile
VERSION_PKG := gitlab.internal/tuan.quang.tran/aioz-common/version
LDFLAGS := -X $(VERSION_PKG).buildVersion=$(shell git describe --tags --abbrev=0) \
           -X $(VERSION_PKG).channel=release

build:
	go build -ldflags "$(LDFLAGS)" ./cmd/...
```

Two traps, both of which earlier versions of this document walked into:

- **`-X` only patches a plain `string` variable.** Aimed at a struct field such
  as `Build.Version` it names a symbol that does not exist, and the linker
  **silently drops it** - no error, no value. The targets above are package
  level variables for exactly this reason.
- **Use `--abbrev=0`.** Bare `git describe` yields `v2.4.1-3-gabc1234`, which
  semver reads as a _prerelease of_ v2.4.1, so a build three commits past the
  tag sorts below it. See [`version`](../version/README.md).

To surface the build stamp in `/metrics` as well as on `/version/`:

```go
version.Register(nil)   // nil means monkit.Default
```

---

## Endpoints reference

| Endpoint                              | Description                                              |
| ------------------------------------- | -------------------------------------------------------- |
| `GET /`                               | HTML index of all endpoints                              |
| `GET /health`                         | Returns `OK` — use as liveness probe                     |
| `GET /version/`                       | Build stamp JSON, from [`version`](../version/README.md) |
| `GET /metrics`                        | Cumulative monkit stats, labelled with `/info`, in Prometheus text format |
| `GET /info`                           | JSON `{service, env, role, instance}` as resolved at startup |
| `GET /mon/`                           | Interactive monkit stats browser                         |
| `GET /top`                            | HTTP request counts per path, ranked by frequency        |
| `GET /debug/pprof/`                   | pprof index                                              |
| `GET /debug/pprof/profile?seconds=30` | CPU profile                                              |
| `GET /debug/pprof/heap`               | Heap snapshot                                            |
| `GET /debug/pprof/goroutine`          | Goroutine dump                                           |
| `GET /debug/pprof/trace?seconds=5`    | Execution trace                                          |
| `GET /logging`                        | Read current log level                                   |
| `PUT /logging`                        | Change log level at runtime                              |

---

## Container health check

A distroless image has no shell and no `curl`, so a Docker `HEALTHCHECK` has
nothing to run unless the service can check itself. `debug.HealthCommand` is a
`healthcheck` subcommand that GETs `/health` and exits 1 unless it answers 200:

```go
root.AddCommand(debug.HealthCommand("http://127.0.0.1:9002/health"))
```

```dockerfile
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD ["/usr/local/bin/service", "healthcheck"]
```

- **Pin the debug address.** `debug.addr` defaults to `127.0.0.1:0`, a random
  port no health check can find; set it (`127.0.0.1:9002`) and pass the same
  URL here. Loopback is enough: the check runs inside the container.
- `--url` and `--timeout` (default 3s) override the defaults at the call site.
- The check ignores `HTTP_PROXY` and does not follow redirects.
- `debug.CheckHealth(ctx, url, timeout)` is the same check as a function.

The [team-playbook Docker template](https://gitlab.internal/tuan.quang.tran/team-playbook/-/tree/main/templates/docker)
runs it.

---

## Configuration

The `debug` prefix is the name the embedding struct gives the field.

| key | default | meaning |
| --- | --- | --- |
| `debug.addr` | `127.0.0.1:0` | listen address; pin it for health checks and scrapes |
| `debug.info.service` | (none) | the `app` label on every series and `service.name` on every log document |
| `debug.info.env` | (none) | `staging`, `production` or blank; `DEPLOY_ENV`, when set, wins ([`deployenv`](../deployenv/README.md)); anything else fails `Run` |
| `debug.info.role` | (none) | what this process does (`api`, `core`, `worker`): the `role` label and `service.role` |
| `debug.info.instance` | hostname | the `instance` label; in a container the hostname is its short id |
| `debug.metrics.drop-quantiles` | `true` | drop monkit's reservoir fields `r10`..`r99`, `rmin`, `rmax`; keeps count/sum/min/max |
| `debug.metrics.include-prefixes` | (all) | serve only measurements starting with one of these |
| `debug.metrics.exclude-prefixes` | (none) | drop measurements starting with one of these |
| `debug.metrics.include-default-gatherer` | `false` | also serve prometheus/client_golang's default registry |

One record labels both signals, so a process cannot be one thing in Kibana and
another in Grafana. Resolve it once and hand it to the logger too:

```go
info, err := cfg.Debug.Info.Resolve()
if err != nil {
    return err
}
handler, level, err := logging.New(cfg.Log, logging.WithInfo(info))
// ...
srv := debug.NewServerWithLevel(log, ln, monkit.Default, cfg.Debug, level)
```

---

## Prometheus integration

`/metrics` is what the monitor scrapes. A series looks like this:

```
process{field="uptime",app="aioz-map-parser",env="production",instance="b2fc57c82c76",role="api",scope="..."} 5231
```

- **Labels:** `app`, `env`, `instance` and `role` come from `debug.info` and
  are on every line; blank ones are left out. A monkit tag with one of those
  names (or `field`) is dropped, so the info always wins and a scrape never
  sees a duplicate label.
- **Values are cumulative,** read straight from the registry: use `rate()` and
  `increase()`. (`/mon/` still shows the since-last-view deltas.)
- **No `# TYPE` lines and no timestamps:** everything is untyped and stamped at
  scrape time.
- Process and runtime stats (`process`, `goroutines`, `runtime_memstats`, ...)
  are always included: the server registers `stats/monitor`.

**In production** the debug port is published on the host's loopback only,
and the host's metrics gateway (aioz-monitor) forwards the monitor's scrape to
`/metrics` alone, so pprof, `/control` and `/logging` never leave the machine:

```yaml
environment:
  DEBUG_ADDR: 0.0.0.0:6060          # inside the container, so the port mapping reaches it
ports: ["127.0.0.1:19501:6060"]     # never 0.0.0.0: Docker bypasses ufw
```

The scrape job must set `honor_labels: true` so the process's own `instance`
wins over the target address. For a direct scrape:

```yaml
scrape_configs:
  - job_name: my-service
    honor_labels: true
    static_configs:
      - targets: [my-service-host:6060]
```

---

## Grafana integration

### 1. Add Prometheus as a data source

In Grafana → **Connections → Data sources → Add data source → Prometheus**.
Set the URL to your Prometheus server (e.g. `http://prometheus:9090`).

### 2. Useful PromQL queries

**p99 latency for a function (seconds):**

```promql
mypackage_myfunc{field="p99"}
```

**p95 latency across all functions in a package:**

```promql
{scope="mypackage", field="p95"}
```

**Error rate (errors per second):**

```promql
rate(mypackage_myfunc{kind="error_count"}[1m])
```

**Throughput (calls per second):**

```promql
rate(mypackage_myfunc{kind="success_count"}[1m])
```

**Top slowest p99 functions:**

```promql
topk(10, {field="p99"})
```

### 3. Recommended dashboard panels

| Panel type  | Query                                            | Title              |
| ----------- | ------------------------------------------------ | ------------------ |
| Time series | `{scope="mypackage", field="p99"}`               | p99 latency        |
| Time series | `{scope="mypackage", field="p95"}`               | p95 latency        |
| Stat        | `rate(mypackage_myfunc{kind="error_count"}[5m])` | Error rate         |
| Bar gauge   | `topk(10, {field="p99"})`                        | Slowest functions  |
| Time series | `rate({kind="success_count"}[1m])`               | Throughput (req/s) |

### 4. Alerting example

Alert when p99 latency exceeds 500 ms:

```yaml
groups:
  - name: latency
    rules:
      - alert: HighP99Latency
        expr: '{field="p99"} > 0.5'
        for: 2m
        labels:
          severity: warning
        annotations:
          summary: "p99 latency above 500ms for {{ $labels.scope }}"
```

---

## pprof profiling

Capture a 30-second CPU profile directly from a running service:

```bash
go tool pprof http://localhost:6060/debug/pprof/profile?seconds=30
```

Heap snapshot:

```bash
go tool pprof http://localhost:6060/debug/pprof/heap
```

Goroutine dump (useful for detecting leaks):

```bash
curl http://localhost:6060/debug/pprof/goroutine?debug=1
```

View an execution trace in the browser:

```bash
curl -o trace.out "http://localhost:6060/debug/pprof/trace?seconds=5"
go tool trace trace.out
```
