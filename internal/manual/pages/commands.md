# Commands

Every command, for Linux and Windows. On Linux the program is `/usr/local/bin/ulm-server` (run it as the `ulmetry` user with `sudo -u ulmetry`); on Windows it is `C:\Ulmetry\ulm-server.exe`. Every command shows its options with `-h`, for example `ulm-server serve -h`.

## ulm-server commands

| Command | What it does |
|---|---|
| `serve` | runs the server |
| `init` | first run: creates the organisation, a super-admin login and an ingest key |
| `user create` | adds a login to an organisation (or makes an existing one super-admin) |
| `key create`, `key revoke` | creates or revokes an API key |
| `backup` | backs up a **stopped** server's data folder |
| `restore` | restores a backup into a new, empty folder |
| `probe` | runs uptime checks from another region for a main server |
| `license keygen` | makes the licence signing key pair (provider only, once) |
| `license create` | signs a licence key offline (provider only) |
| `version` | prints the version |

### serve

```bash Linux
sudo -u ulmetry ulm-server serve -data /var/lib/ulmetry -listen :8080
```

```powershell Windows
C:\Ulmetry\ulm-server.exe serve -data C:\Ulmetry\data -listen :8080
```

Normally the systemd service (Linux) or the scheduled task (Windows) runs it for you.

### init

```bash Linux
sudo -u ulmetry ulm-server init -data /var/lib/ulmetry -email you@example.com -org "My Company"
```

```powershell Windows
C:\Ulmetry\ulm-server.exe init -data C:\Ulmetry\data -email you@example.com -org "My Company"
```

Options: `-password` (or `ULM_ADMIN_PASSWORD`), otherwise one is generated and printed.

### user create

```bash Linux
sudo -u ulmetry ulm-server user create -data /var/lib/ulmetry -org 1 -email anna@example.com -role admin
```

```powershell Windows
C:\Ulmetry\ulm-server.exe user create -data C:\Ulmetry\data -org 1 -email anna@example.com -role admin
```

Options: `-role owner|admin|viewer` (default viewer), `-password`, `-super-admin`. The organisation's number (`-org`) is shown under **Admin → Organisations**.

### key create and key revoke

```bash Linux
sudo -u ulmetry ulm-server key create -data /var/lib/ulmetry -org 1 -name web-servers
sudo -u ulmetry ulm-server key revoke -data /var/lib/ulmetry -org 1 -id 3
```

```powershell Windows
C:\Ulmetry\ulm-server.exe key create -data C:\Ulmetry\data -org 1 -name web-servers
C:\Ulmetry\ulm-server.exe key revoke -data C:\Ulmetry\data -org 1 -id 3
```

`-kind read` makes a read key for the API instead of an ingest key. Keys are easier to manage under **Settings → API keys**.

### backup and restore

```bash Linux
sudo systemctl stop ulm-server
sudo -u ulmetry ulm-server backup -data /var/lib/ulmetry -out /var/backups/ulmetry
sudo systemctl start ulm-server
sudo -u ulmetry ulm-server restore -in /var/backups/ulmetry/ulmetry-backup-20261205-030000.tar.zst -data /var/lib/ulmetry-restored
```

```powershell Windows
Stop-ScheduledTask -TaskName "Ulmetry"
C:\Ulmetry\ulm-server.exe backup -data C:\Ulmetry\data -out C:\Ulmetry\backups
Start-ScheduledTask -TaskName "Ulmetry"
C:\Ulmetry\ulm-server.exe restore -in C:\Ulmetry\backups\ulmetry-backup-20261205-030000.tar.zst -data C:\Ulmetry\data-restored
```

A running server makes its own backups with `ULM_BACKUP_DIR` (and **Admin → Server → Back up now**); `backup` is for a stopped server.

### ulm-server probe

Runs on another machine (Linux), with a token from **Admin → Probes**:

```bash Linux
ULM_PROBE_TOKEN=ulmp_YOUR_TOKEN ulm-server probe -server https://app.example.com
```

To keep it running, create `/etc/ulmetry/probe.env` with `ULM_PROBE_TOKEN=ulmp_…` (`chmod 600`) and `/etc/systemd/system/ulm-probe.service`:

```ini /etc/systemd/system/ulm-probe.service
[Unit]
Description=Ulmetry uptime probe
After=network-online.target
Wants=network-online.target

[Service]
EnvironmentFile=/etc/ulmetry/probe.env
ExecStart=/usr/local/bin/ulm-server probe -server https://app.example.com
DynamicUser=yes
AmbientCapabilities=CAP_NET_RAW
NoNewPrivileges=yes
ProtectSystem=strict
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
```

```bash Linux
sudo systemctl daemon-reload
sudo systemctl enable --now ulm-probe
```

### license keygen and license create

See [Licences for customers](/docs/licences-admin).

## Server settings

