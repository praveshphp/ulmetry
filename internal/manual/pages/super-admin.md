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
