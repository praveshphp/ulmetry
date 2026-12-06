# Ulmetry manual

Ulmetry watches your servers, websites and apps, and tells you when something is wrong. It collects:

- **Metrics:** CPU, memory, disk, network and Docker containers of every server.
- **Logs:** log files and container output, searchable and live.
- **APM:** how fast each page or API endpoint answers, and how often it fails.
- **Traces:** what happens inside one slow request (database queries, calls to other services).
- **Uptime:** whether your websites and ports answer, checked every minute.
- **Alerts:** a message to Slack, Telegram, Discord, email or a webhook when something breaks.

This manual explains every screen and every command, for Linux and Windows, with screenshots.

![The Hosts page: every server with its CPU, memory and disk](img/hosts.jpg)

## Which part should I read?

Find yourself in the table and follow the links in order.

| You are… | What you do | Read |
|---|---|---|
| **The owner of the Ulmetry server** (the super-admin) | You install Ulmetry on your server, run it for yourself or sell it to customers on your domain | [Concepts](/docs/concepts), [Install on Linux](/docs/install-linux) or [Windows](/docs/install-windows), [Super-admin guide](/docs/super-admin), [Running it as a service for customers](/docs/saas) |
| **A hosted customer** | You signed up on someone's Ulmetry website (for example `app.example.com`) | [Hosted customer guide](/docs/hosted), [Install the agent](/docs/agents), [Using the dashboard](/docs/dashboard) |
| **A self-hosted customer** | You run Ulmetry on your own server with a licence key | [Self-hosted customer guide](/docs/self-hosted), then the install and super-admin pages |
| **A team member** (owner, admin or viewer of an organisation) | Someone invited you | [Team and roles](/docs/team), [Using the dashboard](/docs/dashboard) |

## Five-minute tour

1. **Install the server** once ([Linux](/docs/install-linux), [Windows](/docs/install-windows) or [Docker](/docs/install-docker)). It is a single program with its storage built in: no database to install.
2. **Sign in** with the account the installer created. You are the super-admin.
3. **Install the agent** on each Linux server you want to watch: one command, copied from **Setup** ([details](/docs/agents)).
4. **Open the dashboard:** servers appear within 10 seconds, logs and request speed right after.
5. **Add uptime checks and alerts** so you hear about problems first ([details](/docs/uptime-alerts)).

> **About the screenshots:** they come from a test server running at `localhost`, so addresses in them look like `http://localhost:8097`. On your server you see your own domain.

> **Replace example.com.** Every address in this manual uses `example.com`. Write your own domain instead. For example, if your server will be at `monitor.mycompany.com`, then `https://app.example.com` becomes `https://monitor.mycompany.com`.

## What runs where

| Part | Runs on | What it does |
|---|---|---|
| `ulm-server` | one server (Linux or Windows) | the dashboard, storage, alerts and uptime checks |
| `ulm-agent` | every **Linux** server you watch | sends metrics and logs to `ulm-server` |
| Your apps (optional) | anywhere | send traces with OpenTelemetry ([details](/docs/apps)) |
| WordPress plugin (optional) | your WordPress site | sends page timings and PHP errors |

> The agent runs on **Linux only**. Windows machines can still be watched with uptime checks (from the outside) and OpenTelemetry (from inside your apps). See [Install the agent](/docs/agents#windows-machines).
