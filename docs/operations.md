# Running Ulmetry

## Backups

A backup is one `.tar.zst` file. It holds the config database, the secret key and every organisation's metrics (raw and rollups), logs and traces.

- **Scheduled:** start the server with `-backup-dir /var/backups/ulmetry`. It backs up every 24 h (`-backup-every`) and keeps the newest 7 (`-backup-keep`). The server keeps running and taking data while it backs up: each store writes a consistent snapshot first, mostly as hard links, so it takes seconds and little extra space.
- **On demand:** **Admin → Server → Back up now** (super-admins only). The same page lists backups for download.
- **Stopped server:** `ulm-server backup -data /var/lib/ulmetry -out /var/backups/ulmetry`.
- **Off-site:** copy the files elsewhere, e.g. `rclone copy /var/backups/ulmetry remote:ulmetry` from a cron job. Backups contain the secret key and all data: keep them private.

**Restore** into a new, empty folder, then start the server on it:

```bash
ulm-server restore -in ulmetry-backup-20261205-030000.tar.zst -data /var/lib/ulmetry-restored
ulm-server serve -data /var/lib/ulmetry-restored
```

## Upgrades

Replace the binary and restart (`sudo systemctl restart ulm-server`). Database migrations run on start. Agents keep running across server restarts: they buffer in memory and spill to disk (200 MB) while the server is away. To upgrade agents, run the install line again on each host.

## Retention and rollups

| Data | Default | Flag |
|---|---|---|
| Raw metrics (10 s) | 15 days | `-retention` |
| 1-minute rollups | 90 days | `-retention-1m` |
| 1-hour rollups | 1 year | `-retention-1h` |
| Logs | 7 days | `-log-retention` |
| Traces (sampled) | 3 days | `-trace-retention` |

These are the server's maximums. A plan can keep data for less (**Admin → Plans → Retention**, in days): the metric days cap raw data and rollups alike. A plan change applies within a minute to metrics and within an hour to logs and traces. Each organisation sees its own retention under **Settings → Organisation**.

An hourly job turns raw metrics older than about 2 hours into 1-minute and 1-hour rollups. Counters keep their last value per bucket (so rates stay exact); gauges keep the average (short spikes are smoothed on long ranges). Charts read raw data up to 6 h, 1-minute rollups up to 7 days, and 1-hour rollups beyond; the most recent hours always come from raw data. Progress is shown per organisation on the Server page.

## Sizing

See [BENCHMARKS.md](BENCHMARKS.md). A 2-vCPU / 4 GB server handles hundreds of hosts at normal rates. Plan disk at about 75 MB per host plus about 25 MB per log line per second, per host.

## Accounts and organisations

**Who manages what:**

- A **super-admin** manages the whole server under **Admin**: organisations, plans, users, backups. The login `ulm-server init` creates is one; servers upgraded from milestone 6 made the owners of the first organisation super-admins. Add more with `ulm-server user create -email … -super-admin` (also works for an existing login) or the checkbox under **Admin → Users**.
- In each organisation, **owners** manage members and organisation settings, **admins** change everything else (checks, alerts, dashboards, keys), **viewers** only look. One login can belong to several organisations with a different role in each.

**How people get accounts** (`-signup`):

| Mode | Who can create an account |
|---|---|
| `off` (default) | Invitations (**Settings → Members**) and `ulm-server user create` |
| `invite` | The same; the login page says to ask for an invitation |
| `open` (default with `-saas`) | Anyone: the sign-up page creates a login and an organisation they own |

**Email:** with SMTP set (`ULM_SMTP_*`), new sign-ups confirm their address before they can log in, and invitations and password resets are emailed. Without SMTP, nobody needs to confirm, the inviter gets the invitation link to pass on, and a super-admin can make a reset link under **Admin → Users**. Links work once: confirmations for 48 hours, resets for an hour, invitations for 7 days.

