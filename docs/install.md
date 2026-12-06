# Installing Ulmetry

A server (dashboard, API, storage) and an agent on each Linux host you monitor. Both are single static binaries.

## Server

### 1. Get a release build

```bash
make release        # on your build machine: dist/ulmetry-<version>-linux-amd64.tar.gz (and arm64)
```

The release server has the agents built in, so it can hand out the agent installer (below). The tarball holds `ulm-server`, `ulm-agent`, the systemd unit and the README.

### 2. Install with systemd

```bash
sudo useradd --system --home /var/lib/ulmetry --shell /usr/sbin/nologin ulmetry
sudo install -m 0755 ulm-server /usr/local/bin/ulm-server
sudo install -d -o ulmetry -g ulmetry -m 0750 /var/lib/ulmetry /var/backups/ulmetry
sudo -u ulmetry /usr/local/bin/ulm-server init -data /var/lib/ulmetry -email you@example.com
```

`init` creates your organisation, your login (the password is printed once, or pass `-password`) and an ingest key. That login is the **super-admin**: it manages the whole server under **Admin**. Then:

```bash
sudo install -d -m 0750 /etc/ulmetry
sudo install -m 0644 ulm-server.service /etc/systemd/system/
sudoedit /etc/ulmetry/server.env     # settings, see below; chmod 600
sudo systemctl daemon-reload
sudo systemctl enable --now ulm-server
```

The unit runs as the `ulmetry` user, may bind ports 80/443 and send pings (capabilities, not root), and can write only `/var/lib/ulmetry` and `/var/backups/ulmetry`.

### 3. HTTPS

**Option A, built in (recommended for a dedicated server).** Point DNS for your names at the server, then in `/etc/ulmetry/server.env`:

```bash
ULM_TLS_DOMAINS=app.example.com,ingest.example.com
ULM_TLS_EMAIL=you@example.com
ULM_PUBLIC_URL=https://app.example.com
```

The server gets Let's Encrypt certificates on first use, renews them, listens on 443 (dashboard, agents, OTLP over gRPC and HTTP) and on 80 (certificate challenges, redirect to HTTPS). Certificates are kept in `<data>/certs`. Your own certificate works too: `ULM_TLS_CERT=/path/fullchain.pem` and `ULM_TLS_KEY=/path/privkey.pem`. Renewed files are picked up without a restart.

