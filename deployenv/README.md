# deployenv

The deployment label a process runs under, `staging` or `production`, read from `DEPLOY_ENV`.

`logging` stamps it on every Elasticsearch document as `service.environment`, and the debug server (`stats/debug`) puts it on every `/metrics` series as `env`.
Both take it from here, so the logs and the metrics of one deployment cannot be labelled differently.

`Info` is the whole record a process is labelled with - `service`, `env`, `role`, `instance` - configured once as `debug.info.*`.
`Info.Resolve` applies `DEPLOY_ENV` and fills a blank instance from the hostname; the debug server and `logging.WithInfo` both use the result.

## Rules

- `DEPLOY_ENV`, when set, wins over the config file's `debug.info.env`.
- Blank or unset leaves the file's values.
- `DEPLOY_ENV` and each file key accept only blank, `staging` or `production`.
  Anything else fails `Info.Resolve`, so `logging.New` and the debug server's `Run` fail and a typo stops startup instead of shipping records no dashboard selects.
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

Services that build their logger with `logging.New(cfg, logging.WithInfo(info))` and their debug server from `debug.Config` need no code: the label is applied there.
A service that needs the value itself calls `deployenv.Lookup` or `deployenv.Resolve`:

```go
env, err := deployenv.Resolve(deployenv.InfoEnvSetting, cfg.Debug.Info.Env)
if err != nil {
	return err
}
```
