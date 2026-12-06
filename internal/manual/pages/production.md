# Production setup

Checklist and options for a server that others depend on.

## Checklist

1. **HTTPS** on your domain (built in, or through your reverse proxy below).
2. **Email (SMTP)** set, so alerts, password resets and invitations work.
3. **Backups** on (`ULM_BACKUP_DIR`), and copied off the server ([Backups](#backups)).
4. **Licence key** added under **Admin → Licence** (self-hosted), or the signing key set (hosted service, see [Running it as a service](/docs/saas)).
5. **A second super-admin** for emergencies (**Admin → Users**).
6. **Two-factor login** for every super-admin (**Settings → My account**).

## Behind Nginx, Apache or OpenLiteSpeed

If a web server already uses ports 80 and 443 on the machine, run Ulmetry on a local port and let the web server pass requests to it.

1. Start Ulmetry on `127.0.0.1:8080`: edit the `ExecStart` line of the service file:

   ```bash Linux server
   sudo systemctl edit --full ulm-server
   # change the ExecStart line to:
   # ExecStart=/usr/local/bin/ulm-server serve -data /var/lib/ulmetry -listen 127.0.0.1:8080
   sudo systemctl restart ulm-server
   ```

2. In `/etc/ulmetry/server.env`, remove the `ULM_TLS_*` lines and add:

   ```bash /etc/ulmetry/server.env
   ULM_PUBLIC_URL=https://app.example.com
   ULM_SECURE_COOKIES=1
   ULM_TRUST_PROXY=1
   ```

3. Configure your web server.

**Nginx** (`/etc/nginx/sites-available/ulmetry`, certificate from certbot):

```nginx Nginx
server {
    listen 443 ssl http2;
    server_name app.example.com;
    ssl_certificate     /etc/letsencrypt/live/app.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/app.example.com/privkey.pem;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto https;
        proxy_buffering off;          # live log tail
        client_max_body_size 20m;     # large agent batches
    }
}
```

**Apache** (`a2enmod proxy proxy_http headers ssl`):

```apache Apache
<VirtualHost *:443>
    ServerName app.example.com
    SSLEngine on
    SSLCertificateFile    /etc/letsencrypt/live/app.example.com/fullchain.pem
    SSLCertificateKeyFile /etc/letsencrypt/live/app.example.com/privkey.pem

    RequestHeader set X-Forwarded-Proto "https"
    ProxyPreserveHost On
    ProxyPass        /api/v1/logs/tail http://127.0.0.1:8080/api/v1/logs/tail flushpackets=on
    ProxyPass        / http://127.0.0.1:8080/
    ProxyPassReverse / http://127.0.0.1:8080/
</VirtualHost>
```

**OpenLiteSpeed:** in WebAdmin, add an **External App** of type *Web Server* pointing to `127.0.0.1:8080`, then a **Context** `/` of type *Proxy* using it, on your HTTPS listener.

> OpenTelemetry over gRPC needs HTTP/2 all the way to Ulmetry. Through a proxy, the simplest is to have apps send over HTTP (`OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf`), which works everywhere.

## Backups

With `ULM_BACKUP_DIR` set, the server makes a backup every 24 hours and keeps the newest 7. **Admin → Server → Back up now** makes one at any time and lists them for download.

Copy them off the server, for example every night with cron and rclone:

```bash Linux server
sudo crontab -e
# add:
30 3 * * * rclone copy /var/backups/ulmetry remote:ulmetry-backups
```

Restore into a new, empty folder:

```bash Linux server
sudo systemctl stop ulm-server
sudo -u ulmetry ulm-server restore -in /var/backups/ulmetry/ulmetry-backup-20261205-030000.tar.zst -data /var/lib/ulmetry-restored
# point the service at /var/lib/ulmetry-restored (or move it to /var/lib/ulmetry), then:
sudo systemctl start ulm-server
```

```powershell Windows
Stop-ScheduledTask -TaskName "Ulmetry"
C:\Ulmetry\ulm-server.exe restore -in C:\Ulmetry\backups\ulmetry-backup-20261205-030000.tar.zst -data C:\Ulmetry\data-restored
```

> Backups contain all data and the secret key. Keep them private.

## How long data is kept

| Data | Default | Setting |
|---|---|---|
| Metrics, every 10 s | 15 days | `-retention` |
| Metrics, per minute | 90 days | `-retention-1m` |
| Metrics, per hour | 1 year | `-retention-1h` |
| Logs | 7 days | `-log-retention` |
| Traces | 3 days | `-trace-retention` |

Plans can keep less (**Admin → Plans**). Plan disk at about 75 MB per host per month, plus logs.

## Updates

See [Install on Linux](/docs/install-linux#upgrade-to-a-new-version) and [Install on Windows](/docs/install-windows#upgrade).
