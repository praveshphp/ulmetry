# Self-hosted customer guide

You run Ulmetry on your own server: your data never leaves it. You need a **licence key**: free for 1 host, paid for more.

## The steps

1. **Install the server** on your machine: [Linux](/docs/install-linux), [Windows](/docs/install-windows) or [Docker](/docs/install-docker). You are its super-admin.
2. **Get a licence key** from the provider's website.
3. **Paste the key** into your server.
4. **Install the agent** on the machines to watch ([Install the agent](/docs/agents)).

## Without a key: 14 days, 1 host

A new server works without a key for 14 days with 1 host. Super-admins see a yellow notice on every page with the days left. After 14 days without a key, no new data is accepted until you add one.

![Admin → Licence on a new server: the 14-day trial](img/self-licence-trial.jpg)

## Get your key

1. On the provider's website (for example `https://app.example.com`), create an account and sign in.
2. Open **Settings → Self-hosted**.
3. Press **Get my free key** (1 host), or choose how many hosts you need and **Continue to payment**, monthly or yearly.
4. Press **Copy** next to the key.

![Settings → Self-hosted on the provider's website: your key, and buying more hosts](img/settings-selfhost.jpg)

The key is also emailed to you if the provider has email set up.

## Paste the key

On **your** server, sign in as super-admin and open **Admin → Licence**. Paste the key into the box and press **Save key**.

![Admin → Licence with an active key](img/self-licence-active.jpg)

The page shows:

| Line | Meaning |
|---|---|
| Hosts | how many hosts you have, and how many the key allows |
| Licensed to, Kind, Valid until | what the key says |
| Last check-in | when your server last talked to the provider, and any message |
| Server ID | your server's random ID, if the provider asks for it |

## The daily check-in

Once a day your server tells the provider its server ID, licence, version, operating system and how many hosts and organisations it has. **Never** host names, metrics, logs or traces. The answer brings:

- **Renewals:** the key's date moves forward by itself; you paste a key only once.
- **More hosts:** buy more on the website and your server gets them at the next check-in (or press **Check in now**).
- **A withdrawal:** if the provider withdraws the key, data stops (with their reason shown).

Your server needs outbound HTTPS to the provider once a day. If it can't reach them, it keeps working until the key expires, plus 14 days.

## More hosts than the key allows

The oldest hosts keep working; the newest are refused, and their agents log why. A notice says how many hosts are over. Buy more hosts, or remove hosts you no longer need (open the host and press **Remove host** at the bottom).

## When a key runs out

| When | What happens |
|---|---|
| 14 days before expiry | notice: the key expires soon |
| After expiry | still works for 14 more days, with a notice |
| 14 days after expiry | new data stops; everything already stored stays readable |

Usually renewals arrive automatically and you never see this. Check **Admin → Licence → Last check-in** if a notice appears.

## One key, one server

A key covers every organisation on **one** server. For a second server (for example staging), get a second key (ask the provider, or use a second account).
