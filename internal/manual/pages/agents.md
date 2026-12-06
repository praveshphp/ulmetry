# Install the agent

The agent watches one Linux machine and sends its numbers and logs to your Ulmetry server. Install it on every Linux server you want to see.

- Works on any 64-bit Linux with systemd (Ubuntu, Debian, CentOS, Rocky, AlmaLinux, Amazon Linux…), x86_64 and ARM64.
- Uses about 15 MB of memory and almost no CPU.
- Needs to reach your Ulmetry server over HTTPS (or HTTP on your network). Nothing needs to reach the agent.

## One-line install (recommended)

1. In the dashboard open **Setup → Server agent** and copy the install command (it has your server's address).
2. On the Linux machine, run it with your ingest key in place of `ulm_YOUR_KEY` (keys are under **Settings → API keys**):

```bash Linux
curl -sSL https://ingest.example.com/install.sh | sudo sh -s ulm_YOUR_KEY
```

![Setup: copy the install command](img/setup.jpg)

From Windows, open PowerShell, connect with `ssh user@your-linux-server`, then paste the command.

The installer:

- downloads the agent from your Ulmetry server (it picks x86_64 or ARM64);
- creates the `ulmetry` user and lets it read logs and Docker stats;
- writes `/etc/ulmetry/agent.env` (server and key) and `/etc/ulmetry/agent.yaml` (settings);
- starts the `ulm-agent` service with tight limits (read-only system, 96 MB memory cap).

The machine appears under **Hosts** within about 10 seconds. Run the same command again to upgrade the agent.

### Check that it runs

```bash Linux
sudo systemctl status ulm-agent
sudo journalctl -u ulm-agent -f
```

## Ship logs

Tell the agent which log files to send. The easiest way is in the dashboard: **Setup → Server agent** (for all your machines) or at the bottom of a host's page (for one machine). Agents apply it within 10 seconds, without a restart.

Or edit `/etc/ulmetry/agent.yaml` on the machine and restart (`sudo systemctl restart ulm-agent`):

```yaml /etc/ulmetry/agent.yaml
logs:
  files:
    - path: /var/log/nginx/access.log       # wildcards work: /var/log/nginx/*.log
      service: shop                        # a name you choose; it groups logs and APM
      parser: access                       # access, php, json, plain or auto (default)
    - path: /var/log/php8.2-fpm.log
      parser: php                          # keeps PHP stack traces together
    - path: /var/www/app/storage/logs/*.log
      service: laravel
  docker:
    enabled: true                          # container logs (default: on when Docker is installed)
```

| Parser | For |
|---|---|
| `access` | Nginx, Apache, OpenLiteSpeed / LiteSpeed access logs (also gives you APM) |
| `php` | PHP error logs: one entry per error, with its stack trace |
| `json` | JSON lines: fields and levels are kept |
| `plain` | anything else |
| `auto` | guesses per line (default) |

## Response times (APM) from your web server

Every access-log line becomes requests per minute, errors and response time per page. For response times, the log line must include how long the request took:

**Nginx:** add `$request_time` at the end of the log format:

```nginx /etc/nginx/nginx.conf
log_format timed '$remote_addr - $remote_user [$time_local] "$request" $status $body_bytes_sent '
                 '"$http_referer" "$http_user_agent" $request_time';
access_log /var/log/nginx/access.log timed;
```

**Apache:** add `%D` (microseconds) at the end of the `LogFormat`:

```apache /etc/apache2/apache2.conf
LogFormat "%h %l %u %t \"%r\" %>s %b \"%{Referer}i\" \"%{User-Agent}i\" %D" timed
CustomLog ${APACHE_LOG_DIR}/access.log timed
```

**OpenLiteSpeed / LiteSpeed:** in WebAdmin → Virtual Host → Log → Access Log, set a custom log format ending in `%D`.

Reload the web server (`sudo systemctl reload nginx`, `sudo systemctl reload apache2`). Pages are grouped automatically: `/post/123` becomes `/post/:id`. To group your own way:

```yaml /etc/ulmetry/agent.yaml
apm:
  routes:
    - match: /product/*
      name: /product/:slug
  ignore: [/health]
```

## Checks from inside the machine

The agent can check services that aren't reachable from outside, such as a database:

```yaml /etc/ulmetry/agent.yaml
checks:
  - name: mysql
    type: tcp
    target: 127.0.0.1:3306
  - name: app-health
    type: http
    target: http://127.0.0.1:8000/health
    keyword: ok
```

Results show on the host's page; alert on them with a metric rule (`agent_check_up`).

## Docker

Run the agent as a container instead (it still reports the whole machine):

```bash Linux
docker run -d --name ulm-agent --restart unless-stopped \
  --network host --pid host \
  -v /proc:/host/proc:ro -v /sys:/host/sys:ro -v /var/log:/var/log:ro \
  -v /var/run/docker.sock:/var/run/docker.sock:ro \
  -e ULM_PROC_ROOT=/host/proc -e ULM_SYS_ROOT=/host/sys \
  -e ULM_SERVER=https://ingest.example.com -e ULM_API_KEY=ulm_YOUR_KEY \
  registry.example.com/ulmetry/agent:1.0.0
```

The image name depends on where the Ulmetry owner published it ([Install with Docker](/docs/install-docker)).

## Uninstall

```bash Linux
sudo systemctl disable --now ulm-agent
sudo rm /etc/systemd/system/ulm-agent.service /usr/local/bin/ulm-agent
sudo rm -f /etc/ulmetry/agent.env /etc/ulmetry/agent.yaml
sudo rm -rf /var/lib/ulmetry-agent
sudo systemctl daemon-reload
```

Then remove the host in the dashboard (open it, **Remove host** at the bottom), so it stops counting towards your plan or licence.

## Windows machines

The agent reads Linux system files, so it does not run on Windows. To keep an eye on Windows machines:

- **Uptime checks** test their websites and ports from outside ([Uptime and alerts](/docs/uptime-alerts)).
- **OpenTelemetry** in your .NET, Node.js, Python, PHP or Java apps sends request timings and errors ([Apps](/docs/apps)).
- **WSL** (Linux inside Windows): an agent there reports the WSL system, which is useful for development only.

## If the host doesn't appear

| In `journalctl -u ulm-agent` | Meaning and fix |
|---|---|
| `server rejected API key` | the key is wrong or was deleted: create a new one under **Settings → API keys** and run the installer again |
| `connection refused`, `timeout`, `no such host` | the machine can't reach the server: check the address, DNS and firewalls |
| `certificate` errors | the server's HTTPS certificate isn't valid yet ([Troubleshooting](/docs/troubleshooting)) |
| `over the plan limit` | your plan's host limit is reached: choose a bigger plan or remove a host |
| `licence of this Ulmetry server covers N host(s)` | self-hosted: the licence allows fewer hosts ([Self-hosted](/docs/self-hosted)) |
