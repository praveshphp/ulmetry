# Launch kit: finding the first agencies

The links below use `https://app.aivapour.com`; on another domain, use your own address.

Ready-to-copy texts for getting Ulmetry's first users among agencies and freelancers who host client sites. Change the words in [brackets], then paste. Every link carries a `?ref=` word, so **Admin → Growth** shows which place brought sign-ups that stay.

Before posting anywhere, read that community's rules on self-promotion. Many allow it only in a weekly thread, only with a flair, or only from members who also take part in other discussions. Breaking the rules gets the post removed and the account banned, so it costs more than it brings.

## Before you start (once)

1. **Admin → Website:** choose "Agencies and freelancers", turn on `/for-agencies`, and read and turn on the comparison pages you're happy with.
2. **The demo:** create an organisation called "Demo", connect one of your own servers to it, add 2–3 uptime checks and a status page, then choose it under **Admin → Website → Public demo**. Open `https://app.aivapour.com/demo` in a private window to check it.
3. **Admin → Launch:** make the manual public, and turn on "connect your first server" emails.
4. **Admin → Plans:** create an "Agency" plan (for example 10 servers and 50 checks).

## Short messages to people you know

Use for agencies, freelancers and hosting people you already know (WhatsApp, LinkedIn, email). Personal messages work far better than posts.

> Hi [name], I've built a monitoring tool for people who host client sites on their own servers: uptime, SSL expiry, slow pages, PHP errors and server CPU/disk on one screen, with a status page per client. You can look around without signing up: https://app.aivapour.com/demo?ref=dm
>
> If you try it on one of your servers I'd give you [6 months free] in return for 15 minutes of honest feedback. Would you be up for that?

Follow-up a week later if they signed up but connected nothing (see **Admin → Growth → Latest sign-ups**):

> Hi [name], I saw you made an account, thanks! Did something get in the way of connecting a server? If you send me the error or a screenshot I'll fix it today.

## Forum post (LowEndTalk, hosting forums)

Title: **I built a small monitoring tool for people hosting client sites on their own VPS: feedback wanted**

> I run [my agency / servers for clients] and got tired of paying for an uptime service, a log tool and a server monitor separately, so I built Ulmetry.
>
> What it does:
> - Uptime checks from more than one region, SSL expiry warnings, and a status page per client on their own domain
> - Server CPU, memory, disk and Docker from a small agent (about 15 MB of memory)
> - Slow pages and errors from Nginx, Apache or OpenLiteSpeed access logs, no code changes
> - Logs from every server, searchable, live tail
> - Alerts to Telegram, Slack, Discord or email
> - Hosted, or self-hosted as one binary with storage built in
>
> Live demo, no sign-up: https://app.aivapour.com/demo?ref=let
> Comparison with UptimeRobot: https://app.aivapour.com/compare/uptimerobot?ref=let
>
> I'm looking for 10 people who run client sites to try it on a server or two. [Six months free] for anyone who gives feedback. What would you need to see before you'd switch from what you use now?

(Use `?ref=cyberpanel`, `?ref=ols` and so on for other forums.)

## Reddit (r/webhosting, r/Wordpress, r/selfhosted: check each one's rules first)

Title: **Monitoring for people who host client WordPress sites on their own servers: looking for feedback**

> I host [N] client WordPress sites on a few VPSs and built a tool that puts uptime, SSL expiry, slow pages (from the web server's access logs), PHP errors and server health on one screen, with a status page per client.
>
> Demo without sign-up: https://app.aivapour.com/demo?ref=reddit
>
> It's free to try. Honest question for people who run sites for clients: what do you use today, and what's the most annoying part?

On r/selfhosted, people expect open-source tools. Say clearly that Ulmetry is free for one host when self-hosted but not open source, and don't argue if someone prefers open source.

## Facebook and LinkedIn groups (WordPress, agencies)

> For anyone who hosts client sites themselves: I made a tool that tells you a client site is down, slow or about to lose its SSL certificate before the client calls, and shows why (server CPU/disk, error logs, slow pages) on the same screen. Each client can get a status page on their own domain.
>
> Look around without signing up: https://app.aivapour.com/demo?ref=facebook
>
> Happy to give a few agencies [6 months free] for feedback. Comment or message me.

## Two-minute video script

Record your screen (Windows: Win+Alt+R; OBS works too). Talk slowly, and show; don't explain.

1. **(0:00)** "If you host client sites, this is what Ulmetry shows you." Show the Hosts page of the demo.
2. **(0:15)** "Installing on a server is one command." Paste the install command on a real server; the server appears.
3. **(0:40)** "Log files are set here, once for every server." Show **Setup → Server agent** with the Nginx or Apache access log in the agent settings; agents pick up the change without a restart.
4. **(1:00)** "Slow pages, straight from the access log." Open APM.
5. **(1:15)** "Uptime checks with SSL expiry." Add a check for a client site.
6. **(1:35)** "And a status page your client can see on their own domain." Open the status page.
7. **(1:50)** "Try the demo at app.aivapour.com/demo." End.

Upload it to YouTube (unlisted is fine) and put the link in posts and on the website.

## Weekly routine (30 minutes)

1. Open **Admin → Growth**. Write to every new sign-up with no servers after two days (template above).
2. Note which `ref` brought sign-ups that **connected a server**, not just signed up. Post there again; stop posting where nobody connects.
3. Ask each active user one question: "What would make you pay for this?" Write the answers down; they decide milestone 12.

## What success looks like after 8 weeks

20 sign-ups, 10 with a server connected, 5 still sending after 14 days, 2 paying. If you're far below that, the Growth tab shows where people stop, and **Admin → Website** can point the website at another group without any code change.
