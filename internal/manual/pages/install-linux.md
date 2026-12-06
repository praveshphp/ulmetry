# Install the server on Linux

This page installs `ulm-server` on a Linux server (Ubuntu, Debian, Rocky, AlmaLinux and others) with HTTPS on your own domain. It takes about 15 minutes.

## What you need

- A Linux server, 64-bit (x86_64 or ARM64). Minimum 1 CPU and 1 GB memory; 2 CPUs and 4 GB for many hosts.
- A domain name for the dashboard, for example `app.example.com`, with a DNS **A record** pointing to the server's IP address.
- Ports **80** and **443** open to the internet (for HTTPS certificates and the dashboard).
- The release file `ulmetry-<version>-linux-amd64.tar.gz` (or `-arm64`). The owner of Ulmetry builds it with `make release` (see [Commands](/docs/commands#building-releases)); customers get it from their provider.

> All commands below run on the server, in a terminal (SSH). Lines starting with `sudo` need an administrator account.

## 1. Copy the release to the server

From your computer, copy the file to the server. On Linux or macOS:

```bash Linux / macOS
scp ulmetry-v1.0.0-linux-amd64.tar.gz root@app.example.com:/tmp/
```

On Windows, in PowerShell (OpenSSH is built into Windows 10 and 11):

```powershell Windows
scp .\ulmetry-v1.0.0-linux-amd64.tar.gz root@app.example.com:/tmp/
```

Then connect to the server and unpack it:

```bash Linux server
ssh root@app.example.com
cd /tmp
tar -xzf ulmetry-v1.0.0-linux-amd64.tar.gz
cd ulmetry-v1.0.0-linux-amd64
ls
# ulm-server  ulm-agent  ulm-server.service  README.md
```

## 2. Create the user and folders

Ulmetry runs as its own user, `ulmetry`, never as root:

```bash Linux server
sudo useradd --system --home /var/lib/ulmetry --shell /usr/sbin/nologin ulmetry
sudo install -m 0755 ulm-server /usr/local/bin/ulm-server
sudo install -d -o ulmetry -g ulmetry -m 0750 /var/lib/ulmetry /var/backups/ulmetry
```

## 3. Create your account

`init` creates the first organisation, your login (a **super-admin**) and an ingest key for agents:

```bash Linux server
sudo -u ulmetry /usr/local/bin/ulm-server init -data /var/lib/ulmetry -email you@example.com -org "My Company"
```

It prints your **password** (once) and an **ingest key** (`ulm_…`). Copy both somewhere safe. To choose the password yourself, add `-password 'your-password'`.

## 4. Settings: domain and HTTPS

Create the settings file:

```bash Linux server
sudo install -d -m 0750 /etc/ulmetry
sudo nano /etc/ulmetry/server.env
```

Write this (with your domain and email), save with **Ctrl+O**, **Enter**, then **Ctrl+X**:

```bash /etc/ulmetry/server.env
ULM_TLS_DOMAINS=app.example.com
ULM_TLS_EMAIL=you@example.com
ULM_PUBLIC_URL=https://app.example.com
ULM_BACKUP_DIR=/var/backups/ulmetry
```

Protect it (it may hold passwords later):

```bash Linux server
sudo chmod 600 /etc/ulmetry/server.env
```

Ulmetry gets a free Let's Encrypt certificate for the domain on first visit and renews it automatically. Already running Nginx, Apache or OpenLiteSpeed on this server? Then see [Production setup](/docs/production#behind-nginx-apache-or-openlitespeed) instead of using built-in HTTPS.

Optional settings you can add to the same file:

| Setting | Example | What it does |
|---|---|---|
| `ULM_SMTP_HOST`, `ULM_SMTP_PORT`, `ULM_SMTP_USER`, `ULM_SMTP_PASS`, `ULM_SMTP_FROM` | `smtp.example.com`, `587`, … | sends alert, password-reset and invitation emails |
| `ULM_SIGNUP` | `open` | lets anyone create an account (`off` = invitations only, the default) |
| `ULM_SITE` | `on` | shows the public website at `/` to visitors |

## 5. Start it

```bash Linux server
sudo install -m 0644 ulm-server.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now ulm-server
```

Check that it runs:

```bash Linux server
sudo systemctl status ulm-server
sudo journalctl -u ulm-server -f
```

You should see `ulm-server listening`. Press **Ctrl+C** to stop watching the log (the server keeps running). If a firewall is on, open the ports:

```bash Linux server (Ubuntu ufw)
sudo ufw allow 80/tcp
sudo ufw allow 443/tcp
```

```bash Linux server (Rocky / AlmaLinux firewalld)
sudo firewall-cmd --permanent --add-service=http --add-service=https
sudo firewall-cmd --reload
```

## 6. Sign in

Open `https://app.example.com` in your browser and sign in with the email and password from step 3.

![The sign-in page](img/login.jpg)

You land on **Hosts**, empty for now. Next:

1. **Watch this server too:** open **Setup**, copy the install command and run it on the server ([Install the agent](/docs/agents)).
2. **Add a licence key** under **Admin → Licence** (a self-hosted server accepts 1 host for 14 days without one; see [Self-hosted customer guide](/docs/self-hosted)). If this server *is* your hosted service for customers, read [Running it as a service](/docs/saas) instead.
3. **Look around Admin:** [Super-admin guide](/docs/super-admin).

## Upgrade to a new version

Copy the new release to the server, then:

```bash Linux server
sudo install -m 0755 ulm-server /usr/local/bin/ulm-server
sudo systemctl restart ulm-server
```

Data stays; database changes run automatically on start. Agents keep their data while the server restarts and send it afterwards.

## Uninstall

```bash Linux server
sudo systemctl disable --now ulm-server
sudo rm /etc/systemd/system/ulm-server.service /usr/local/bin/ulm-server
# Only if you want to delete all data and backups too:
sudo rm -rf /var/lib/ulmetry /var/backups/ulmetry /etc/ulmetry
sudo userdel ulmetry
```
