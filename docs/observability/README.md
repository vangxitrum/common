# 1-VPS Observability Stack (Grafana + Loki + Prometheus + Caddy)

Hardened Docker Compose stack for a single VPS (< 10 GB/day) collecting `aioz-common` logs (Loki 3.x push sink) and `monkit` metrics (`stats/debug` `GET /metrics` scraped by Prometheus) into Grafana.

## Architecture

- **Prometheus** (`prom/prometheus:v3.16.0`, pinned by digest) scrapes `aioz-common` `GET /metrics` with `honor_labels: true` so `app`, `env`, `role`, and `instance` labels from `deployenv.Info` are preserved. Add per-service scrape files under `prometheus/scrape.d/*.yml`.
- **Loki 3.x** (`grafana/loki:3.7.11`, single-binary `-target=all`, TSDB v13, `allow_structured_metadata: true`, 14-day retention compactor) stores structured logs on local filesystem storage.
- **Caddy** (`caddy:2.11.9`, pinned by digest) enforces `Authorization: Bearer` on `POST /loki/api/v1/push` using `/run/secrets/loki_ingest_token` and rejects all other routes (`401`/`404`).
- **Grafana** (`grafana/grafana:12.4.15`, pinned by digest) ships with provisioned `prometheus` (`uid: prometheus`, default) and `loki` (`uid: loki`) datasources. No Grafana agent key or service-account token is provisioned.
- **Optional charts renderer:** start with `--profile charts` and set `GF_RENDERING_SERVER_URL=http://grafana-image-renderer:8081/render` and `GF_RENDERING_CALLBACK_URL=http://grafana:3000/` if server-side panel image rendering is needed.

## Files Needed on the VPS

Only these 5 files are copied to the VPS (no git clone, no `README.md`, no `secrets/`, no `data/`):

| Local path (under `docs/observability/`) | Remote path (under `$REMOTE_DIR`) |
| --- | --- |
| `docker-compose.yml` | `docker-compose.yml` |
| `loki/loki-config.yml` | `loki/loki-config.yml` |
| `prometheus/prometheus.yml` | `prometheus/prometheus.yml` |
| `caddy/Caddyfile` | `caddy/Caddyfile` |
| `grafana/provisioning/datasources/datasources.yml` | `grafana/provisioning/datasources/datasources.yml` |

Every config mount in `docker-compose.yml` is a read-only directory mount, so re-uploading a file with `scp` never leaves a stale single-file inode behind.

## Deploy to a VPS (`scp` Only)

### 1. VPS prerequisites (one-time)

On the VPS, verify Docker Engine + Compose v2 are installed and the host clock is UTC with NTP enabled:

```bash
docker compose version
timedatectl status
```

If the host timezone is not `Etc/UTC`, convert it and update any host crontabs/timers at the same time (`sudo timedatectl set-timezone Etc/UTC`).

### 2. Create the directory layout on the VPS (from your workstation)

Set your SSH target and deploy path once, then create the config, data, and secrets directories:

```bash
VPS_HOST="deploy@your-vps"
REMOTE_DIR="/opt/observability"

ssh "$VPS_HOST" "mkdir -p $REMOTE_DIR/loki $REMOTE_DIR/prometheus/scrape.d $REMOTE_DIR/caddy $REMOTE_DIR/grafana/provisioning/datasources $REMOTE_DIR/data/loki $REMOTE_DIR/data/prometheus $REMOTE_DIR/data/grafana $REMOTE_DIR/secrets && chmod 700 $REMOTE_DIR/secrets"
```

### 3. Copy only the 5 required files with `scp` (from your workstation)

Run from the repository root:

```bash
cd docs/observability
scp docker-compose.yml "$VPS_HOST:$REMOTE_DIR/docker-compose.yml"
scp loki/loki-config.yml "$VPS_HOST:$REMOTE_DIR/loki/loki-config.yml"
scp prometheus/prometheus.yml "$VPS_HOST:$REMOTE_DIR/prometheus/prometheus.yml"
scp caddy/Caddyfile "$VPS_HOST:$REMOTE_DIR/caddy/Caddyfile"
scp grafana/provisioning/datasources/datasources.yml "$VPS_HOST:$REMOTE_DIR/grafana/provisioning/datasources/datasources.yml"
```

### 4. Generate secrets once on the VPS

Run on the VPS with `umask 077` so secret files are never world-readable. Existing non-empty secret files are left untouched:

```bash
cd /opt/observability
umask 077
[ -s secrets/loki_ingest_token ] || aiozpass | tr -d '\n' > secrets/loki_ingest_token
[ -s secrets/grafana_admin_password ] || aiozpass | tr -d '\n' > secrets/grafana_admin_password
chmod 600 secrets/loki_ingest_token secrets/grafana_admin_password
```

If `aiozpass` (`tools/aiozpass`) is installed on your workstation instead of the VPS, generate both secrets locally into `0600` files, `scp` them once to `$VPS_HOST:$REMOTE_DIR/secrets/`, verify `chmod 600` on the VPS, and remove the temporary local copies.

