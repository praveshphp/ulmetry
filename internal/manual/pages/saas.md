# Running it as a service for customers

This page is for the owner who sells Ulmetry on their own domain: customers sign up on your website, pay for a plan, and you run everything. This is called **SaaS mode** (`-saas`).

![Your public website at /, with pricing taken from your plans](img/site-home.jpg)

## What SaaS mode changes

- **Open sign-up:** anyone can create an account and gets their own organisation.
- **Public website** at `/` for visitors: home, pricing, product pages ([see below](#your-website)).
- **Safety:** uptime checks may not target private addresses (so customers can't probe your network), and the shortest check interval is 30 seconds.
- **Plans:** two editable plans are created on first start, **Free** and **Paid**.
- **Licence keys:** the server can sell licence keys to self-hosted customers. SaaS mode needs your **licence signing key** ([Licences for customers](/docs/licences-admin)).

## Names (DNS)

Use three names pointing to the same server (DNS A records):

| Name | Example | Used for |
|---|---|---|
| App | `app.example.com` | website, dashboard, sign-up, API |
| Ingest | `ingest.example.com` | agents and apps send data here |
| Status | `status.example.com` | public status pages of customers |

A separate ingest name lets you move data intake to another machine later without changing every customer's agents.

## Settings

On Linux, in `/etc/ulmetry/server.env`:

```bash /etc/ulmetry/server.env
ULM_SAAS=1
ULM_APP_DOMAIN=app.example.com
ULM_INGEST_DOMAIN=ingest.example.com
ULM_STATUS_DOMAIN=status.example.com
ULM_TLS_EMAIL=you@example.com
ULM_BACKUP_DIR=/var/backups/ulmetry

# Email (needed: sign-up confirmations, resets, invitations, alerts)
ULM_SMTP_HOST=smtp.example.com
ULM_SMTP_PORT=587
ULM_SMTP_USER=noreply@example.com
ULM_SMTP_PASS=the-smtp-password
ULM_SMTP_FROM=noreply@example.com

# Licence signing key (from `ulm-server license keygen`, see Licences for customers)
ULM_LICENSE_SIGNING_KEY=the-private-key

# Payments (see Billing with Stripe)
ULM_STRIPE_SECRET_KEY=sk_live_...
ULM_STRIPE_WEBHOOK_SECRET=whsec_...
```

All three names get HTTPS certificates automatically. Restart after any change:

```bash Linux server
sudo chmod 600 /etc/ulmetry/server.env
sudo systemctl restart ulm-server
sudo journalctl -u ulm-server -n 30
```

On Windows, set the same names as machine environment variables ([Install on Windows](/docs/install-windows#5-settings)), then restart the scheduled task.

> Without `ULM_LICENSE_SIGNING_KEY` (or with the wrong one) the server refuses to start in SaaS mode and says why in the log.

## Your website

Visitors who are not signed in see your website at `/`; signed-in users go straight to their dashboard.

| Page | Shows |
|---|---|
| `/` | home page |
| `/pricing` | your plans and self-hosted prices, live from Admin |
| `/product/infrastructure`, `/product/logs`, `/product/apm`, `/product/uptime`, `/product/alerts` | product pages |
| `/self-hosted`, `/integrations` | self-hosting and integrations |
| `/for-agencies` | for agencies and web hosts (off until turned on in **Admin → Website**) |
| `/compare/datadog`, `/compare/new-relic`, `/compare/uptimerobot` | comparison pages (off until turned on in **Admin → Website**) |
| `/demo` | signs visitors in read-only to your demo organisation (set it up in **Admin → Website**) |

What the home page says, which product pages the menu shows and the optional pages are all set under [Admin → Website](/docs/super-admin#website). Where sign-ups come from is under [Admin → Growth](/docs/super-admin#growth).

![The pricing page: prices come from Admin → Plans and Admin → Self-hosted](img/site-pricing.jpg)

Change a price under **Admin → Plans** and the pricing page shows it within 30 seconds. To turn the website off: `ULM_SITE=off`.

## Before you open the doors

1. **Plans:** check **Free** and **Paid** under **Admin → Plans**. For a free trial instead of a free plan, press **Make it a trial…** on Free and enter 60 days.
2. **Billing:** set up Stripe ([Billing with Stripe](/docs/billing-setup)) and set the Paid plan's prices.
3. **Legal:** publish privacy policy, terms and DPA under **Admin → Legal**.
4. **Email:** send yourself a password reset to test SMTP.
5. **Your own organisation:** move it to a plan without limits (**Admin → Organisations**), or it is limited like a Free customer.
6. **Probes:** add one or two probes in other regions (**Admin → Probes**).
7. **Self-hosted licences:** set free keys and prices (**Admin → Self-hosted**).
8. **Manual:** make `/docs` public when you are ready (**Admin → Launch**).
9. **Website and demo:** choose who the home page speaks to, and set up a demo organisation with one of your own servers (**Admin → Website**).
10. **Help for new sign-ups:** turn on the "connect your first server" emails (**Admin → Launch**).

## Making one customer free

Create a plan with no price and no trial days (for example "Complimentary", with the limits you want), then move their organisation to it under **Admin → Organisations**.

## What customers see

Customers follow the [Hosted customer guide](/docs/hosted). Point them to it once you make the manual public.
