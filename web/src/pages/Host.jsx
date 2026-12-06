// Host detail: facts, a time-range picker, metric charts, filesystems and
// top processes.
import { AgentConfig } from '../components/AgentConfig.jsx';
import { useEffect, useMemo, useState } from 'preact/hooks';
import { api } from '../api.js';
import { Chart } from '../components/Chart.jsx';
import { LogList } from '../components/LogList.jsx';
import { fmtAgo, fmtBytes, fmtDuration, fmtMs, fmtPercent } from '../format.js';
import { Badge } from '../components/Form.jsx';
import { Link, navigate } from '../router.jsx';
import { hostStatus } from './Overview.jsx';

const RANGES = [
  { key: '15m', seconds: 15 * 60 },
  { key: '1h', seconds: 3600 },
  { key: '6h', seconds: 6 * 3600 },
  { key: '24h', seconds: 24 * 3600 },
  { key: '7d', seconds: 7 * 86400 },
  { key: '30d', seconds: 30 * 86400 },
  { key: '90d', seconds: 90 * 86400 },
];

// Fixed colour per CPU mode / direction: colour follows the entity.
const cpuModeColor = { user: '--series-1', system: '--series-2', iowait: '--series-3', steal: '--series-4' };
const directionColor = { read: '--series-1', receive: '--series-1', write: '--series-2', transmit: '--series-2' };
const loadColor = { '1 min': '--series-1', '5 min': '--series-2', '15 min': '--series-3' };

export function Host({ id, theme, onUnauthorized }) {
  const [host, setHost] = useState(null);
  const [error, setError] = useState(null);
  const [rangeKey, setRangeKey] = useState(() => localStorage.getItem('ulm.range') || '1h');
  const [tick, setTick] = useState(0);

  // Host facts, processes and filesystems: refresh every 10 s.
  useEffect(() => {
    let timer;
    const load = () =>
      api.host(id)
        .then((h) => { setHost(h); setError(null); })
        .catch((e) => (e.message === 'not logged in' ? onUnauthorized() : setError(e.message)))
        .finally(() => { timer = setTimeout(load, 10000); });
    load();
    return () => clearTimeout(timer);
  }, [id]);

  // Charts refetch every 15 s (the server caches identical queries for 10 s).
  useEffect(() => {
    const t = setInterval(() => setTick((n) => n + 1), 15000);
    return () => clearInterval(t);
  }, []);

  const range = useMemo(() => {
    const seconds = RANGES.find((r) => r.key === rangeKey)?.seconds ?? 3600;
    const end = Math.floor(Date.now() / 1000);
    return { start: end - seconds, end };
  }, [rangeKey, tick]);

  const charts = useMemo(() => hostCharts(id), [id]);

  const pickRange = (k) => { setRangeKey(k); localStorage.setItem('ulm.range', k); };

  if (error && !host) return <div class="card empty">Couldn’t load host: {error} · <Link href="/">Back to hosts</Link></div>;
  if (!host) return <div class="muted">Loading…</div>;

  const st = hostStatus(host);
  const uptime = host.boot_time ? Date.now() / 1000 - host.boot_time : null;

  return (
    <>
      <div class="page-head">
        <Link href="/" class="muted">Hosts</Link><span class="muted">/</span>
        <h1>{host.hostname}</h1>
        <span class={`status ${st.key}`}><span class="dot" />{st.label}</span>
      </div>
      <div class="facts">
        <span>Last seen <b>{fmtAgo(host.last_seen_at)}</b></span>
        <span>Kernel <b>{host.kernel || '–'}</b></span>
        <span>CPU <b>{host.cpu_cores} cores</b> ({host.arch})</span>
        <span>RAM <b>{fmtBytes(host.mem_total_bytes)}</b></span>
        <span>Uptime <b>{fmtDuration(uptime)}</b></span>
        <span>Agent <b>{host.agent_version}</b></span>
      </div>

      <div class="filters">
        <div class="seg" role="group" aria-label="Time range">
          {RANGES.map((r) => (
            <button class={r.key === rangeKey ? 'on' : ''} aria-pressed={r.key === rangeKey} onClick={() => pickRange(r.key)}>{r.key}</button>
          ))}
        </div>
        <span class="muted" style="font-size:12px">Auto-refresh 15 s</span>
      </div>

      <div class="charts">
        {charts.map((c) => <Chart key={c.title} {...c} range={range} refreshKey={tick} theme={theme} />)}
      </div>

      {host.docker && <Containers list={host.containers} hostId={id} range={range} tick={tick} theme={theme} />}
      {host.local_checks.length > 0 && <LocalChecks list={host.local_checks} />}
      <RecentLogs hostId={id} refreshKey={tick} />
      <Filesystems list={host.filesystems} />
      <Processes list={host.processes} at={host.processes_at} />
      <AgentConfig hostId={Number(id)} status={host.agent_config} />
      <RemoveHost id={id} name={host.hostname} />
    </>
  );
}

