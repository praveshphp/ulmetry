# API

The dashboard uses this API, so anything it does can be scripted.

**Conventions:**

- Requests and responses are JSON.
- Times are Unix seconds or RFC 3339 in query parameters, and RFC 3339 or Unix milliseconds in responses (as named).
- Errors look like `{"error": "message"}`, with 400 for bad input, 401 when not signed in, 403 for missing permission and 404 for unknown or other-organisation IDs.
- Every list and search is bounded by a time range and a limit.

**Authentication:**

- **Dashboard:** a session cookie from `POST /api/v1/auth/login` with `{"email", "password"}` (plus a second step with 2FA).
- **Scripts:** `Authorization: Bearer <read key>` works on every read (GET) endpoint below, for the key's organisation. Read keys can't change anything or use account endpoints. Create them under **Settings → API keys**.
- **Agents and OTLP:** `Authorization: Bearer <ingest key>`. Ingest keys are refused by the API.

The organisation always comes from the session (the one currently open) or the key, never from the request.

**Roles:**

- Every member can read.
- *Owners and admins* can change settings (marked ✎). A suspended organisation is read-only (`403` with `"code": "suspended"`).
- *Owners* manage the organisation itself (marked ◆).
- *Super-admins* manage the whole server (marked ★).

**Error codes** the dashboard reacts to: `unverified` (confirm the email first), `2fa_required` (the organisation requires 2FA and the user has none), `no_org` (no longer a member), `suspended`.

## Auth and account

| | |
|---|---|
| `GET /api/v1/auth/config` | `{signup, email}`: what the login page offers, no auth |
| `GET /demo` | the public demo (Admin → Website): signs the visitor in for 2 hours as a viewer of the demo organisation and redirects to `/`; a visitor signed in with their own account keeps it. Demo sessions may only `GET`, and get 403 `{code: "demo"}` on members, invites, alert channels, keys, billing and account endpoints. `auth/me` then has `demo: true` |
| `POST /api/v1/auth/login` | `{email, password}` → session cookie and the `me` object, or `{two_factor: true, ticket}` |
| `POST /api/v1/auth/2fa` | `{ticket, code}`: code from the app, or a recovery code → session cookie. 5 tries per ticket, valid 5 minutes |
| `POST /api/v1/auth/logout` | ends the session |
| `GET /api/v1/auth/me` | user (`role` in the open org, `super_admin`, `two_factor`), open `org`, all `orgs`, `quota`, `needs_2fa` |
| `POST /api/v1/auth/switch` | `{org_id}`: open another organisation the user belongs to |
| `POST /api/v1/auth/signup` | `{email, password, org_name, accept_terms, source?}` (sign-up `open` only; `accept_terms: true` is required once terms are published; `source` is the sign-up link's `ref`/`utm_source`, else the website's `ulm_src` cookie, else `direct`) → `{verify: true}` when an email was sent, else logged in |
| `POST /api/v1/auth/verify` | `{token}` from the emailed link |
| `POST /api/v1/auth/resend-verification`, `POST /api/v1/auth/forgot` | `{email}`; always `204` |
| `POST /api/v1/auth/reset` | `{token, password}`; ends every session of the user |
| `POST /api/v1/account/password` | `{current, new}` |
| `GET /api/v1/account/2fa` | `{enabled, recovery_codes_left}` |
| `POST /api/v1/account/2fa/setup` | `{password}` → `{secret, otpauth_url, qr}` (not active yet) |
| `POST /api/v1/account/2fa/enable` | `{code}` → `{recovery_codes}` (shown once) |
| `POST /api/v1/account/2fa/disable` | `{password, code}` |
| `POST /api/v1/account/2fa/recovery-codes` | `{password}` → a new set |
| `DELETE /api/v1/account` | `{password}`: delete your login, with the organisations where you are the only member (refused while one still has a subscription, or while you are the last owner of an organisation with other members) |
| `GET /api/v1/legal` | published legal documents and their latest versions, e.g. `{terms: 2, privacy: 1}`; no auth |
| `GET /api/v1/legal/{privacy|terms|dpa}` | `{kind, version, body (Markdown), published_at}`; no auth |
| `GET /api/v1/health` | liveness, no auth |

Rate limits (`429`): 10 password attempts per account (then one a minute) and 30 per IP address (then one every 10 seconds); sign-ups 5 per IP (then one every 10 minutes); verification and reset emails 5 per IP (then one every 5 minutes).

## Organisation, members and keys