**Option B, behind your reverse proxy** (Nginx, Apache, OpenLiteSpeed). Run the server on `127.0.0.1:8080` (`-listen 127.0.0.1:8080` in the unit's `ExecStart`) and proxy to it. The proxy must:

- pass HTTP/2 to the backend for gRPC (or have OTLP clients use HTTP on `/v1/traces`);
- not buffer `/api/v1/logs/tail` (Server-Sent Events);
- set `X-Forwarded-Proto: https`.

Also set `ULM_PUBLIC_URL`, `-secure-cookies` and `ULM_TRUST_PROXY=1` (login rate limits then use the client address from `X-Forwarded-For`).

For Apache (`a2enmod proxy proxy_http headers`), in the HTTPS virtual host:

```apache
RequestHeader set X-Forwarded-Proto "https"
ProxyPreserveHost On
# Live tail: send each event at once.
ProxyPass        /api/v1/logs/tail http://127.0.0.1:8080/api/v1/logs/tail flushpackets=on
ProxyPass        / http://127.0.0.1:8080/
ProxyPassReverse / http://127.0.0.1:8080/
```

OTLP over HTTP (`/v1/traces`, `/v1/logs`) works through this as is. For OTLP over gRPC, also enable `proxy_http2` and pass the gRPC paths with `h2c://127.0.0.1:8080/`, or point gRPC clients at port 4317 directly.

**Option C, as a SaaS** with separate names for the dashboard and for data:

```bash
ULM_SAAS=1
ULM_APP_DOMAIN=app.example.com        # dashboard, sign-up, API
ULM_INGEST_DOMAIN=ingest.example.com  # agents, OpenTelemetry, install.sh
ULM_TLS_EMAIL=you@example.com
```

Both names get certificates automatically (unless `ULM_TLS_DOMAINS` or a certificate file is set), `ULM_PUBLIC_URL` defaults to the app name, and the installer and Setup page use the ingest name. SaaS mode also opens sign-up, refuses uptime checks of private addresses and sets a 30-second minimum check interval (plans can raise it). Set SMTP (below) so new users get confirmation, reset and invitation emails.

### 4. Other settings

| Setting | Flag / env | Default |
|---|---|---|
| Data folder | `-data` / `ULM_DATA` | `./data` (`/var/lib/ulmetry` in the unit) |
| Retention | `-retention`, `-retention-1m`, `-retention-1h`, `-log-retention`, `-trace-retention` | 15 d, 90 d, 1 y, 7 d, 3 d |
| Backups | `-backup-dir` / `ULM_BACKUP_DIR`, `-backup-every`, `-backup-keep` | off, 24 h, 7 |
| Email (alerts, account emails) | `ULM_SMTP_HOST`, `ULM_SMTP_PORT`, `ULM_SMTP_USER`, `ULM_SMTP_PASS`, `ULM_SMTP_FROM` | off |
| Sign-up | `-signup off\|invite\|open` / `ULM_SIGNUP` | `off` (`open` with `-saas`) |
| SaaS mode, domains | `-saas`, `-app-domain`, `-ingest-domain` (`ULM_SAAS`, `ULM_APP_DOMAIN`, `ULM_INGEST_DOMAIN`) | off |
| Behind a proxy | `-trust-proxy` / `ULM_TRUST_PROXY=1` | off |
| Shared status page name | `-status-domain` / `ULM_STATUS_DOMAIN` (customers' own domains CNAME to it) | off |
| Public pages (home, pricing, product pages) | `-site on\|off` / `ULM_SITE` | on with `-saas`, else off |
| Licence check-in server | `-license-server` / `ULM_LICENSE_SERVER` | `https://app.aivapour.com` |
| Licence signing key (app.aivapour.com only; required with `-saas`) | `ULM_LICENSE_SIGNING_KEY` (environment only); see [operations.md](operations.md#self-hosted-licences) | off |
| Billing (Stripe) | `ULM_STRIPE_SECRET_KEY`, `ULM_STRIPE_WEBHOOK_SECRET` (environment only); see [operations.md](operations.md#billing-stripe) | off |
| Secret key | `ULM_SECRET_KEY` or `<data>/secret.key` | created on first start |
| Region name of this server's uptime probe | `-region` / `ULM_REGION` (probes in other regions: see [operations.md](operations.md#uptime-probes-in-other-regions)) | `main` |
| OTLP ports | `-otlp-grpc`, `-otlp-http` | `:4317`, `:4318` (also served on the main port) |

`ulm-server serve -h` lists every flag.

### Docker

```bash
docker compose up -d server
docker compose run --rm server init -data /data -email you@example.com
```

The server image is distroless and runs as non-root, with the data in the `ulmetry-data` volume. *Note:* the Docker files were written but not run during development (Docker wasn't available on the build machine). Please report anything that doesn't work.

### Licence key

A self-hosted server needs a licence key. Without one it accepts **1 host for 14 days**, then no data.

1. Sign up at app.aivapour.com and open **Settings → Self-hosted**. Get a free key (1 host) or buy more hosts, billed monthly or yearly.
2. On your server, open **Admin → Licence**, paste the key and press **Save key**.

One key covers every organisation on the server. If there are more hosts than the key allows, the oldest hosts are accepted and the newest are refused (their agents log why). The server checks in with app.aivapour.com once a day and picks up renewals and host changes by itself. The check-in sends a random server ID, the licence ID, the version, the operating system and the number of hosts and organisations. It never sends host names, metrics, logs or traces.

If the check-in can't get through, the server keeps working until the key expires and for 14 days after; super-admins see a warning from 14 days before expiry. Data is never deleted when a key runs out: only new data stops. A server behind a strict firewall needs outbound HTTPS to app.aivapour.com once a day, or a long-lived key issued by hand.

## Agents

### One-line install (systemd)

On each Linux host, with an ingest key from **Settings → API keys** (or `ulm-server key create -data /var/lib/ulmetry -org 1 -name web`):

```bash
curl -sSL https://app.example.com/install.sh | sudo sh -s ulm_YOUR_KEY
```

The installer:

- downloads the agent from your server (amd64 or arm64);
- creates the `ulmetry` user, adding it to the `adm`, `systemd-journal` and `docker` groups when they exist, so it can read logs and Docker stats;
- writes `/etc/ulmetry/agent.env` (server and key, mode 0640) and a starter `/etc/ulmetry/agent.yaml`;
- starts the `ulm-agent` service: no new privileges, read-only filesystem except its state folder, 96 MB memory cap.

Run the installer again to upgrade. Logs: `journalctl -u ulm-agent -f`.

### Configure

Either edit `/etc/ulmetry/agent.yaml` on the host (then `sudo systemctl restart ulm-agent`), or, easier, set log files, checks and APM routes in the dashboard. **Setup → Server agent** applies to all hosts, and the bottom of a host page applies to that host only. Agents apply dashboard settings within about 10 seconds, without a restart. See [deploy/dev/agent.yaml](../deploy/dev/agent.yaml) for every option.

### Docker

```bash
ULM_API_KEY=ulm_... docker compose up -d agent
```

The container runs with host networking and the host PID namespace, with `/proc`, `/sys`, `/var/log` and the Docker socket mounted read-only.

### By hand

```bash
ULM_SERVER=https://ingest.example.com ULM_API_KEY=ulm_... ./ulm-agent -config /etc/ulmetry/agent.yaml
```

Environment variables: `ULM_SERVER`, `ULM_API_KEY`, `ULM_HOSTNAME`, `ULM_STATE_DIR` (default `/var/lib/ulmetry-agent`), `ULM_PROC_ROOT`, `ULM_SYS_ROOT`.