// RecentLogs shows this host's latest 20 log lines (last 24 h).
function RecentLogs({ hostId, refreshKey }) {
  const [entries, setEntries] = useState(null);
  useEffect(() => {
    const end = Math.floor(Date.now() / 1000);
    api.logsSearch({ start: end - 86400, end, host: [hostId] }, 20)
      .then((r) => setEntries(r.entries))
      .catch(() => setEntries([]));
  }, [hostId, refreshKey]);
  if (!entries || entries.length === 0) return null;
  return (
    <div class="card log-card">
      <div class="panel-head">
        <h2>Recent logs</h2>
        <Link href={`/logs?host=${hostId}`} class="small">Open in Logs →</Link>
      </div>
      <LogList entries={entries} showHost={false} />
    </div>
  );
}

// hostCharts defines the charts for one host. $window is expanded by the
// server to the chart's step (min 30 s), so each point averages its bucket.
function hostCharts(id) {
  const h = `host_id="${id}"`;
  return [
    {
      title: 'CPU usage', subtitle: '% of all cores', unit: 'percent', yMax: 100,
      queries: [{ query: `avg_over_time(system_cpu_percent{${h},mode=~"user|system|iowait|steal"}[$window])`, label: (l) => l.mode }],
      colorFor: (name) => cpuModeColor[name] || '--series-5',
    },
    {
      title: 'Memory used', subtitle: '% of RAM', unit: 'percent', yMax: 100,
      queries: [{ query: `avg_over_time(system_memory_used_percent{${h}}[$window])`, label: () => 'used' }],
    },
    {
      title: 'Load average', unit: 'number',
      queries: [
        { query: `avg_over_time(system_load1{${h}}[$window])`, label: () => '1 min' },
        { query: `avg_over_time(system_load5{${h}}[$window])`, label: () => '5 min' },
        { query: `avg_over_time(system_load15{${h}}[$window])`, label: () => '15 min' },
      ],
      colorFor: (name) => loadColor[name],
    },
    {
      title: 'Disk I/O', subtitle: 'all disks', unit: 'rate',
      queries: [
        { query: `sum(avg_over_time(system_disk_read_bytes_per_second{${h}}[$window]))`, label: () => 'read' },
        { query: `sum(avg_over_time(system_disk_write_bytes_per_second{${h}}[$window]))`, label: () => 'write' },
      ],
      colorFor: (name) => directionColor[name],
    },
    {
      title: 'Network', subtitle: 'all interfaces', unit: 'rate',
      queries: [
        { query: `sum(avg_over_time(system_network_receive_bytes_per_second{${h}}[$window]))`, label: () => 'receive' },
        { query: `sum(avg_over_time(system_network_transmit_bytes_per_second{${h}}[$window]))`, label: () => 'transmit' },
      ],
      colorFor: (name) => directionColor[name],
    },
    {
      title: 'Filesystem used', subtitle: '% per mount', unit: 'percent', yMax: 100,
      queries: [{ query: `max_over_time(system_filesystem_used_percent{${h}}[$window])`, label: (l) => l.mountpoint }],
    },
  ];
}

