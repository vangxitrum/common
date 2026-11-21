# telemetry

Exports this process's metrics to Prometheus: pushed to a remote_write
receiver (`metrics.url`), served on `GET /metrics` for a scrape
(`metrics.listen`), or both. The series are the same either way, so a service
can move from push to pull without changing a dashboard.

This is not [`stats/debug`](../debug)'s `/metrics`. That one hands out
since-last-scrape deltas and has no `app`/`env`/`instance`/`role` labels; this
package always reports raw cumulative values with them.

```go
client, err := telemetry.NewClient(log, cfg.Metrics, monkit.Default)
if err != nil {
    return err
}
services.Add(lifecycle.Item{Name: "metrics", Run: client.Run, Close: client.Close})
```

With both `metrics.url` and `metrics.listen` empty, `Run` returns at once, so a
service that has not been onboarded runs unchanged.

## Configuration

| key | default | what |
| --- | --- | --- |
| `metrics.url` | `""` | remote_write endpoint; empty disables pushing |
| `metrics.listen` | `""` | address to serve `GET /metrics` on, e.g. `:9464`; empty disables it |
| `metrics.app` | `""` | the `app` label |
| `metrics.instance` | hostname | the `instance` label |
| `metrics.role` | `""` | the `role` label |
| `metrics.env` | `""` | the `env` label: `staging`, `production` or blank; `DEPLOY_ENV`, when set, wins (see [`deployenv`](../../deployenv/README.md)); anything else fails `NewClient` |
| `metrics.interval` | `15s` | how often the registry is walked |
| `metrics.bearer-token` | `""` | `Authorization: Bearer`, wins over basic auth |
| `metrics.username` / `.password` | `""` | HTTP basic auth |
| `metrics.include-prefixes` | `""` | only push measurements with these prefixes |
| `metrics.exclude-prefixes` | `""` | drop these, applied after the include list |
| `metrics.drop-quantiles` | `true` | drop monkit's r10/r50/r90/r99/rmin/rmax fields |
| `metrics.include-default-gatherer` | `false` | also push `prometheus/client_golang`'s default registry |

A label with an empty value is not sent: Prometheus treats it as absent anyway.

## What gets pushed

Everything in the monkit registry, plus the process and runtime stats that
`NewClient` attaches through [`stats/monitor`](../monitor) - goroutines, memory,
GC, rusage, fds and uptime - so a freshly started service reports something
before it has counted anything of its own.

A monkit sample becomes one series per `(measurement, field, tags)`, with
`field` as a label, matching how `stats/debug` renders the same registry.

`drop-quantiles` is on by default because the reservoir fields are tagged per
call site and are by far the largest source of cardinality in a registry full
of `mon.Task` calls. The exact aggregates (`count`, `sum`, `min`, `max`,
`recent`) survive.

## client_golang alongside monkit

Set `metrics.include-default-gatherer`, or pass `WithGatherer` for a registry
of your own, and the client also pushes what `prometheus/client_golang` has
collected - which is how a service with gin HTTP middleware gets
`http_requests_total` into the same place as its monkit series. Histograms and
summaries are flattened exactly as their text exposition would be, `+Inf`
bucket included.

## Being scraped

Set `metrics.listen` (`AIOZ_METRICS_LISTEN=:9464`). In a container, listen on
all interfaces inside it and publish the port on the host's loopback only, so
the host's metrics gateway can reach it and nothing else can:

```yaml
services:
  api:
    environment:
      AIOZ_METRICS_LISTEN: ":9464"
      AIOZ_METRICS_URL: ""          # stop pushing once scraped
    ports: ["127.0.0.1:19501:9464"] # unique per host; see aioz-monitor
```

The scrape job needs `honor_labels: true`. Without it Prometheus replaces this
process's `instance` with the target address and renames the original to
`exported_instance`, and the series no longer match what was pushed.

The endpoint writes no `# TYPE` lines (everything is untyped) and no
timestamps. A monkit tag or client_golang label named like a label the client
sets itself (`app`, `env`, `instance`, `role`, `field`) is dropped, since a
duplicate label name fails the whole scrape.

## Notes

- **No deltas.** Unlike `stats/debug`'s endpoint, which hands out
  since-last-scrape deltas, this reads raw cumulative values: remote_write
  receivers expect monotonic counters and compute `rate()` themselves.
- **No retries.** A failed push is dropped rather than buffered. The next
  interval sends the current cumulative value anyway, so the only thing lost is
  resolution, and an unbounded buffer for a receiver that is down would be a
  far worse failure.
- **One log line per outage.** The first failed push is a warning with the
  error, the ones after it only count in `push_failures`, and the first success
  after them logs `telemetry push recovered` with the count. A receiver that
  stays unreachable no longer writes a warning every interval.
- **No generated protobuf.** The four remote_write messages are written to the
  wire by hand in `remotewrite.go`, so importing this package does not drag in
  protoc or the gogo/protobuf fork. `remotewrite_test.go` checks the encoding
  against an independent decoder.