| | |
|---|---|
| `POST /api/v1/orgs` | `{name}`: create an organisation you own and open it (sign-up `open`, or super-admins) |
| `GET /api/v1/org` | the open organisation: plan limits, `quota` (today's usage, `over`, `blocked`), last 30 days of `usage`, `scrub` flags, `retention` in days (`metrics_days`, `metrics_raw_days`, `logs_days`, `traces_days`) |
| `PUT /api/v1/org` ◆ | `{name?, require_2fa?, scrub?}` (requiring 2FA needs it on your own account; `scrub` flags: 1 emails, 2 IPs, 4 tokens and keys, 8 card numbers) |
| `DELETE /api/v1/org` ◆ | `{confirm: "<slug>", password}`: delete the open organisation and all its data (refused while it has a subscription) |
| `GET /api/v1/members` | members, and pending invitations for owners and admins |
| `PUT /api/v1/members/{user_id}` ✎ | `{role}`; only owners change owners or make owners; the last owner can't step down |
| `DELETE /api/v1/members/{user_id}` | remove a member (✎), or leave (yourself) |
| `POST /api/v1/invites` ✎ | `{email, role}` → `{invite, emailed}`; without email the invite carries the `link` |
| `DELETE /api/v1/invites/{id}` ✎ | withdraw |
| `GET /api/v1/invites/accept/{token}` | invitation details, no auth |
| `POST /api/v1/invites/accept/{token}` | `{password, accept_terms?}`: the existing account's password, or a new one to create the account (a new account must accept published terms) |
| `GET /api/v1/keys` ✎ | active keys (names, prefixes, last used; never the keys) |
| `POST /api/v1/keys` ✎ | `{name, kind: ingest\|read}` → includes `key`, shown once |
| `DELETE /api/v1/keys/{id}` ✎ | revoke (immediately) |

## Hosts and metrics

| | |
|---|---|
| `GET /api/v1/hosts` | hosts with live headline values |
| `GET /api/v1/hosts/{id}` | one host: filesystems, processes, containers, local checks, `agent_config` sync status |
| `DELETE /api/v1/hosts/{id}` (owners, admins) | remove a host: frees its place in the plan or licence host count; stored data stays until retention; a running agent comes back as a new host |
| `GET /api/v1/metrics/query_range?query=&start=&end=[&step=]` | PromQL subset (`rate`, `*_over_time`, `sum/avg/max/min/count by`, `histogram_quantile`, …); `$window` expands to the step. Ranges up to 400 days; the resolution (raw, 1 m, 1 h) is chosen automatically. Columnar result: `{start, end, step, series: [{labels, values}]}` |
| `GET /api/v1/metrics/names` | metric names seen in the last day |

## Logs

| | |
|---|---|
| `GET /api/v1/logs/search?start=&end=&q=&host=&service=&level=&limit=&cursor=` | newest first; `q` matches whole words and "quoted phrases"; up to 31 days |
| `GET /api/v1/logs/histogram?...&buckets=` | counts over time, same filters |
| `GET /api/v1/logs/labels` | services, sources, levels, hosts |
| `GET /api/v1/logs/tail?...` | live lines (Server-Sent Events) |

## APM and traces

| | |
|---|---|
| `GET /api/v1/apm/services?range=` | per service and source: rate, error rates, latency |
| `GET /api/v1/apm/endpoints?service=&range=[&source=]` | per route |
| `GET /api/v1/traces/search?start=&end=&service=&route=&errors=1&min_ms=&sort=slowest&limit=` | trace summaries |
| `GET /api/v1/traces/{id}` | every span of a trace |

## Uptime and status page

| | |
|---|---|
| `GET /api/v1/checks`, `GET /api/v1/checks/{id}` | checks with status and uptime; with probes in other regions, `regions`: the latest result per region |
| `POST /api/v1/checks` ✎, `PUT/DELETE /api/v1/checks/{id}` ✎ | manage checks |
| `POST /api/v1/checks/test` ✎ | run a check once without saving |
| `GET/PUT /api/v1/status-page` (PUT ✎) | public status page settings |
| `GET /api/v1/public/status/{slug}` | the public page's data, no auth |
| `PUT /api/v1/status-page/domain` ✎ | `{domain}`: the status page on your own name (empty removes it); returns the DNS records to add |
| `POST /api/v1/status-page/domain/verify` ✎ | checks DNS (CNAME to the status domain, or the TXT token) |

## Alerts

| | |
|---|---|
| `GET /api/v1/alerts/active`, `GET /api/v1/alerts/history?before=` | firing alerts, history |
| `GET/POST /api/v1/alerts/rules` (POST ✎), `PUT/DELETE /api/v1/alerts/rules/{id}` ✎ | rules |
| `GET/POST /api/v1/alerts/channels` (POST ✎), `PUT/DELETE …/{id}` ✎, `POST …/{id}/test` ✎ | notification channels (secrets are never returned) |
| `GET/POST /api/v1/alerts/silences` (POST ✎), `DELETE …/{id}` ✎ | silences |

## Dashboards

| | |
|---|---|
| `GET /api/v1/dashboards` | list |
| `GET /api/v1/dashboards/{id}` | `{id, name, spec}`; `spec` is the layout (also the export format) |
| `POST /api/v1/dashboards` ✎ | `{name, spec}`; spec: `{version: 1, panels: [{id, title, type: timeseries\|stat\|logs\|uptime, width: 3\|4\|6\|12, unit, queries: [{query, label}], logs: {text, service, level}}]}`; queries may use `$host` and `$window` |
| `PUT/DELETE /api/v1/dashboards/{id}` ✎ | update, delete |

## Agent config

| | |
|---|---|
| `GET /api/v1/agent-config[?host_id=]` | `{config: {org_yaml, host_yaml, version}, allowed_keys}` |
| `PUT /api/v1/agent-config[?host_id=]` ✎ | `{yaml}`, validated; empty removes it |

## Billing

| | |
|---|---|
| `GET /api/v1/billing` | current plan, status (`active`, `past_due`, `canceled`), plans to buy, this month's usage and `estimate` |
| `POST /api/v1/billing/checkout` (owners) | `{plan_id}` → `{url}` of Stripe Checkout |
| `POST /api/v1/billing/portal` (owners) | `{url}` of the Stripe customer portal (works while suspended for non-payment) |
| `POST /api/v1/billing/webhook` | Stripe events, checked by `Stripe-Signature`; no session |

## Self-hosted licences

On app.aivapour.com (the server has `ULM_LICENSE_SIGNING_KEY`; elsewhere these answer 404):

| | |
|---|---|
| `GET /api/v1/selfhost` (owners) | `{offer, licenses: [{…, key, installs, last_seen}], billing_enabled}` |
| `POST /api/v1/selfhost/free` (owners) | the organisation's licence, made free if it has none (emailed with SMTP); `409` while free keys are off |
| `POST /api/v1/selfhost/checkout` (owners) | `{hosts, interval: "month"\|"year"}` → `{url}` of Stripe Checkout (`hosts` includes the free ones) |
| `POST /api/v1/license/checkin` | a self-hosted server's daily report `{install_id, key?, version, os, hosts, orgs}` → `{status: ok\|trial\|revoked\|invalid\|unknown, key?, message?}` (`key` = a renewed key); no session, rate-limited per IP |
| `GET /api/v1/super/selfhost` ★ | `{offer, licenses, installs, billing_enabled}` |
| `PUT /api/v1/super/selfhost/offer` ★ | `{free_enabled, free_hosts, price_monthly, price_yearly, currency}` (cents per host) |
| `POST /api/v1/super/selfhost/licenses` ★ | `{customer, email?, hosts, expires: "YYYY-MM-DD", note?, org_id?}` → the licence with its `key` |
| `PATCH /api/v1/super/selfhost/licenses/{id}` ★ | `{hosts?, expires?, customer?, email?, note?, revoke?: true\|false}` |
| `GET /api/v1/super/selfhost/licenses/{id}/key` ★ | the licence with its `key` |

On a self-hosted server (★, 404 in SaaS mode):

| | |
|---|---|
| `GET /api/v1/super/license` | `{state: trial\|no_key\|active\|expiring\|grace\|expired\|revoked, notice, hosts_allowed, hosts_used, has_key, customer, kind, expires_at, trial_ends_at, install_id, last_checkin, message, server, release}` |
| `PUT /api/v1/super/license` | `{key}` (`""` removes it) → the status; a bad or foreign key is `400` |
| `POST /api/v1/super/license/checkin` | check in now → the status (`502` when the licence server can't be reached) |

`GET /api/v1/auth/me` also returns `licensing` (`guard`, `issuer` or nothing) and, for super-admins of a self-hosted server, `license_notice`.

## Super-admin (★)

| | |
|---|---|
| `GET /api/v1/super/orgs?q=&limit=` | every organisation with plan, trial, members, hosts, owner and today's usage |
| `PUT /api/v1/super/orgs/{id}` | `{plan_id?, trial_ends_at?, extend_trial_days?, suspend?, reason?}` (`plan_id` 0 = default plan) |
| `DELETE /api/v1/super/orgs/{id}` | `{confirm: "<slug>"}`: deletes the organisation and its data |
| `GET/POST /api/v1/super/plans`, `PUT/DELETE /api/v1/super/plans/{id}` | plans: `{name, max_hosts, samples_per_sec, log_bytes_per_day, spans_per_day, max_checks, min_check_seconds, trial_days, default, currency, price_monthly, price_per_host, included_hosts, price_per_log_gb, included_log_gb, price_per_million_spans, included_million_spans, metric_days, log_days, trace_days}` (prices in cents; 0 = unlimited / free; retention days 0 = the server maximum). Saving a paid plan creates its Stripe prices; a problem comes back as `warning`. A plan in use can't be deleted |
| `GET /api/v1/super/users?q=&limit=` | users |
| `PUT /api/v1/super/users/{id}` | `{super_admin?, verified?, disable_2fa?}` |
| `POST /api/v1/super/users/{id}/reset-link` | a one-hour password reset link |
| `DELETE /api/v1/super/users/{id}` | delete a login (not the only owner of an organisation with other members) |
| `POST /api/v1/super/plans/{id}/trial` | `{trial_days, notice_days, offer?}`: make a free plan a trial; orgs already on it (no trial, no subscription) get one ending after `notice_days` → `{orgs, trial_ends_at}` |
| `GET/PUT /api/v1/super/settings` | `{default_scrub, trial_offer, docs_public, onboarding_emails}`: scrub flags of new organisations, the offer shown during trials, whether the manual at `/docs` is public, and whether new sign-ups without data get "connect your first server" emails |
| `GET/PUT /api/v1/super/site` | Admin → Website: `{focus: "general"|"agencies", headline, subhead, products: [...], agencies, compare: [...], demo_org}`. `products` are the product pages in the menu, in order (`infrastructure`, `logs`, `apm`, `uptime`, `alerts`); `compare` the comparison pages online (`datadog`, `new-relic`, `uptimerobot`); `demo_org` 0 = no demo. Changing `demo_org` signs demo visitors out |
| `GET /api/v1/super/growth?days=90` | Admin → Growth: `{days, growth: {sources: [{source, signups, with_server, with_check, active_14d, eligible_14d, paying}], total, recent: [{org_id, name, owner, source, created_at, hosts, checks, last_data, paying, onboarding_emails}], other_orgs}}` |
| `GET/PUT /api/v1/super/legal/{kind}` | the latest version (or a starter template, `template: true`); `PUT {body}` publishes a new version (refused while the template's draft note is still in it) |
| `GET/POST /api/v1/super/probes`, `DELETE /api/v1/super/probes/{id}` | uptime probes in other regions: list (`online`, `last_seen`, `version`, this server's `region`); `POST {name}` → `{probe, token}` (token shown once) |
| `GET /api/v1/admin/server` | version, memory, ingest rates, storage per org, rollup progress, backup status |
| `GET /api/v1/admin/backups` | backup status and files |
| `POST /api/v1/admin/backups` | start a backup (202; poll the status) |
| `GET /api/v1/admin/backups/{name}` | download a backup |
| `GET /debug/pprof/…` | Go profiler |

## Ingest (ingest key)

| | |
|---|---|
| `POST /ingest/v1/metrics`, `POST /ingest/v1/logs` | agent batches: Protobuf, zstd, HTTP/2. Over a plan limit: `429` with `Ulm-Drop: 1` (drop, don't retry); suspended or trial over: `403` |
| `GET /ingest/v1/config?host_id=` | the host's remote agent config |
| `POST /v1/traces`, gRPC `TraceService/Export` | OTLP traces (also on ports 4318 / 4317) |
| `POST /v1/logs`, gRPC `LogsService/Export` | OTLP logs (protobuf or JSON): service.name, host.name, severity, attributes and the trace ID are kept |
| `GET /install.sh`, `GET /download/ulm-agent-linux-{amd64,arm64}` | agent installer (release builds), no auth |
| `GET /download/ulmetry-wordpress.zip` | the WordPress plugin, no auth |

## Probes (probe token)

Remote probes (`ulm-server probe`) send `Authorization: Bearer ulmp_…`.

| | |
|---|---|
| `GET /api/v1/probe/checks` | `{region, block_private, checks: [{id, kind, target, interval, timeout, method, expected_status, keyword, follow_redirects}]}`: every active check, nothing about its organisation |
| `POST /api/v1/probe/results` | `[{check_id, ok, duration_ms, error, status_code, tls_expiry}]` (up to 5000) → `{accepted}`; unknown checks are ignored |
