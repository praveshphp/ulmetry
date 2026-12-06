# Troubleshooting

## First, read the log

Most problems explain themselves in the server's or agent's log.

```bash Linux
sudo journalctl -u ulm-server -n 100      # server, last 100 lines
sudo journalctl -u ulm-agent -n 100       # agent
```

```powershell Windows
# Run the server in a PowerShell window to see its log:
Stop-ScheduledTask -TaskName "Ulmetry"
C:\Ulmetry\ulm-server.exe serve -data C:\Ulmetry\data -listen :8080 -debug
```

## The dashboard doesn't open

| Symptom | Fix |
|---|---|
| Browser says it can't connect | the server isn't running (`systemctl status ulm-server`), or a firewall blocks the port |
| Certificate warning | built-in HTTPS: the domain must point to this server and ports 80 and 443 must be open from the internet; the certificate is requested on the first visit |
| "This address only receives monitoring data" | you opened the **ingest** name; use the **app** name |
| Sign-in fails | wrong email or password; too many attempts lock for a minute; a super-admin can make a reset link under **Admin → Users** |
| Signed in but sees "not a member of any organisation" | you left or were removed from your last organisation; ask to be invited, or create one under **Settings** |

## Forgot the super-admin password

With email set up, use **Forgot password?** on the sign-in page. Otherwise, from the server's terminal, give the login a new password by making a new super-admin login and resetting the old one under **Admin → Users**:

```bash Linux
sudo -u ulmetry ulm-server user create -data /var/lib/ulmetry -org 1 -email rescue@example.com -role owner -super-admin
```

## A host doesn't appear

See the table in [Install the agent](/docs/agents#if-the-host-doesn-t-appear).

## No response times on APM

Your access log has no request time. Add `$request_time` (Nginx) or `%D` (Apache, OpenLiteSpeed) to the log format ([how](/docs/agents#response-times-apm-from-your-web-server)).

## "Over the plan limit" or data dropped

The organisation's plan allows fewer hosts, logs or traces. **Settings → Organisation** shows today's usage and what was dropped. Choose a bigger plan under **Settings → Billing**, or (super-admin) change the limits under **Admin → Plans**.

## Licence notices (self-hosted)

| Notice | Fix |
|---|---|
| No licence key yet | get a key and paste it under **Admin → Licence** ([how](/docs/self-hosted)) |
| The key expires soon / has expired | check **Admin → Licence → Last check-in**: the server must reach the provider over HTTPS once a day; press **Check in now** |
| More hosts than the licence covers | buy more hosts, or remove old hosts (host page → **Remove host**) |
| The key was withdrawn | contact your provider; the reason is shown under **Admin → Licence** |

## SaaS mode won't start

The log says `SaaS mode needs ULM_LICENSE_SIGNING_KEY` or `does not match`: set the signing key made with `ulm-server license keygen`, the same one whose public half was built into this program ([Licences for customers](/docs/licences-admin)).

## Emails don't arrive

Check `ULM_SMTP_*` and the server log (`send … email` warnings). Port 587 needs STARTTLS (most providers); some use 465. Ask your email provider for SMTP settings, and check the spam folder.

## Alerts don't arrive

**Alerts → Channels → Test** shows the error directly (for example a wrong Slack URL or Telegram chat ID). Check that the rule includes the channel and isn't silenced.

## The server uses too much disk

Shorten retention (`-retention`, `-log-retention`, or per plan under **Admin → Plans**), or reduce log volume (ship fewer files). **Admin → Server** shows storage per organisation.

## Still stuck

Run the server with `-debug` and look at the lines around the problem. If you use a provider, send them your **Server ID** (from **Admin → Licence**) and the error message.