function Filesystems({ list }) {
  if (!list.length) return null;
  return (
    <div class="card table-card">
      <h2>Filesystems</h2>
      <table>
        <thead><tr><th>Mount</th><th>Device</th><th>Type</th><th class="r">Size</th><th class="r">Used</th><th class="r">Used %</th></tr></thead>
        <tbody>
          {list.map((f) => (
            <tr>
              <td>{f.mountpoint}</td><td class="muted">{f.device}</td><td class="muted">{f.fstype}</td>
              <td class="r">{fmtBytes(f.size_bytes)}</td><td class="r">{fmtBytes(f.used_bytes)}</td><td class="r">{fmtPercent(f.used_percent)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

function Processes({ list, at }) {
  const [sortBy, setSortBy] = useState('cpu_percent');
  const rows = [...list].sort((a, b) => b[sortBy] - a[sortBy]);
  const th = (key, label) => (
    <th class="r"><button class="btn ghost" style="padding:0 4px;font-size:12px;font-weight:inherit" aria-pressed={sortBy === key} onClick={() => setSortBy(key)}>
      {label}{sortBy === key ? ' ↓' : ''}
    </button></th>
  );
  return (
    <div class="card table-card">
      <h2>Top processes <span class="muted" style="font-weight:400;font-size:12px">{at ? `updated ${fmtAgo(at)}` : 'waiting for the first sample (every 30 s)'}</span></h2>
      {rows.length > 0 && (
        <table>
          <thead><tr><th class="r">PID</th><th>Name</th>{th('cpu_percent', 'CPU %')}{th('rss_bytes', 'Memory')}<th class="r">Mem %</th><th class="r">Threads</th><th>State</th><th>UID</th><th>Command</th></tr></thead>
          <tbody>
            {rows.map((p) => (
              <tr>
                <td class="r">{p.pid}</td><td>{p.name}</td><td class="r">{fmtPercent(p.cpu_percent)}</td>
                <td class="r">{fmtBytes(p.rss_bytes)}</td><td class="r">{fmtPercent(p.mem_percent)}</td>
                <td class="r">{p.threads}</td><td>{p.state}</td><td class="muted">{p.uid}</td>
                <td class="cmd" title={p.cmdline}>{p.cmdline || <span class="muted">[{p.name}]</span>}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </div>
  );
}

const stateBadge = { running: 'good', restarting: 'warning', paused: 'unknown', exited: 'unknown', created: 'unknown', dead: 'critical' };

// Containers: the agent's Docker snapshot plus CPU/memory charts of the
// busiest containers (top 8, so each line keeps a distinct colour).
function Containers({ list, hostId, range, tick, theme }) {
  const charts = useMemo(() => {
    const h = `host_id="${hostId}"`;
    return [
      { title: 'Container CPU', subtitle: 'top 8, % of one core', unit: 'percent',
        queries: [{ query: `topk(8, avg_over_time(container_cpu_percent{${h}}[$window]))`, label: (l) => l.container }] },
      { title: 'Container memory', subtitle: 'top 8', unit: 'bytes',
        queries: [{ query: `topk(8, avg_over_time(container_memory_used_bytes{${h}}[$window]))`, label: (l) => l.container }] },
    ];
  }, [hostId]);
  const running = list.filter((c) => c.state === 'running').length;
  return (
    <>
      <div class="charts">{charts.map((c) => <Chart key={c.title} {...c} range={range} refreshKey={tick} theme={theme} />)}</div>
      <div class="card table-card">
        <h2>Containers <span class="muted small" style="font-weight:400">{running} running of {list.length}</span></h2>
        {list.length === 0 ? <div class="empty muted">Docker is running but there are no containers.</div> : (
          <table>
            <thead><tr><th>Name</th><th>State</th><th>Image</th><th class="r">CPU</th><th class="r">Memory</th><th class="r">Restarts</th><th class="r">Up</th></tr></thead>
            <tbody>
              {list.map((c) => (
                <tr>
                  <td>{c.name}{c.service !== c.name && <span class="tag">{c.service}</span>}</td>
                  <td>
                    <Badge kind={c.health === 'unhealthy' ? 'critical' : stateBadge[c.state] || 'unknown'}>{c.state}{c.health ? ` · ${c.health}` : ''}</Badge>
                  </td>
                  <td class="muted mono">{c.image}</td>
                  <td class="r">{c.state === 'running' ? fmtPercent(c.cpu_percent) : '–'}</td>
                  <td class="r">{c.mem_bytes ? `${fmtBytes(c.mem_bytes)}${c.mem_limit_bytes && c.mem_limit_bytes < 1e15 ? ` / ${fmtBytes(c.mem_limit_bytes)}` : ''}` : '–'}</td>
                  <td class="r">{c.restart_count > 0 ? <b class={c.restart_count > 3 ? 'text-critical' : ''}>{c.restart_count}</b> : 0}</td>
                  <td class="r muted">{c.started_at && c.state === 'running' ? fmtDuration((Date.now() - new Date(c.started_at)) / 1000) : '–'}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </>
  );
}

// LocalChecks: checks the agent runs on this host (agent config `checks:`).
function LocalChecks({ list }) {
  return (
    <div class="card table-card">
      <h2>Local checks <span class="muted small" style="font-weight:400">run by the agent on this host</span></h2>
      <table>
        <thead><tr><th>Status</th><th>Name</th><th>Target</th><th class="r">Response</th><th>Checked</th><th>Error</th></tr></thead>
        <tbody>
          {list.map((c) => (
            <tr>
              <td><Badge kind={c.ok ? 'good' : 'critical'}>{c.ok ? 'Up' : 'Down'}</Badge></td>
              <td>{c.name}</td>
              <td class="muted mono">{c.kind.toUpperCase()} {c.target}</td>
              <td class="r">{fmtMs(c.duration_ms / 1000)}</td>
              <td class="muted">{fmtAgo(c.at)}</td>
              <td class="muted">{c.error}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

// RemoveHost deletes the host (owners and admins), e.g. a server that was
// switched off for good, so it no longer counts against the plan or the
// licence. Two clicks, no browser dialog.
function RemoveHost({ id, name }) {
  const [asking, setAsking] = useState(false);
  const [error, setError] = useState(null);
  const remove = async () => {
    try {
      await api.deleteHost(id);
      navigate('/');
    } catch (e) {
      setError(e.message);
      setAsking(false);
    }
  };
  return (
    <div class="card editor danger-zone">
      <h2>Remove this host</h2>
      <p class="muted small">For a server that is gone for good: it stops counting towards your plan or licence. Its stored data stays until it expires. If its agent is still running, it comes back as a new host, so uninstall the agent first.</p>
      {error && <div class="callout critical">{error}</div>}
      {asking
        ? <span class="confirm">Remove {name}? <button class="btn danger" onClick={remove}>Yes, remove</button> <button class="btn ghost" onClick={() => setAsking(false)}>Cancel</button></span>
        : <button class="btn ghost" onClick={() => setAsking(true)}>Remove host</button>}
    </div>
  );
}
