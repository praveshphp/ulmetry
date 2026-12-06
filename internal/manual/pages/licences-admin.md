# Licences for customers

If you sell Ulmetry for self-hosting, every customer's server needs a licence key from your hosted server. This page is for you, the provider. Customers follow the [Self-hosted customer guide](/docs/self-hosted).

## How it works

- A licence key (`ULM1.…`) says how many hosts one server may watch, until when. It is signed with your private key and checked on the customer's server without internet.
- Each customer server **checks in** with your server once a day. It sends its server ID, licence, version, operating system and number of hosts and organisations (never host names or monitoring data). The answer brings renewals, new host counts or a withdrawal.
- Without a key a new server watches 1 host for 14 days. With an expired key it keeps working 14 more days. Data is never deleted, only new data stops.

## 1. Make your signing key (once)

On a safe computer with the `ulm-server` program:

```bash Linux / macOS
ulm-server license keygen
```

```powershell Windows
.\ulm-server.exe license keygen
```

Run it inside the Ulmetry source folder (it writes `deploy/license.pub` there); anywhere else, add `-pub license.pub`. It writes two files:

| File | Keep it | Used for |
|---|---|---|
| `license-signing.key` | **secret**, backed up in two safe places | the content goes into `ULM_LICENSE_SIGNING_KEY` on your hosted server |
| `deploy/license.pub` | in the source code (commit it) | `make release` builds it into every program you give out |

> Whoever has `license-signing.key` can make licence keys. Without it no key can ever be renewed. Never send it to anyone or commit it.

Then build the releases (`make release`, `make release-windows`) and set the key on your hosted server:

```bash /etc/ulmetry/server.env
ULM_LICENSE_SIGNING_KEY=the-content-of-license-signing.key
```

## 2. Set the offer

![Admin → Self-hosted: the offer, keys issued by hand, licences and servers](img/admin-selfhost.jpg)

Under **Admin → Self-hosted → Offer**:

- **Give free keys:** on or off. When off, no new free keys, and existing free keys stop renewing (those servers stop taking data about 7 weeks later).
- **Free hosts per key:** usually 1.
- **Price per host per month / per year:** what extra hosts cost (0 = not sold that way). Needs [Stripe](/docs/billing-setup).

## 3. What customers do

1. Sign up on your website and open **Settings → Self-hosted**.
2. Press **Get my free key**, or choose a number of hosts and pay.
3. Paste the key under **Admin → Licence** on their own server.

When they buy more hosts, their **same key** is upgraded; their server picks it up at the next check-in.

## Issue a key by hand

For customers paying by invoice, partners or your own servers: **Admin → Self-hosted → Issue a key by hand**. Enter the customer, number of hosts and last valid day. Nothing is charged. Give an organisation ID to show the key to that organisation's owners too.

For a server that is never online, make a key offline from the terminal (with your signing key in the environment):

```bash Linux
ULM_LICENSE_SIGNING_KEY="$(cat license-signing.key)" ulm-server license create -customer "Acme Ltd" -email it@acme.example -hosts 10 -expires 2027-12-31
```

```powershell Windows
$env:ULM_LICENSE_SIGNING_KEY = Get-Content .\license-signing.key
.\ulm-server.exe license create -customer "Acme Ltd" -email it@acme.example -hosts 10 -expires 2027-12-31
```

## Withdraw a key

**Admin → Self-hosted → Licences → Withdraw** (for example when a payment was reversed, or a key is shared). The customer's server stops taking data at its next check-in and shows your note. **Restore** undoes it.

## See who uses Ulmetry

The **Self-hosted servers** table lists every server that checked in: its licence, version, system, hosts, organisations, first and last check-in. A licence used by more than one server in a week is marked.
