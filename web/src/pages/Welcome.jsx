// Welcome: the first page after sign-up. "What do you want to monitor?"
// leads to short steps for each kind of setup, with an ingest key made on
// the spot, and notices when the first data arrives.
import { useEffect, useState } from 'preact/hooks';
import { api } from '../api.js';
import { Link, navigate } from '../router.jsx';

const CHOICES = [
  ['agent', 'Servers', 'CPU, memory, disks, logs, containers and access-log APM from a Linux server or VPS.'],
  ['apps', 'Apps', 'Request rates, errors, latency and traces from your code with OpenTelemetry (PHP, Python, Node, Go…).'],
  ['wordpress', 'A WordPress site', 'Page timings and PHP errors, even on shared hosting. Install a plugin, paste a key.'],
  ['website', 'Just a website', 'Uptime and response time checks from this server, alerts when it is down, a public status page.'],
];

function Code({ children }) {
  const [copied, setCopied] = useState(false);
  const copy = () => navigator.clipboard?.writeText(children).then(() => { setCopied(true); setTimeout(() => setCopied(false), 1500); });
  return <div class="code"><button type="button" class="btn ghost copy" onClick={copy}>{copied ? 'Copied' : 'Copy'}</button><pre>{children}</pre></div>;
}

export function Welcome({ me }) {
  const [choice, setChoice] = useState(null);
  const canWrite = me.user.role === 'owner' || me.user.role === 'admin';
  return (
    <>
      <div class="page-head"><h1>Welcome{me.org ? ` to ${me.org.name}` : ''}</h1></div>
      <p class="lead">What do you want to monitor first? You can add the others later from <Link href="/setup">Setup</Link>.</p>
      <div class="choice-grid" role="list">
        {CHOICES.map(([key, title, text]) => (
          <button role="listitem" class={`card choice ${choice === key ? 'on' : ''}`} aria-pressed={choice === key} onClick={() => setChoice(key)}>
            <b>{title}</b>
            <span class="muted small">{text}</span>
          </button>
        ))}
      </div>
      {choice && !canWrite && <div class="callout warning">Your role can view but not set things up: ask an owner or admin of {me.org?.name}.</div>}
      {choice && canWrite && (choice === 'website' ? <WebsiteSteps /> : <KeySteps kind={choice} me={me} />)}
      <p class="muted small"><a href="/" onClick={(e) => { e.preventDefault(); navigate('/'); }}>Skip for now</a></p>
    </>
  );
}