**Two-factor login:** anyone can switch it on under **Settings → My account** (authenticator app plus 10 recovery codes). An owner can require it for the whole organisation; members without it then only see their account page until they set it up. If someone loses their phone and codes, a super-admin can turn it off for them under **Admin → Users**.

**Protection:** password attempts are limited per account (10, then one a minute) and per IP address (30, then one every 10 seconds). Sign-ups are limited to 5 per IP address (then one every 10 minutes) and "email me a link" requests to 5 (then one every 5 minutes). Behind a reverse proxy, set `-trust-proxy` so the real client address is used.

## Plans and limits

Under **Admin → Plans** a super-admin defines plans. Every limit is optional (0 = unlimited):

| Limit | Applied |
|---|---|
| Hosts | a new host over the limit is refused |
| Metric samples per second | averaged over a minute (a bucket holds 60 seconds' worth) |
| Log bytes per day, trace spans per day | per UTC day, counted on log message text and on spans received |
| Uptime checks, shortest check interval | when checks are created or changed |
| Trial days | new organisations on the default plan get a trial; when it ends, data stops until the organisation moves to a plan without a trial |
| Retention (metrics, logs, traces) | days kept; 0 = the server maximum (see [Retention and rollups](#retention-and-rollups)) |

Organisations without a plan use the **default** plan; with no plan at all, nothing is limited (the self-hosted default). Changes apply within seconds.

Data over a limit is **dropped**, not queued: the server answers `429` with an `Ulm-Drop: 1` header, and agents drop that batch instead of retrying it (OpenTelemetry exporters get a "partial success" reply). Usage is counted per day (**Settings → Organisation** shows today's usage, the last two weeks and anything dropped), and the dashboard warns for 10 minutes after a drop. Checking the limits costs about 0.2 µs per request.

**Under Admin → Organisations** a super-admin can also:

- **Extend a trial** (+14 days from today or from its end, whichever is later).
- **Suspend** an organisation, with a reason its users see. Its members can still sign in and read their data, but nothing new is accepted, settings are read-only, and its uptime checks and alert rules stop. **Resume** undoes it.
- **Delete** an organisation (type its slug to confirm). This removes its records and data folder for good; only a backup can bring it back.

**SaaS servers start with two plans** (only when no plans exist yet, all editable): **Free**, the default (1 host, 100 samples/s, 100 MB of logs and 100,000 spans a day, 5 checks every 60 s or slower; metrics kept 7 days, logs and traces 1 day), and **Paid** (no limits; US$19/month including 3 hosts, then $5 per host, 10 GB of logs then $0.50/GB, 5 million spans then $0.20 per million). Your own first organisation is on the default plan too: move it to a plan without limits under **Admin → Organisations**.

## Billing (Stripe)

Plans with a price can be bought by organisation owners under **Settings → Billing**. Prices are set per plan under **Admin → Plans**: a monthly fee, a price per host, per GB of logs and per million spans, each above an included amount (all 0 = a free plan).

**Setting it up:**

1. In the Stripe dashboard (start in test mode), copy the **secret key**.
2. Add a webhook endpoint `https://<your app address>/api/v1/billing/webhook` for the events `checkout.session.completed`, `customer.subscription.updated`, `customer.subscription.deleted`, `invoice.paid` and `invoice.payment_failed`, and copy its **signing secret**.
3. Turn on the **customer portal** (Settings → Billing → Customer portal in Stripe) so customers can change cards, see invoices and cancel.
4. Start the server with both secrets in the environment (never as flags):

```bash
ULM_STRIPE_SECRET_KEY=sk_test_...
ULM_STRIPE_WEBHOOK_SECRET=whsec_...
```

The server log says `billing mode="stripe (test mode)"` (or `live`).

**What happens:**

- Saving a paid plan creates its Stripe product and prices (and three usage meters, once). Changing an amount creates new prices and archives the old ones; existing subscriptions keep their old price until they subscribe again.
- **Choose a plan** sends the owner to Stripe Checkout; when Stripe confirms (webhook), the organisation moves to that plan and any trial ends.
- Every day after midnight UTC the server reports each subscribed organisation's usage to Stripe: hosts active in the last 24 hours, MiB of logs and thousands of spans of the previous day (each day once; missed days are caught up for 3 days). Stripe totals the month and invoices it.
- **A failed payment** shows a warning on every page of the organisation's dashboard. If it is still unpaid after 7 days, the organisation is suspended ("payment failed"); a successful payment lifts that suspension (never one made by an administrator). Cancelling moves the organisation back to the default plan.
- **Settings → Billing** shows an estimate of this month's bill from usage so far. Stripe's invoice is the final amount.

**Trying it without a Stripe account:** `make stripefake` runs a local stand-in for Stripe (fake Checkout page with a Pay button, fake portal that can fail a payment or cancel). Start the server with `ULM_STRIPE_API=http://127.0.0.1:12111 ULM_STRIPE_SECRET_KEY=sk_test_fake ULM_STRIPE_WEBHOOK_SECRET=whsec_dev`.

## Public launch: the Free plan becomes a trial

During a beta, Free and Paid plans run side by side. At launch, **Admin → Plans → Make it a trial…** (on a free plan) turns Free into a trial:

- **New organisations** on it get a trial of the chosen length (30 days by default; we use 60 at launch).
- **Existing organisations** on it that have neither a trial nor a subscription get a trial ending after the **notice period** (30 days by default). Organisations that already have a trial keep it; running the switch again changes nothing for them.
- An optional **upgrade offer** (e.g. a promo code) is shown in the trial banner and in the reminder emails. Change it later under **Admin → Launch**.
- Every page of an organisation on a trial shows a banner with the days left (a warning in the last week). With SMTP set, owners get reminder emails **30, 7 and 1 days** before the end, once each; extending the trial starts the reminders over. New sign-ups don't get the 30-day email in their first two days.
- When the trial ends, new data is refused (`403`) until an owner chooses a paid plan under **Settings → Billing**. Existing data stays readable for its retention period. **Admin → Organisations → +14 days** extends a trial.
- To make one customer free, create a plan without a price and without trial days (say "Complimentary") and move their organisation to it under **Admin → Organisations**.

## Self-hosted licences

Every self-hosted server needs a licence key from app.aivapour.com. This section is about running the licence side; customers see **Settings → Self-hosted** there and **Admin → Licence** on their own server.

**Once: the signing key.** On a trusted machine run `ulm-server license keygen`. It writes the private key to `license-signing.key` (mode 0600, git-ignored) and the public key to `deploy/license.pub`. Commit the public key: `make release` builds it into the binaries and refuses to run without it (`ALLOW_DEV_LICENSE=1` makes a test build with the development key). Keep the private key secret and backed up in two places: whoever has it can make keys, and without it no key can be renewed. Set its content as `ULM_LICENSE_SIGNING_KEY` on app.aivapour.com only (environment, never a flag). SaaS mode refuses to start without it, or with a key that doesn't match the binary.

**The offer** (**Admin → Self-hosted**): free keys on or off, free hosts per key (1), and a price per extra host per month and per year (0 = not sold that way). Licences are a separate Stripe subscription with a quantity (the paid hosts); Ulmetry makes the product and prices when the first customer checks out, and new prices when you change them (existing subscriptions keep theirs). Licence events carry `kind=license` in their metadata and never change an organisation's hosted plan.

**What happens:**

- A customer gets a free key (one licence per organisation) or buys hosts; buying upgrades the same licence in place, so their server gets the new host count at its next daily check-in without pasting anything. Cancelling makes it a free licence again (or, with free keys off, a cancelled one that works until it expires).
- Free keys are valid 35 days and are renewed by the check-in while free keys are on. Switching free keys off stops new ones and renewals: those servers stop accepting data 14 days after their key expires.
- Paid keys are valid until the end of the paid period plus 3 days. A failed payment doesn't extend the key; nothing else happens to the organisation's hosted plan.
- **Issue a key by hand** for invoices, partners or your own servers: any host count and expiry, at no charge. `ulm-server license create -customer … -hosts … -expires YYYY-MM-DD` signs one offline (with `ULM_LICENSE_SIGNING_KEY` set), for a server that never goes online; such keys aren't listed and their check-ins say "unknown".
- **Withdraw** stops a licence at its servers' next check-in (with your note shown to them); **Restore** undoes it.
- **Self-hosted servers** lists every server that checked in: licence, version, system, hosts, organisations, first seen and last check-in. A licence used by more than one server in a week is flagged.

**On the customer's server:** without a key it accepts 1 host for 14 days, then nothing. With a key it accepts the key's number of hosts over all its organisations (the oldest hosts first; extra hosts get `429` with `Ulm-Drop`, so agents drop rather than queue). Super-admins see a warning 14 days before expiry; after expiry the key keeps working for 14 days; data is never deleted. The check-in goes to `https://app.aivapour.com` daily (hourly after a failure); `-license-server` / `ULM_LICENSE_SERVER` changes it for testing.

## Log scrubbing

Each organisation chooses what is removed from its logs and trace attributes **as they arrive, before anything is stored** (**Settings → Organisation → Log scrubbing**, owners only):

| Kind | Example | Becomes |
|---|---|---|
| Email addresses | `ann@example.com` | `[email]` |
| IP addresses | `203.0.113.7`, `2001:db8::1` | `[ip]` |
| Tokens and keys | `Bearer …`, `Basic …`, JWTs, Stripe/GitHub/AWS/Slack/Ulmetry keys, values of `password=`, `token:`, `"api_key": "…"` and similar, hex strings of 40+ characters | `[token]` |
| Card numbers | 13–19 digits passing the card checksum (`4111 1111 1111 1111`) | `[card]` |

It applies to agent logs, OpenTelemetry logs (WordPress plugin included) and span attributes, events and status messages. Trace IDs (32 hex characters), span IDs, routes and span names are never changed, so logs and traces stay linked. Data already stored is not rewritten.

Off by default on self-hosted servers. SaaS servers turn on emails and tokens for new organisations; change that default under **Admin → Launch**. Cost: about 0.5 µs per log line with everything on, nothing allocated for clean lines (see [BENCHMARKS.md](BENCHMARKS.md)).

## Legal pages and terms

Under **Admin → Legal** a super-admin publishes the **privacy policy**, **terms of service** and **data processing agreement (DPA)** in Markdown. Each starts from a plain-English template with [bracketed] parts to fill in. The templates are not legal advice: have the final text reviewed by a lawyer. Publishing is refused while the template's "Draft template" note is still at the top.

- Published documents are public at `/legal/privacy`, `/legal/terms` and `/legal/dpa`, and linked under the login and sign-up forms and on status pages served from the main address.
- Once terms are published, sign-up (and creating an account from an invitation) requires ticking "I accept the terms of service"; the version and time are stored with the user.
- Every published version is kept. A new version of the terms doesn't ask existing users to accept again.

## Deleting accounts and organisations

- **Settings → My account → Delete my account** (password required) deletes the login and the organisations where the user is the only member, with their data. It's refused while the user is the last owner of an organisation that has other members (make someone else an owner first).
- **Settings → Organisation → Delete this organisation** (owners; type the slug and the password) deletes the organisation and all its data.
- Both are refused while the organisation still has a Stripe subscription: cancel it under **Settings → Billing** first.
- Backups still contain deleted data until they are rotated out (`-backup-keep`).

## Uptime probes in other regions

By default every uptime check runs from the server itself. To confirm failures from other places, run probes on small servers elsewhere (any Linux VPS; a probe needs about 15 MB of RAM and outbound HTTPS to the main server only):

1. **Admin → Probes → Add a probe** with a region name (`eu-west`, `us-east`…: up to 32 lower-case letters, digits and dashes). Copy the token: it's shown once.
2. On the probe server, with the `ulm-server` binary:

   ```bash
   ULM_PROBE_TOKEN=ulmp_... ulm-server probe -server https://app.example.com
   ```

   `-server` can also come from `ULM_SERVER`; `-debug` logs more. The token is read only from the environment (flags show up in `ps`). To keep it running, a systemd unit `/etc/systemd/system/ulm-probe.service`:

   ```ini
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

   with `ULM_PROBE_TOKEN=ulmp_...` in `/etc/ulmetry/probe.env` (mode 0600). `CAP_NET_RAW` is only needed for ping checks.
3. The probe fetches the check list every 30 seconds, runs each check on its interval (the same checks as the server: HTTP with status and keyword, TCP, ping, TLS expiry; private addresses are blocked when the server blocks them) and reports every 5 seconds. **Admin → Probes** shows whether each probe is reporting.

**How "down" is decided:** each region's latest result is a vote. A check counts as failing only when **at least two regions** see it fail, or every region when fewer than two have reported in the last three intervals. So a network problem near one probe (or near the server) doesn't open an incident. The check page lists each region's result and charts response time per region. The server's own region is called `main`; rename it with `-region` (`ULM_REGION`). Remove a probe under **Admin → Probes** and its token stops working at once.

## Encryption at rest

Ulmetry doesn't encrypt its data files itself. Put the data folder (and the backup folder) on an encrypted disk: most cloud providers encrypt volumes by default or with a checkbox, and on your own hardware use LUKS (`cryptsetup`) for the partition. Secrets inside the database (notification tokens, 2FA secrets) are additionally encrypted with the server's secret key, passwords and API keys are stored as hashes, and backups contain the secret key, so keep them as private as the server.

## Status pages on their own address

- **Shared status domain:** with `-status-domain status.example.com` (DNS pointing at the server), each organisation's public status page is also at `https://status.example.com/<slug>`.
- **A customer's own domain:** under **Uptime → Public status page → Your own domain**, the organisation enters e.g. `status.customer.com`, adds a DNS record (a CNAME to the status domain, or a TXT record `_ulmetry.status.customer.com` with the shown token) and presses **Verify**. The domain then shows only that status page; with built-in HTTPS its certificate is requested automatically on the first visit (only for verified domains).
- On status names nothing else is served: no dashboard, no login, no API apart from the page's own data. Behind your own reverse proxy, the proxy must also handle those names and their certificates.

## The Server page

Super-admins see it under **Admin → Server**:

- the version, uptime and memory;
- ingest rates (samples, log lines and spans per second);
- storage per organisation and rollup progress;
- backups;
- a link to the Go profiler.

**Profiling:** `/debug/pprof/` is available to super-admins only. To capture a 30-second CPU profile, download it from that page, or use `go tool pprof` with your session cookie.

## Remote agent config

Settings written in the dashboard (**Setup → Server agent**, or a host page) override sections of each agent's local `agent.yaml`:

- **Allowed:** `interval`, `process_interval`, `top_processes`, `logs`, `apm`, `checks`. A section given replaces the local one.
- **Never allowed:** the server URL, the key and local paths.
- **Validation:** the server checks the YAML with the agent's own rules before saving.
- **Delivery:** agents fetch changes within about 10 seconds, keep them in their state folder (they survive restarts), and report the version they run. The host page shows "Agent up to date" or "Waiting for the agent".

## Troubleshooting

- **Agent not showing up:** `journalctl -u ulm-agent`. A "server rejected API key" message means the key is wrong or revoked; connection errors mean a network, firewall or TLS problem.
- **`install.sh` says the build has no agent binaries:** the server wasn't built with `make release`.
- **Certificates not issued:** both names must resolve to this server, and ports 80 and 443 must be reachable from the internet.
