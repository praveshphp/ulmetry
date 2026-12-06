# Concepts and words

A few words come up everywhere in Ulmetry. Read this page once and the rest of the manual is easy.

## Server, agent, host

- **The server** (`ulm-server`) is the Ulmetry program you install once. It shows the dashboard in the browser and stores all data.
- **The agent** (`ulm-agent`) is a small program (about 15 MB of memory) you install on each Linux machine you want to watch.
- **A host** is a machine with the agent on it. "3 hosts" means 3 watched servers.

## Organisations, users and roles

- **An organisation** is a company or team inside Ulmetry. All data belongs to one organisation, and organisations never see each other's data.
- **A user** is a login (email and password). One user can belong to several organisations, with a different role in each.
- **Roles** inside an organisation:

| Role | Can do |
|---|---|
| **Owner** | everything, including members, billing, licence keys and deleting the organisation |
| **Admin** | change checks, alerts, dashboards, API keys and agent settings |
| **Viewer** | look at everything, change nothing |

- **The super-admin** is above all organisations: the person who runs the Ulmetry server. Only super-admins see the **Admin** menu. The login made during installation is a super-admin.

## Keys

| Key | Starts with | Used for |
|---|---|---|
| **Ingest key** | `ulm_` | agents, apps and the WordPress plugin send data with it |
| **Read key** | `ulm_` | scripts read data through the API (for example Grafana) |
| **Licence key** | `ULM1.` | a self-hosted Ulmetry server needs one ([details](/docs/self-hosted)) |
| **Probe token** | `ulmp_` | an uptime probe in another region ([details](/docs/super-admin#probes)) |

Keys are shown **once** when created. Copy them somewhere safe.

## Two ways to use Ulmetry

| | Hosted | Self-hosted |
|---|---|---|
| Who runs the server | the Ulmetry provider (for example you, at `app.example.com`) | the customer, on their own machine |
| How the customer pays | a plan under **Settings → Billing** | a licence key per number of hosts |
| Where data lives | on the provider's server | on the customer's server only |
| Server started with | `-saas` | normal mode |

If you run Ulmetry only for yourself, you are simply a self-hosted user with one server.

## Plans, trials and limits

On a hosted server, every organisation is on a **plan**. A plan can limit the number of hosts, log volume, traces, uptime checks and how long data is kept. A plan can start with a **free trial** (for example 60 days). Data over a limit is dropped and the dashboard says so. The super-admin edits plans under **Admin → Plans**.

## Addresses (ports)

| Address | Used by |
|---|---|
| `https://app.example.com` (port 443, or 8080 without HTTPS) | the dashboard, the API, agents and apps |
| port 4317 | OpenTelemetry over gRPC (optional; also on the main port) |
| port 4318 | OpenTelemetry over HTTP (optional; also on the main port) |
| `https://ingest.example.com` (optional) | a separate name only for data, in SaaS setups |
| `https://status.example.com` (optional) | public status pages |
