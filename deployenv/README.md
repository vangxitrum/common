# deployenv

The deployment label a process runs under, `staging` or `production`, read from `DEPLOY_ENV`.

`logging` stamps it on every Elasticsearch document as `service.environment`, and `stats/telemetry` attaches it to every pushed series as `env`.
Both take it from here, so the logs and the metrics of one deployment cannot be labelled differently.

## Rules

- `DEPLOY_ENV`, when set, wins over the config file's `log.elasticsearch.env` and `metrics.env`.
- Blank or unset leaves the file's values.
- `DEPLOY_ENV` and each file key accept only blank, `staging` or `production`.
  Anything else fails `logging.Config.Validate`, `logging.New` and `telemetry.NewClient`, so a typo stops startup instead of shipping records no dashboard selects.
- The host monitoring agent's `AIOZ_ENV` is never read.
  It belongs to the agent and is outside the service's control.
  The deploy sets `DEPLOY_ENV` to the same value, so app series and node_exporter series for one deployment still select together.

## Compose

The telemetry block of a service is exactly:

```yaml
environment:
  DEPLOY_ENV: ${DEPLOY_ENV:-}
```

## Use

Services that build their logger with `logging.New` and their push client with `telemetry.NewClient` need no code: the label is applied there.
A service that needs the value itself calls `deployenv.Lookup` or `deployenv.Resolve`:

```go
env, err := deployenv.Resolve("metrics.env", cfg.Metrics.Env)
if err != nil {
	return err
}
```
