# Billing with Stripe

Customers pay for plans (and self-hosted licences) with Stripe: Ulmetry sends them to Stripe's own payment page, Stripe tells Ulmetry when they paid, and usage is reported to Stripe once a day. Ulmetry never sees card numbers.

## 1. Set up Stripe

1. Create an account at stripe.com and stay in **test mode** while you try things.
2. **Developers → API keys:** copy the **Secret key** (`sk_test_…`).
3. **Developers → Webhooks → Add endpoint:**
   - URL: `https://app.example.com/api/v1/billing/webhook`
   - Events: `checkout.session.completed`, `customer.subscription.created`, `customer.subscription.updated`, `customer.subscription.deleted`, `invoice.paid`, `invoice.payment_failed`
   - Copy the **Signing secret** (`whsec_…`).
4. **Settings → Billing → Customer portal:** turn it on, so customers can change cards, download invoices and cancel.

## 2. Give the keys to Ulmetry

Keys go in the environment only (never on the command line, where other users could see them):

```bash /etc/ulmetry/server.env (Linux)
ULM_STRIPE_SECRET_KEY=sk_test_...
ULM_STRIPE_WEBHOOK_SECRET=whsec_...
```

```powershell Windows
[Environment]::SetEnvironmentVariable("ULM_STRIPE_SECRET_KEY", "sk_test_...", "Machine")
[Environment]::SetEnvironmentVariable("ULM_STRIPE_WEBHOOK_SECRET", "whsec_...", "Machine")
```

Restart the server. Its log then says `billing mode="stripe (test mode)"`.

## 3. Set prices

Under **Admin → Plans**, give a plan prices: a monthly fee, and optionally a price per host, per GB of logs and per million trace spans, each above an included amount. Saving creates the matching products and prices in Stripe.

## What customers see

Owners open **Settings → Billing**, choose a plan and pay on Stripe's page. When Stripe confirms, their organisation moves to the plan (and a trial ends).

![Settings → Billing: the current plan, this month's estimate and plans to choose](img/settings-billing.jpg)

- **Usage** (hosts, log GB, spans) is sent to Stripe once a day; Stripe adds it to the monthly invoice.
- **A failed payment** shows a warning in the customer's dashboard. If it is still unpaid after 7 days, the organisation is suspended until it pays.
- **Cancelling** (in the customer portal) moves the organisation back to the default plan.

## Going live

Repeat steps 1 and 2 in Stripe's **live mode** (`sk_live_…`, a new webhook and signing secret), restart, and save each paid plan once so its live prices are created.

## Trying it without Stripe

For testing, Ulmetry includes a fake Stripe (`make stripefake`, see [Commands](/docs/commands#development)). Its payment page has a **Pay (fake)** button and its portal can fail a payment or cancel.

![The fake Stripe payment page used for testing](img/stripe-checkout.jpg)
