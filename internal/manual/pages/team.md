# Team and roles

Everyone in an organisation has a role. One login can be in several organisations, with a different role in each; switch between them with the organisation menu at the top right.

## What each role can do

| | Owner | Admin | Viewer |
|---|:-:|:-:|:-:|
| See hosts, logs, APM, traces, uptime, alerts, dashboards | yes | yes | yes |
| Add and change uptime checks, alert rules, channels, dashboards | yes | yes | – |
| Create API keys, change agent settings | yes | yes | – |
| Invite people, change roles (admins can't touch owners) | yes | yes | – |
| Organisation settings, require two-factor login | yes | – | – |
| Billing, self-hosted licence keys | yes | – | – |
| Delete the organisation | yes | – | – |

The **super-admin** is not a role in an organisation: it is the person who runs the whole server (see [Super-admin guide](/docs/super-admin)).

## Invite someone

1. **Settings → Members**.
2. Enter their email, pick a role, press **Invite**.

![Settings → Members: members, roles and invitations](img/settings-members.jpg)

With email set up, they get an invitation email (valid 7 days). Without email, Ulmetry shows you the invitation link to send them yourself. If they don't have an account yet, the link lets them create one; otherwise they join with their existing login.

## Change a role or remove someone

On **Settings → Members**, pick a new role in the member's row or press **Remove**. An organisation always keeps at least one owner.

## Leave an organisation

**Settings → Members**, then **Leave** in your own row. The last owner must make someone else an owner first.

## Require two-factor login

An owner can tick **Require two-factor login** under **Settings → Organisation**. Members without it then only see their account page until they set it up.

## Several organisations

Create more organisations (for clients or departments) under **Settings → Organisation → New organisation**, if the server allows it (open sign-up, or you are a super-admin). Switch between them with the organisation menu at the top. Each has its own data, members, keys and billing.