// KeySteps: make an ingest key, then show the instructions with it filled in.
function KeySteps({ kind, me }) {
  const [key, setKey] = useState(null);
  const [error, setError] = useState(null);
  const [arrived, setArrived] = useState(false);
  const ingest = me.ingest_url ? new URL(me.ingest_url) : location;
  const origin = ingest.origin;
  const label = { agent: 'servers', apps: 'apps', wordpress: 'WordPress' }[kind];

  // Watch for the first data: a host for the agent, a service for the rest.
  useEffect(() => {
    if (!key) return;
    let stop = false;
    const poll = async () => {
      try {
        const found = kind === 'agent' ? (await api.hosts()).hosts.length > 0 : (await api.apmServices('15m')).services?.length > 0;
        if (found) { setArrived(true); return; }
      } catch { /* keep polling */ }
      if (!stop) setTimeout(poll, 5000);
    };
    poll();
    return () => { stop = true; };
  }, [key]);

  const create = async () => {
    setError(null);
    try {
      setKey((await api.createKey(`${label} (setup)`, 'ingest')).key);
    } catch (e) {
      setError(e.message);
    }
  };
  const k = key || 'ulm_YOUR_KEY';
  return (
    <div class="card editor guide">
      <h2>1. An ingest key</h2>
      {key ? <><p>Your new key (shown once; it's also listed under <Link href="/settings/keys">Settings → API keys</Link>):</p><Code>{key}</Code></>
        : <button class="btn primary" onClick={create}>Create my key</button>}
      {error && <div class="error" role="alert">{error}</div>}

      {kind === 'agent' && <>
        <h2>2. Install the agent</h2>
        <p>On each Linux server (Ubuntu, Debian, RHEL, Alpine; amd64 or arm64), as root:</p>
        <Code>{`curl -sSL ${origin}/install.sh | sudo sh -s ${k}`}</Code>
        <p class="muted small">It installs a small systemd service (about 15 MB of memory). Log files, Docker and checks are set under <Link href="/setup">Setup → Server agent</Link>.</p>
      </>}
      {kind === 'apps' && <>
        <h2>2. Point OpenTelemetry at Ulmetry</h2>
        <p>Set these environment variables for your app (they work with every OpenTelemetry SDK):</p>
        <Code>{`OTEL_SERVICE_NAME=my-app
OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
OTEL_EXPORTER_OTLP_ENDPOINT=${origin}
OTEL_EXPORTER_OTLP_HEADERS=authorization=Bearer ${k}`}</Code>
        <p class="muted small">Traces and logs both work. Language guides (PHP, CakePHP, Python, Laravel) are under <Link href="/setup">Setup</Link>.</p>
      </>}
      {kind === 'wordpress' && <>
        <h2>2. Install the plugin</h2>
        <p><a class="btn" href="/download/ulmetry-wordpress.zip" download>Download the Ulmetry plugin (.zip)</a></p>
        <p>In WordPress: <b>Plugins → Add New → Upload Plugin</b>, choose the zip, then <b>Activate</b>. Under <b>Settings → Ulmetry</b>, enter:</p>
        <Code>{`Ingest URL: ${origin}
Ingest key: ${k}`}</Code>
        <p class="muted small">Works on PHP 7.4 and newer, including shared hosting. It sends in the background, so visitors never wait for it.</p>
      </>}

      <h2>3. Data arrives</h2>
      {!key ? <p class="muted">Create the key first.</p>
        : arrived ? <p><span class="status good"><span class="dot" />Receiving data.</span> <Link href={kind === 'agent' ? '/' : '/apm'}>Open {kind === 'agent' ? 'Hosts' : 'APM'} →</Link></p>
          : <p class="muted"><span class="live-dot" /> Waiting for the first data… (this page updates by itself)</p>}
    </div>
  );
}

// WebsiteSteps: one form makes an HTTP check, public on the status page.
function WebsiteSteps() {
  const [url, setUrl] = useState('https://');
  const [created, setCreated] = useState(null);
  const [error, setError] = useState(null);
  const create = async (e) => {
    e.preventDefault();
    setError(null);
    try {
      const u = new URL(url);
      setCreated(await api.createCheck({ name: u.hostname, kind: 'http', target: u.href, interval_seconds: 60, timeout_seconds: 10, http_method: 'GET', expected_status: '200-399', follow_redirects: true, failures_to_alert: 2, public: true, enabled: true }));
    } catch (err) {
      setError(err instanceof TypeError ? 'Enter a full address, such as https://example.com' : err.message);
    }
  };
  return (
    <div class="card editor guide">
      <h2>Which site?</h2>
      {created ? (
        <>
          <p><span class="status good"><span class="dot" />Checking {created.name} every minute.</span></p>
          <p>Next: get alerts by email, Telegram or Slack under <Link href="/alerts">Alerts</Link>, and switch on your public status page under <Link href="/uptime">Uptime</Link> (you can put it on your own domain, like status.example.com).</p>
          <p><Link href={`/uptime/${created.id}`}>See the check →</Link></p>
        </>
      ) : (
        <form class="inline-form" onSubmit={create}>
          <input class="input" type="url" required value={url} onInput={(e) => setUrl(e.target.value)} aria-label="Website address" autofocus />
          <button class="btn primary" type="submit">Start checking</button>
        </form>
      )}
      {error && <div class="error" role="alert">{error}</div>}
    </div>
  );
}
