# Hosted customer guide

You use Ulmetry on a provider's website (in this manual `app.example.com`). You don't install any server: you sign up, install a small agent on your Linux servers, and watch everything in the browser.

## 1. Create your account

Open `https://app.example.com/signup` (or **Start free trial** on the website). Enter your email, a password (at least 8 characters) and your organisation or team name, accept the terms, and press **Create account**.

![The sign-up page](img/signup.jpg)

If the provider has email set up, you get a confirmation email first: click its link, then sign in.

## 2. Choose what to monitor

After sign-up the **Welcome** page asks what you want to watch:

![Welcome: servers, apps, a WordPress site or just a website](img/welcome.jpg)

| Choice | What happens next |
|---|---|
| **Servers** | install the agent on each Linux server ([step 3](#3-install-the-agent)) |
| **Apps** | send traces from your code with OpenTelemetry ([Apps](/docs/apps)) |
| **WordPress site** | install the Ulmetry plugin ([Apps](/docs/apps#wordpress)) |
| **Just a website** | add an uptime check, nothing to install ([Uptime and alerts](/docs/uptime-alerts)) |

An ingest key is created for you automatically.

## 3. Install the agent

Open **Setup → Server agent**. It shows the install command for your server. Replace `ulm_YOUR_KEY` with your ingest key (the Welcome page makes one for you; you also find keys under **Settings → API keys**):

![Setup: the install command for your servers, with your key](img/setup.jpg)

Copy it and run it on each Linux server (as a user that can use `sudo`):

```bash Linux server
curl -sSL https://ingest.example.com/install.sh | sudo sh -s ulm_YOUR_KEY
```

From Windows, connect to the Linux server with SSH first (`ssh user@your-server` in PowerShell), then paste the command. Within about 10 seconds the server appears under **Hosts**. More options (Docker, logs, APM): [Install the agent](/docs/agents).

## 4. Look around

![Hosts: your servers at a glance](img/hosts.jpg)

- **Hosts:** every server; click one for its charts and processes.
- **Logs:** search and follow your log files live.
- **APM:** requests, errors and response times per page or endpoint.
- **Uptime:** website and port checks, with a public status page.
- **Alerts:** rules and notifications.
- **Dashboards:** your own charts.

Each page is explained in [Using the dashboard](/docs/dashboard).

## 5. Get alerts

New accounts already have sensible alert rules (host down, high CPU, memory, disk, site down, certificate expiring). Add where to send them under **Alerts → Channels** (Slack, Telegram, Discord, email or webhook) and press **Test**. Details: [Uptime and alerts](/docs/uptime-alerts).

## 6. Invite your team

**Settings → Members → Invite** with their email and a role (owner, admin or viewer). See [Team and roles](/docs/team).

## 7. Choose a plan

![Settings → Billing](img/settings-billing.jpg)

Under **Settings → Billing** (owners only) you see your plan, today's usage, an estimate of this month's bill, and the plans you can choose. **Choose** takes you to the secure payment page; **Manage billing** opens the portal for cards, invoices and cancelling.

During a free trial, a banner shows the days left. When the trial ends, new data stops until you choose a plan; your data stays readable.

## Your organisation's settings

![Settings → Organisation: name, usage, retention and log scrubbing](img/settings-org.jpg)

| Tab | What you find there |
|---|---|
| **Organisation** | name, today's usage and limits, how long data is kept, log scrubbing, require two-factor login, delete the organisation |
| **Members** | invite people, change roles, remove members |
| **API keys** | ingest keys (agents and apps) and read keys (API) |
| **Billing** | plan and payment (owners) |
| **Self-hosted** | licence keys, if you also run Ulmetry yourself (owners) |
| **My account** | password, two-factor login, leave or delete your account |

## Keep your account safe

Turn on two-factor login under **Settings → My account**: scan the QR code with an authenticator app (Google Authenticator, Microsoft Authenticator, 1Password…), type the 6-digit code, and keep the 10 recovery codes somewhere safe.

![Settings → My account: password and two-factor login](img/settings-account.jpg)
