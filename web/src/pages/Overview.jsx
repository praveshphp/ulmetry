// Overview: one tile per host with CPU / RAM / disk meters, refreshed every
// 10 s. Tile values come from the server's in-memory host registry, so this
// page never queries the TSDB.
import { useEffect, useState } from 'preact/hooks';
import { api } from '../api.js';
import { fmtAgo, fmtBytes, fmtNumber, fmtPercent, utilStatus } from '../format.js';
import { Link } from '../router.jsx';
import { useActiveAlerts } from './Alerts.jsx';

const rank = { unknown: 0, good: 1, warning: 2, critical: 3 };

// hostStatus is the worst of CPU / RAM / disk, or offline.
export function hostStatus(h) {
  if (!h.online) return { key: 'offline', label: 'Offline' };
  let worst = { key: 'good', label: 'Healthy' };
  for (const v of [h.cpu_percent, h.mem_percent, h.disk_percent]) {
    const s = utilStatus(v);
    if (rank[s.key] > rank[worst.key]) worst = { key: s.key, label: s.key === 'critical' ? 'Critical' : 'Warning' };
  }
  return worst;
}

export function Overview({ onUnauthorized }) {
  const [hosts, setHosts] = useState(null);
  const [error, setError] = useState(null);

  useEffect(() => {
    let timer;
    const load = () =>
      api.hosts()
        .then((r) => { setHosts(r.hosts); setError(null); })
        .catch((e) => (e.name === 'UnauthorizedError' || e.message === 'not logged in' ? onUnauthorized() : setError(e.message)))
        .finally(() => { timer = setTimeout(load, 10000); });
    load();
    return () => clearTimeout(timer);
  }, []);

  if (error && !hosts) return <div class="card empty">Couldn’t load hosts: {error}</div>;
  if (!hosts) return <div class="muted">Loading…</div>;

  const online = hosts.filter((h) => h.online).length;
  const counts = { critical: 0, warning: 0 };
  hosts.forEach((h) => { const s = hostStatus(h).key; if (s in counts) counts[s]++; });

  return (
    <>
      <FiringStrip />
      <div class="page-head">
        <h1>Hosts</h1>
        {error && <span class="error">Refresh failed: {error}</span>}
      </div>
      <div class="summary">
        <Stat value={hosts.length} label="Hosts" />
        <Stat value={online} label="Online" />
        <Stat value={hosts.length - online} label="Offline" />
        <Stat value={counts.warning + counts.critical} label="Need attention" />
        <UptimeStat />
      </div>
      {hosts.length === 0 ? <NoHosts /> : (
        <div class="tiles">{hosts.map((h) => <HostTile key={h.id} h={h} />)}</div>
      )}
    </>
  );
}

function Stat({ value, label }) {
  return <div class="card stat"><div class="value num">{value}</div><div class="label">{label}</div></div>;
}

function HostTile({ h }) {
  const st = hostStatus(h);
  return (
    <Link href={`/hosts/${h.id}`} class={`card tile ${st.key}`}>
      <div class="tile-head">
        <span class="name" title={h.hostname}>{h.hostname}</span>
        <span class={`status ${st.key}`}><span class="dot" />{st.label}</span>
      </div>
      <Meter label="CPU" value={h.cpu_percent} />
      <Meter label="RAM" value={h.mem_percent} />
      <Meter label="Disk" value={h.disk_percent} />
      <div class="meta">
        {h.online
          ? <>Load {fmtNumber(h.load1)} · {h.cpu_cores} cores · {fmtBytes(h.mem_total_bytes, 0)} RAM</>
          : <>Last seen {fmtAgo(h.last_seen_at)}</>}
      </div>
    </Link>
  );
}

// Meter: a value bar coloured by status. The number is always shown, so
// the colour is never the only signal.
function Meter({ label, value }) {
  const st = utilStatus(value);
  const width = value == null ? 0 : Math.max(0, Math.min(100, value));
  return (
    <div class="meter" aria-label={`${label} ${fmtPercent(value)} (${st.label})`}>
      <span class="label">{label}</span>
      <span class="track"><span class={`fill ${st.key}`} style={{ width: `${width}%`, display: 'block' }} /></span>
      <span class="val">{fmtPercent(value)}</span>
    </div>
  );
}

// NoHosts: an org without servers may still monitor websites (uptime
// only) or apps (traces, WordPress). Their home is then that page instead
// of an empty host list; with nothing at all, onboarding.
function NoHosts() {
  const [state, setState] = useState('checking');
  useEffect(() => {
    let live = true;
    (async () => {
      try {
        const [c, s] = await Promise.all([api.checks(), api.apmServices('24h')]);
        if (!live) return;
        if (c.checks.length > 0 && !s.services?.length) { history.replaceState(null, '', '/uptime'); dispatchEvent(new Event('navigate')); return; }
        if (s.services?.length > 0 && !c.checks.length) { history.replaceState(null, '', '/apm'); dispatchEvent(new Event('navigate')); return; }
        setState(c.checks.length || s.services?.length ? 'some' : 'empty');
      } catch {
        if (live) setState('empty');
      }
    })();
    return () => { live = false; };
  }, []);
  if (state === 'checking') return null;
  if (state === 'empty') {
    return (
      <div class="card empty help">
        <p><b>Nothing is being monitored yet.</b></p>
        <p class="muted">Servers, apps, a WordPress site or just a website: pick one and follow three short steps.</p>
        <p><Link class="btn primary" href="/welcome">Get started</Link></p>
      </div>
    );
  }
  return (
    <div class="card empty help">
      <p><b>No hosts are reporting yet.</b></p>
      <p class="muted">Create an ingest key under <Link href="/settings/keys">Settings → API keys</Link>, then follow <Link href="/setup">Setup</Link> to install the agent (one line on Linux) or send traces with OpenTelemetry.</p>
      <p class="muted">For local development: <code>make run-agent</code></p>
    </div>
  );
}

// FiringStrip lists firing alerts above the hosts (hidden when all clear).
function FiringStrip() {
  const alerts = useActiveAlerts(15000);
  const firing = (alerts || []).filter((a) => a.state === 'firing');
  if (firing.length === 0) return null;
  return (
    <Link href="/alerts" class="card firing-strip" aria-label={`${firing.length} alerts firing`}>
      <b>{firing.length} alert{firing.length > 1 ? 's' : ''} firing</b>
      <ul>
        {firing.slice(0, 4).map((a) => (
          <li><span class={`status ${a.severity === 'critical' ? 'critical' : 'warning'}`}><span class="dot" />{a.rule}</span> <span class="muted">{a.summary}</span></li>
        ))}
        {firing.length > 4 && <li class="muted">and {firing.length - 4} more…</li>}
      </ul>
    </Link>
  );
}

// UptimeStat summarises uptime checks (hidden when there are none).
function UptimeStat() {
  const [checks, setChecks] = useState(null);
  useEffect(() => {
    let timer;
    const load = () => api.checks().then((r) => setChecks(r.checks)).catch(() => {}).finally(() => { timer = setTimeout(load, 15000); });
    load();
    return () => clearTimeout(timer);
  }, []);
  if (!checks || checks.length === 0) return null;
  const down = checks.filter((c) => c.status === 'down').length;
  return (
    <Link href="/uptime" class="card stat">
      <div class="value num">{checks.length - down}/{checks.length}</div>
      <div class="label">{down ? <span class="text-critical">{down} check{down > 1 ? 's' : ''} down</span> : 'Checks up'}</div>
    </Link>
  );
}
