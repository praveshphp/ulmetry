# Uptime checks and alerts

## Add an uptime check

1. **Uptime → Add check**.
2. Choose the kind:
   - **HTTP** for a website or API: the full address (`https://example.com/health`), the expected status codes (`200-399`), and optionally a word that must be on the page.
   - **TCP** for any port, for example a mail or database server: `mail.example.com:587`.
   - **Ping** for a machine that answers ping.
3. Choose how often (every minute is common) and after how many failures in a row it counts as down (2 by default).
4. **Test** runs it once now; **Save** starts it.

![Uptime: your checks with response time and uptime](img/uptime.jpg)

HTTPS checks also watch the certificate and warn before it expires.

### A check's page

![A check: response time per region and incidents](img/check-detail.jpg)

Response time and uptime over the chosen range, results per region (when the server has [probes](/docs/super-admin#probes)), and every incident with its start, length and error.

## Public status page

Under **Uptime → Public status page**, turn it on and give it a title. Tick **Show on public status page** for each check that customers may see. The page is at `https://app.example.com/status/your-organisation`, or on the provider's status address (`https://status.example.com/your-organisation`).

![The public status page your customers see](img/status-page.jpg)

**On your own domain** (for example `status.yourcompany.com`): enter it under **Your own domain**, add the DNS record shown (a CNAME, or a TXT record), and press **Verify**. HTTPS is set up automatically.

## Alerts

New organisations start with rules for: a host going quiet, high CPU, high memory, disks filling up, a site going down and certificates expiring. You only need to say where messages go.

![Alerts: rules and where they send](img/alerts.jpg)

### 1. Add a channel

**Alerts → Channels → Add channel**, choose the kind and press **Test** to see that a message arrives:

| Channel | What you need |
|---|---|
| **Slack** | an incoming webhook URL (Slack → Apps → Incoming Webhooks) |
| **Telegram** | a bot token (from @BotFather) and the chat ID |
| **Discord** | a channel webhook URL (channel settings → Integrations → Webhooks) |
| **Email** | addresses; the server needs SMTP set up |
| **Webhook** | any URL; Ulmetry posts signed JSON |

### 2. Rules

**Alerts → Rules → Add rule**. Kinds of rules:

| Rule | Example |
|---|---|
| Metric | CPU above 90 % for 5 minutes on any host |
| Host down | no data from a host for 2 minutes |
| Log | more than 10 lines with "Fatal error" in 5 minutes |
| Uptime | a check is down |
| Certificate | a certificate expires in less than 14 days |
| Endpoint (APM) | error rate or p95 response time of an endpoint or service |
| Container | a container restarts or stops |

Each rule has a severity, the channels to notify, and an optional reminder while it stays broken. You get one message when it fires and one when it is resolved.

### 3. Silences

During maintenance, **Alerts → Silences → Add silence** pauses messages for a rule or a host until the time you choose.
