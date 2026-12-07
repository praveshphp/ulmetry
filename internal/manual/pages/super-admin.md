# Super-admin guide

The super-admin runs the Ulmetry server. Only super-admins see **Admin** in the top menu. The login made by `ulm-server init` is one.

![Admin → Organisations: every organisation on the server](img/admin-orgs.jpg)

## Make another super-admin

Always have two, in case one forgets a password. Either tick **Super-admin** for a user under **Admin → Users**, or from the server's terminal:

```bash Linux server
sudo -u ulmetry ulm-server user create -data /var/lib/ulmetry -org 1 -email colleague@example.com -role owner -super-admin
```

```powershell Windows
C:\Ulmetry\ulm-server.exe user create -data C:\Ulmetry\data -org 1 -email colleague@example.com -role owner -super-admin
```

It prints a password for the new login (or add `-password '…'`). For an existing login it only adds the super-admin right.

## The Admin tabs

### Organisations

Every organisation with its plan, trial, members, hosts, owner and today's usage. Search by name. For each organisation you can:

- **Change the plan** (for example to a free "Complimentary" plan for a friend or partner).
- **+14 days**: extend a trial.
- **Suspend** with a reason the users see: they can still sign in and read, but no new data is accepted and settings are read-only. **Resume** undoes it.
- **Delete**: type the organisation's short name (slug) to confirm. This deletes its data for good.

### Plans

![Admin → Plans: limits, prices and retention per plan](img/admin-plans.jpg)

A plan sets limits (0 = unlimited) and, optionally, prices:

| Field | Meaning |
|---|---|
| Hosts | how many machines with the agent |
| Samples per second | metric volume (an agent sends about 10 per second) |
| Log bytes per day, Spans per day | log and trace volume per day |
| Checks, Minimum interval | uptime checks and how often they may run |
| Trial days | new organisations get a free trial this long |
| Metric / log / trace days | how long data is kept (0 = the server maximum) |
| Monthly fee, per host, per GB, per million spans | prices, when billing is set up ([Billing](/docs/billing-setup)) |

The **default** plan is used by organisations without a plan. **Make it a trial…** turns a free plan into a trial (60 days is suggested).

### Users

Every login on the server. You can make a user super-admin, mark their email as confirmed, turn off two-factor login (when they lost their phone), create a **password reset link** (valid one hour) or delete the login.

### Licence or Self-hosted

- On a **self-hosted** server: **Licence**, where you paste the server's licence key ([Self-hosted customer guide](/docs/self-hosted)).
- On a **hosted** server (`-saas`): **Self-hosted**, where you sell and manage licence keys for customers ([Licences for customers](/docs/licences-admin)).

### Probes

![Admin → Probes: uptime checks from other regions](img/admin-probes.jpg)

Uptime checks normally run from the server itself. A **probe** runs the same checks from another place (for example a small server in another country), so a site counts as down only when two places agree.

1. **Add a probe** with a region name such as `eu-west`. Copy the token (shown once).
2. On the probe machine (any small Linux server), with the `ulm-server` program:

   ```bash Linux (probe server)
   ULM_PROBE_TOKEN=ulmp_YOUR_TOKEN ulm-server probe -server https://app.example.com
   ```

   To keep it running, use a systemd unit ([Commands](/docs/commands#ulm-server-probe)).

### Legal

Privacy policy, terms of service and data processing agreement. Each starts from a template: fill in the parts in [square brackets], remove the line that says it is a draft, and **Publish**. Published documents appear at `/legal/privacy`, `/legal/terms` and `/legal/dpa`, and new users must accept the terms when they sign up.

![Admin → Legal: write and publish your documents](img/admin-legal.jpg)

### Launch

![Admin → Launch: server-wide settings](img/admin-launch.jpg)

- **Log scrubbing for new organisations:** remove email addresses, tokens, IP addresses or card numbers from logs before they are stored.
- **Trial upgrade offer:** a short text (for example a discount code) shown during trials.
- **User manual:** make this manual public at `/docs` (now only super-admins can read it).
- **Help for new sign-ups:** when on, owners of new sign-ups that have no server and no uptime check get a "connect your first server" email a day after signing up, and once more after four days. It needs email (SMTP). Sign-ups older than 8 days are never emailed. Off until you turn it on.

### Website

![Admin → Website: what the public website puts forward](img/admin-website.jpg)

What the public website shows first. Nothing is removed from the product: every page stays online and listed in the footer.

- **Who the home page speaks to:** everyone who runs servers, or agencies and freelancers who host client sites. Each has its own headline and text.
- **Home page headline** and the text under it: write your own, or leave them empty for the default.
- **Product pages:** which ones appear in the **Product** menu and on the home page, and in what order (↑ ↓, **Take out**, **Put back**).
- **Optional pages:** `/for-agencies`, and the comparison pages `/compare/datadog`, `/compare/new-relic` and `/compare/uptimerobot`. Read a comparison page before turning it on; other products change, and the page must stay true.
- **Public demo:** pick an organisation that visitors can look at without signing up, at `your-domain/demo`. Share that link in posts and messages. Visitors are signed in read-only for 2 hours. They can't change anything or see members, alert destinations, keys or billing, but they **do** see that organisation's hosts, logs, traces and checks. So make an organisation just for the demo and connect one of your own servers to it; never use a customer's. Choosing **No demo** (or another organisation) signs current demo visitors out.

Changes show on the website within 30 seconds.

> **Checking the demo:** open the `/demo` link in a private browser window. In a window where you are signed in, it keeps your own account and just opens your dashboard.

### Growth

![Admin → Growth: sign-ups by source](img/admin-growth.jpg)

Who signed up, where they came from, and what happened next:

| Column | Means |
|---|---|
| Came from | the `ref` or `utm_source` of the link they followed, for example `https://app.example.com/?ref=lowendtalk`; `direct` if none |
| Connected a server | at least one agent has sent data |
| Added an uptime check | at least one check |
| Still sending after 14 days | servers still sent data two weeks after sign-up (only sign-ups at least 14 days old count) |
| Paying | a hosted subscription or a paid self-hosted licence |

Use a different word for each place you post a link (`?ref=reddit`, `?ref=facebook`, `?ref=newsletter`): the table then shows which places bring customers who stay.

**Latest sign-ups** lists each new organisation with its owner's email address, servers, checks and when data last arrived. Someone with no servers after a day or two may be stuck: write to them.

Organisations that existing users create in the dashboard (for example an agency making one per client) are not sign-ups and are counted apart.

### Server

![Admin → Server: health, storage and backups](img/admin-server.jpg)

The version, memory, how much data arrives per second, storage per organisation, and **backups**: **Back up now** and download links.

## Everyday tasks

| Task | Where |
|---|---|
| A customer forgot their password and email isn't set up | **Admin → Users → Reset link**, send them the link |
| A customer lost their 2FA phone | **Admin → Users → Turn off 2FA** |
| Give an organisation more time | **Admin → Organisations → +14 days** |
| Stop an abusive organisation | **Admin → Organisations → Suspend** |
| See if the server is healthy | **Admin → Server** |
| Make a backup now | **Admin → Server → Back up now** |
| Watch the server's log | `sudo journalctl -u ulm-server -f` (Linux) |
