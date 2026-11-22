# deployenv

The deployment label a process runs under, `staging` or `production`, configured as `debug.info.env`.

`logging` stamps it on every Elasticsearch document as `service.environment`, and the debug server (`stats/debug`) puts it on every `/metrics` series as `env`.
Both take it from here, so the logs and the metrics of one deployment cannot be labeled differently.

`Info` is the whole record a process is labeled with - `service`, `env`, `role`, `instance` - configured once as `debug.info.*`.
`Info.Resolve` validates the env and fills a blank instance from the hostname; the debug server and `logging.WithInfo` both use the result.

## Rules

- `debug.info.env` is the only source of the label. No environment variable overrides it.
- Blank writes no label.
- Only blank, `staging` or `production` are accepted.
  Anything else fails `Info.Resolve`, so `logging.New` and the debug server's `Run` fail and a typo stops startup instead of shipping records no dashboard selects.

## Use

Services that build their logger with `logging.New(cfg, logging.WithInfo(info))` and their debug server from `debug.Config` need no code: the label is applied there.
A service that needs the value itself resolves the record once at startup:

```go
info, err := cfg.Debug.Info.Resolve()
if err != nil {
	return err
}
```