### 5. Start and verify on the VPS

Start with your VPS deploy user's UID/GID so containers own `data/` and can read `0600` secret files (or `sudo chown -R 65532:65532 data secrets` to run with the default `65532:65532` user):

```bash
cd /opt/observability
PUID="$(id -u)" PGID="$(id -g)" docker compose up -d
docker compose ps
```

Verify health endpoints on loopback and confirm Caddy rejects unauthenticated Loki pushes (`401`):

```bash
curl -fsS http://127.0.0.1:8080/healthz
curl -fsS http://127.0.0.1:9090/-/healthy
curl -fsS http://127.0.0.1:3100/ready
curl -fsS http://127.0.0.1:3000/api/health
curl -sS -o /dev/null -w '%{http_code}\n' -X POST http://127.0.0.1:8080/loki/api/v1/push
```

All ports bind to `127.0.0.1` only:
- Grafana: `http://127.0.0.1:3000`
- Prometheus: `http://127.0.0.1:9090`
- Caddy Loki ingest proxy: `http://127.0.0.1:8080/loki/api/v1/push`
- Loki (loopback diagnostics): `http://127.0.0.1:3100`

### 6. Open Grafana from your workstation

Because Grafana is bound to `127.0.0.1:3000` on the VPS, forward it over SSH (or place Cloudflare Tunnel + Access / Tailscale in front):

```bash
ssh -N -L 3000:127.0.0.1:3000 "$VPS_HOST"
```

Then open `http://127.0.0.1:3000` in your browser.

### 7. Updating config or scrape targets later

Re-upload only the file you changed, then recreate or restart the affected service without touching `data/` or `secrets/`:

```bash
scp prometheus/prometheus.yml "$VPS_HOST:$REMOTE_DIR/prometheus/prometheus.yml"
ssh "$VPS_HOST" "cd $REMOTE_DIR && PUID=\$(id -u) PGID=\$(id -g) docker compose up -d --force-recreate prometheus"
```

To add a new service scrape file without editing `prometheus.yml`, `scp` it into `$REMOTE_DIR/prometheus/scrape.d/` and restart Prometheus:

```bash
scp my-service.yml "$VPS_HOST:$REMOTE_DIR/prometheus/scrape.d/my-service.yml"
ssh "$VPS_HOST" "cd $REMOTE_DIR && docker compose restart prometheus"
```

## Service Configuration (`aioz-common`)

Put log and debug settings in the service's `0600` config file (never in compose `environment:` or `.env`). Pass only `DEPLOY_ENV` in the service's compose file (`DEPLOY_ENV: ${DEPLOY_ENV:-}`).

```yaml
debug:
  addr: 127.0.0.1:10000
  info:
    service: my-service
    role: api

log:
  level: info
  format: json
  loki:
    enabled: true
    url: http://127.0.0.1:8080
    bearer-token: "REPLACE_WITH_LOKI_INGEST_TOKEN"
    batch-size: 500
    max-batch-bytes: 1048576
    max-line-bytes: 262144
    flush-interval: 5s
    structured-metadata: true
```

Example drop-in file for `prometheus/scrape.d/my-service.yml` (always keep `honor_labels: true`):

```yaml
scrape_configs:
  - job_name: my-service
    honor_labels: true
    metrics_path: /metrics
    static_configs:
      - targets: ["host.docker.internal:10000"]
```

## Verification Queries

Sample **LogQL** queries in Grafana Explore (`loki`):

```logql
{app="my-service", env="production", level="error"}
{app="my-service"} | trace_id="abc123"
sum by (app, level) (rate({env="production"}[5m]))
```

Sample **PromQL** queries in Grafana Explore (`prometheus`):

```promql
up{job="aioz-common-services"}
rate(process_cpu_seconds_total{app="my-service"}[5m])
go_goroutines{app="my-service", role="api"}
```

## Production Checklist (`team-playbook`)

Before deploying to production:

- [ ] **Image exceptions & digest pins (`playbook-container-images`):** `prom/prometheus:v3.16.0`, `grafana/grafana:12.4.15`, and `caddy:2.11.9` are already approved and digest-pinned in `docker-compose.yml`. Add approved exception rows with Trivy scan results and pinned `@sha256:...` digests for `grafana/loki:3.7.11` (and `grafana/grafana-image-renderer:v5.9.0` if using `--profile charts`) in `team-playbook/conventional/container-images.md`, then pin those digests in `docker-compose.yml`.
- [ ] **Host clock (`playbook-time`):** Confirm VPS timezone is `Etc/UTC` with NTP enabled. No `TZ` env var or `/etc/localtime` mount is set in compose.
- [ ] **Remote access & TLS (`playbook-security-review`):** Keep service ports bound to `127.0.0.1` and place TLS + access control (Cloudflare Tunnel + Access or Tailscale/WireGuard) in front of Grafana and any remote Loki ingest.
- [ ] **Human Checkpoint 2:** Review ingest token auth, file permissions (`0600`), and container hardening against `playbook-security-review` before production rollout.