Every setting can be a flag on `serve` or an environment variable. On Linux put the variables in `/etc/ulmetry/server.env`; on Windows set them as machine environment variables ([how](/docs/install-windows#5-settings)).

| Variable | Flag | Default | What it does |
|---|---|---|---|
| `ULM_DATA` | `-data` | `./data` | data folder |
| `ULM_LISTEN` | `-listen` | `:8080` | address and port of the dashboard |
| `ULM_PUBLIC_URL` | `-public-url` | | the dashboard's address, used in emails and links |
| `ULM_TLS_DOMAINS`, `ULM_TLS_EMAIL` | `-tls-domains`, `-tls-email` | | built-in HTTPS with Let's Encrypt |
| `ULM_TLS_CERT`, `ULM_TLS_KEY` | `-tls-cert`, `-tls-key` | | your own certificate files |
| `ULM_SMTP_HOST`, `_PORT`, `_USER`, `_PASS`, `_FROM` | | port 587 | email |
| `ULM_SIGNUP` | `-signup` | `off` (`open` with SaaS) | who can create accounts: `off`, `invite`, `open` |
| `ULM_SAAS=1` | `-saas` | | hosted service mode ([details](/docs/saas)) |
| `ULM_APP_DOMAIN`, `ULM_INGEST_DOMAIN` | `-app-domain`, `-ingest-domain` | | separate names for the dashboard and for data |
| `ULM_STATUS_DOMAIN` | `-status-domain` | | name for public status pages |
| `ULM_SITE` | `-site` | on with SaaS | public website at `/` |
| `ULM_TRUST_PROXY=1` | `-trust-proxy` | | behind a reverse proxy |
| `ULM_SECURE_COOKIES=1` | `-secure-cookies` | | cookies only over HTTPS (behind a proxy) |
| `ULM_BACKUP_DIR` | `-backup-dir` | off | scheduled backups (every 24 h, keep 7) |
| | `-retention`, `-retention-1m`, `-retention-1h`, `-log-retention`, `-trace-retention` | 15d, 90d, 1y, 7d, 3d | how long data is kept |
| `ULM_OTLP_GRPC`, `ULM_OTLP_HTTP` | `-otlp-grpc`, `-otlp-http` | `:4317`, `:4318` | OpenTelemetry ports |
| `ULM_REGION` | `-region` | `main` | name of this server's uptime region |
| `ULM_LICENSE_SERVER` | `-license-server` | `https://app.aivapour.com` | where a self-hosted server checks in |
| `ULM_LICENSE_SIGNING_KEY` | | | provider only: signs licence keys (environment only) |
| `ULM_STRIPE_SECRET_KEY`, `ULM_STRIPE_WEBHOOK_SECRET` | | | Stripe billing (environment only) |
| `ULM_SECRET_KEY` | | `<data>/secret.key` | encrypts stored channel secrets |
| | `-debug` | | more detail in the log |

## Agent settings

| Variable | What it does |
|---|---|
| `ULM_SERVER` | the server's address |
| `ULM_API_KEY` | the ingest key |
| `ULM_HOSTNAME` | the name shown in the dashboard (default: the machine name) |
| `ULM_STATE_DIR` | where it keeps read positions and its offline buffer |

Everything else is in `/etc/ulmetry/agent.yaml` ([Install the agent](/docs/agents)).

## Service commands

```bash Linux (server)
sudo systemctl status ulm-server
sudo systemctl restart ulm-server
sudo journalctl -u ulm-server -f
```

```bash Linux (agent)
sudo systemctl status ulm-agent
sudo systemctl restart ulm-agent
sudo journalctl -u ulm-agent -f
```

```powershell Windows (server)
Get-ScheduledTask -TaskName "Ulmetry"
Stop-ScheduledTask -TaskName "Ulmetry"
Start-ScheduledTask -TaskName "Ulmetry"
```

## Building releases

For the owner of the Ulmetry source code. You need Go, Node.js and GNU make (on Windows: Git for Windows and `winget install GnuWin32.Make`).

```bash Linux / Windows (Git Bash or PowerShell)
make web               # build the dashboard
make test              # run all tests
make release           # Linux: dist/ulmetry-<version>-linux-amd64.tar.gz and -arm64
make release-windows   # Windows: dist/ulm-server-windows-amd64.exe
```

Both release targets need `deploy/license.pub` ([Licences for customers](/docs/licences-admin#1-make-your-signing-key-once)); `ALLOW_DEV_LICENSE=1 make release` makes a test build without it.

## Development

| Command | What it does |
|---|---|
| `make build` | server for this computer and the Linux agent, in `bin/` |
| `make run-server` | a development server on port 8080 with data in `./data` |
| `make run-agent` | builds the agent and runs it (inside WSL on Windows) |
| `make stripefake` | a fake Stripe on port 12111 for billing tests |
| `make tracegen KEY=ulm_…` | sends demo traces |
| `make wp-test KEY=ulm_…` | tests the WordPress plugin against a running server |
