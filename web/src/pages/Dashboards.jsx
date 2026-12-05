// Custom dashboards: a list, a view with a shared time range and host
// filter, and an edit mode (add, edit, move, resize and remove panels).
// A dashboard's layout is JSON, the same document as export/import.
import { useEffect, useMemo, useRef, useState } from 'preact/hooks';
import { api } from '../api.js';
import { Chart } from '../components/Chart.jsx';
import { Badge } from '../components/Form.jsx';
import { Histogram } from '../components/Histogram.jsx';
import { Sparkline } from '../components/Sparkline.jsx';
import { fmtBytes, fmtDateTime, fmtMs, fmtNumber, fmtPercent, fmtRate } from '../format.js';
import { Link, navigate } from '../router.jsx';

const RANGES = [['1h', 3600], ['6h', 21600], ['24h', 86400], ['7d', 604800], ['30d', 2592000]];
const WIDTHS = [[3, '¼'], [4, '⅓'], [6, '½'], [12, 'Full']];
const UNITS = [['number', 'Number'], ['percent', 'Percent'], ['bytes', 'Bytes'], ['rate', 'Bytes/s'], ['seconds', 'Seconds']];
const fmtUnit = { percent: fmtPercent, bytes: fmtBytes, rate: fmtRate, seconds: (v) => fmtMs(v), number: (v) => fmtNumber(v) };

// A starting point: one click creates it.
const TEMPLATE = {
  name: 'Server overview',
  spec: {
    version: 1,
    panels: [
      // A row of four numbers, then charts in pairs: same-height rows.
      { id: 'cpu-now', title: 'CPU (busiest host)', type: 'stat', width: 3, unit: 'percent', queries: [{ query: 'max(avg_over_time(system_cpu_usage_percent{host_id=~"$host"}[$window]))' }] },
      { id: 'mem-now', title: 'Memory (fullest host)', type: 'stat', width: 3, unit: 'percent', queries: [{ query: 'max(avg_over_time(system_memory_used_percent{host_id=~"$host"}[$window]))' }] },
      { id: 'load', title: 'Load (1 min, highest)', type: 'stat', width: 3, unit: 'number', queries: [{ query: 'max(avg_over_time(system_load1{host_id=~"$host"}[$window]))' }] },
      { id: 'disk', title: 'Fullest filesystem', type: 'stat', width: 3, unit: 'percent', queries: [{ query: 'max(max_over_time(system_filesystem_used_percent{host_id=~"$host"}[$window]))' }] },
      { id: 'cpu', title: 'CPU usage', type: 'timeseries', width: 6, unit: 'percent', queries: [{ query: 'avg by (host) (avg_over_time(system_cpu_usage_percent{host_id=~"$host"}[$window]))', label: '{{host}}' }] },
      { id: 'mem', title: 'Memory used', type: 'timeseries', width: 6, unit: 'percent', queries: [{ query: 'avg by (host) (avg_over_time(system_memory_used_percent{host_id=~"$host"}[$window]))', label: '{{host}}' }] },
      { id: 'net', title: 'Network in / out', type: 'timeseries', width: 6, unit: 'rate', queries: [
        { query: 'sum(avg_over_time(system_network_receive_bytes_per_second{host_id=~"$host"}[$window]))', label: 'in' },
        { query: 'sum(avg_over_time(system_network_transmit_bytes_per_second{host_id=~"$host"}[$window]))', label: 'out' }] },
      { id: 'errors', title: 'Error log lines', type: 'logs', width: 6, logs: { level: 'error' } },
      { id: 'uptime', title: 'Uptime checks', type: 'uptime', width: 6 },
    ],
  },
};

const isCounter = (m) => /_(total|bucket|sum|count)$/.test(m) && m !== 'system_processes_total';

// buildQuery turns the builder's choices into PromQL. $host and $window
// are filled in when the dashboard runs.
function buildQuery({ metric, agg, byHost }) {
  const sel = `${metric}{host_id=~"$host"}`;
  const inner = isCounter(metric) ? `rate(${sel}[$window])` : `avg_over_time(${sel}[$window])`;
  return `${agg}${byHost ? ' by (host)' : ''} (${inner})`;
}

// labelFn renders a label template like "{{host}} {{mountpoint}}".
const labelFn = (tmpl, fallback) => (labels) => {
  if (!tmpl) return Object.values(labels).join(' ') || fallback;
  return tmpl.replace(/\{\{\s*([a-zA-Z_][a-zA-Z0-9_]*)\s*\}\}/g, (_, k) => labels[k] || '');
};

const withHost = (q, host) => q.replaceAll('$host', host || '.*');
const newID = () => Math.random().toString(36).slice(2, 10);

// ---------- list ----------

export function Dashboards({ id, theme, onUnauthorized }) {
  return id ? <DashboardView id={id} theme={theme} onUnauthorized={onUnauthorized} /> : <DashboardList onUnauthorized={onUnauthorized} />;
}

function DashboardList({ onUnauthorized }) {
  const [list, setList] = useState(null);
  const [error, setError] = useState(null);
  const fileRef = useRef(null);
  useEffect(() => {
    api.dashboards().then((d) => setList(d.dashboards)).catch((e) => (e.message === 'not logged in' ? onUnauthorized() : setError(e.message)));
  }, []);

  const create = async (name, spec) => {
    try {
      const d = await api.createDashboard(name, spec);
      navigate(`/dashboards/${d.id}${spec.panels.length ? '' : '?edit=1'}`);
    } catch (e) {
      setError(e.message);
    }
  };
  const importFile = async (e) => {
    const f = e.currentTarget.files[0];
    e.currentTarget.value = '';
    if (!f) return;
    try {
      const doc = JSON.parse(await f.text());
      const spec = doc.spec || doc; // an export, or a bare layout
      await create(doc.name || f.name.replace(/\.json$/, ''), spec);
    } catch (err) {
      setError(`Couldn’t import ${f.name}: ${err.message}`);
    }
  };

  return (
    <>
      <div class="page-head">
        <h1>Dashboards</h1>
        <span class="spacer" />
        <input ref={fileRef} type="file" accept="application/json,.json" hidden onChange={importFile} />
        <button class="btn" onClick={() => fileRef.current.click()}>Import</button>
        <button class="btn primary" onClick={() => create('New dashboard', { version: 1, panels: [] })}>New dashboard</button>
      </div>
      {error && <div class="callout critical">{error}</div>}
      {!list ? <div class="muted">Loading…</div> : list.length === 0 ? (
        <div class="card empty help">
          <p><b>No dashboards yet.</b></p>
          <p class="muted">Build your own from any metric, log filter or uptime check, or start from a template.</p>
          <button class="btn primary" onClick={() => create(TEMPLATE.name, TEMPLATE.spec)}>Create “Server overview”</button>
        </div>
      ) : (
        <div class="card table-card">
          <table>
            <thead><tr><th>Name</th><th>Last changed</th></tr></thead>
            <tbody>
              {list.map((d) => (
                <tr class="clickable" onClick={() => navigate(`/dashboards/${d.id}`)}>
                  <td><Link href={`/dashboards/${d.id}`}>{d.name}</Link></td>
                  <td class="muted">{fmtDateTime(d.updated_at)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </>
  );
}

// ---------- view / edit ----------

function DashboardView({ id, theme, onUnauthorized }) {
  const [dash, setDash] = useState(null);
  const [draft, setDraft] = useState(null); // non-null while editing
  const [editing, setEditing] = useState(null); // panel being edited (or 'new')
  const [error, setError] = useState(null);
  const [rangeKey, setRangeKey] = useState('6h');
  const [host, setHost] = useState('');
  const [hosts, setHosts] = useState([]);
  const [tick, setTick] = useState(0);
  const dragFrom = useRef(null);

  useEffect(() => {
    api.dashboard(id).then((d) => {
      setDash(d);
      if (new URLSearchParams(location.search).get('edit')) setDraft(structuredClone({ name: d.name, spec: d.spec }));
    }).catch((e) => (e.message === 'not logged in' ? onUnauthorized() : setError(e.message)));
    api.hosts().then((h) => setHosts(h.hosts)).catch(() => {});
    const t = setInterval(() => setTick((n) => n + 1), 60000);
    return () => clearInterval(t);
  }, [id]);

  const range = useMemo(() => {
    const end = Math.floor(Date.now() / 1000);
    return { start: end - RANGES.find((r) => r[0] === rangeKey)[1], end };
  }, [rangeKey, tick]);

  if (error && !dash) return <div class="card empty">{error} · <Link href="/dashboards">All dashboards</Link></div>;
  if (!dash) return <div class="muted">Loading…</div>;
  const view = draft || { name: dash.name, spec: dash.spec };
  const panels = view.spec.panels;

  const setPanels = (fn) => setDraft((d) => ({ ...d, spec: { ...d.spec, panels: fn(d.spec.panels) } }));
  const move = (from, to) => setPanels((ps) => {
    if (to < 0 || to >= ps.length) return ps;
    const next = [...ps];
    const [p] = next.splice(from, 1);
    next.splice(to, 0, p);
    return next;
  });
  const save = async () => {
    // A panel still open in the editor would be lost silently.
    if (editing) return setError('Finish the open panel first: "Add to dashboard" (or Cancel it), then Save.');
    try {
      const d = await api.saveDashboard(id, draft.name, draft.spec);
      setDash(d);
      setDraft(null);
      setError(null);
      history.replaceState(null, '', `/dashboards/${id}`);
    } catch (e) {
      setError(e.message);
    }
  };
  // DeleteDashboard asks for confirmation before calling this.
  const remove = async () => {
    try {
      await api.deleteDashboard(id);
      navigate('/dashboards');
    } catch (e) {
      setError(e.message);
    }
  };
  const exportJSON = () => {
    const blob = new Blob([JSON.stringify({ ulmetry_dashboard: 1, name: dash.name, spec: dash.spec }, null, 2)], { type: 'application/json' });
    const a = document.createElement('a');
    a.href = URL.createObjectURL(blob);
    a.download = `${dash.name.replace(/[^\w-]+/g, '-').toLowerCase()}.json`;
    a.click();
    URL.revokeObjectURL(a.href);
  };

  return (
    <>
      <div class="page-head">
        <Link href="/dashboards" class="muted">Dashboards</Link><span class="muted">/</span>
        {draft ? <input class="title-input" aria-label="Dashboard name" value={draft.name} maxLength={100} onInput={(e) => setDraft({ ...draft, name: e.currentTarget.value })} />
          : <h1>{dash.name}</h1>}
        <span class="spacer" />
        {draft ? <>
          <button class="btn" onClick={() => setEditing('new')}>Add panel</button>
          <button class="btn ghost" onClick={() => { setDraft(null); setEditing(null); setError(null); }}>Cancel</button>
          <button class="btn primary" onClick={save}>Save</button>
        </> : <>
          <button class="btn ghost" onClick={exportJSON}>Export</button>
          <DeleteDashboard onConfirm={remove} />
          <button class="btn" onClick={() => setDraft(structuredClone({ name: dash.name, spec: dash.spec }))}>Edit</button>
        </>}
      </div>
      <div class="filters">
        <div class="seg" role="group" aria-label="Time range">
          {RANGES.map(([k]) => <button class={k === rangeKey ? 'on' : ''} aria-pressed={k === rangeKey} onClick={() => setRangeKey(k)}>{k}</button>)}
        </div>
        <label class="inline-select">Host
          <select value={host} onChange={(e) => setHost(e.currentTarget.value)}>
            <option value="">All hosts</option>
            {hosts.map((h) => <option value={String(h.id)}>{h.hostname}</option>)}
          </select>
        </label>
      </div>
      {error && <div class="callout critical">{error}</div>}
      {editing && <PanelEditor panel={editing === 'new' ? null : editing} onCancel={() => setEditing(null)}
        onSave={(p) => {
          setPanels((ps) => (editing === 'new' ? [...ps, p] : ps.map((x) => (x.id === p.id ? p : x))));
          setEditing(null);
          setError(null);
        }} />}
      {panels.length === 0 && !editing && (
        <div class="card empty help"><p><b>This dashboard is empty.</b></p><p class="muted">{draft ? 'Use “Add panel” to add a chart, a number, a log histogram or uptime checks.' : 'Press Edit to add panels.'}</p></div>
      )}
      <div class="dash-grid">
        {panels.map((p, i) => (
          <div key={p.id} class={`dash-panel w${p.width}${draft ? ' editing' : ''}`}
            draggable={!!draft}
            onDragStart={() => { dragFrom.current = i; }}
            onDragOver={(e) => draft && e.preventDefault()}
            onDrop={(e) => { e.preventDefault(); if (dragFrom.current !== null) move(dragFrom.current, i); dragFrom.current = null; }}>
            {draft && (
              <div class="panel-tools" role="toolbar" aria-label={`Arrange panel ${p.title}`}>
                <span class="drag-handle" aria-hidden="true" title="Drag to move">⋮⋮</span>
                <button class="btn ghost" aria-label="Move earlier" disabled={i === 0} onClick={() => move(i, i - 1)}>←</button>
                <button class="btn ghost" aria-label="Move later" disabled={i === panels.length - 1} onClick={() => move(i, i + 1)}>→</button>
                <select aria-label="Width" value={p.width} onChange={(e) => setPanels((ps) => ps.map((x) => (x.id === p.id ? { ...x, width: Number(e.currentTarget.value) } : x)))}>
                  {WIDTHS.map(([w, l]) => <option value={w}>{l}</option>)}
                </select>
                <button class="btn ghost" onClick={() => setEditing(p)}>Edit</button>
                <button class="btn ghost" onClick={() => setPanels((ps) => ps.filter((x) => x.id !== p.id))}>Remove</button>
              </div>
            )}
            <Panel panel={p} range={range} host={host} tick={tick} theme={theme} />
          </div>
        ))}
      </div>
    </>
  );
}

function DeleteDashboard({ onConfirm }) {
  const [asking, setAsking] = useState(false);
  if (!asking) return <button class="btn ghost" onClick={() => setAsking(true)}>Delete</button>;
  return (
    <span class="confirm">Delete this dashboard?
      <button class="btn danger" onClick={onConfirm}>Delete</button>
      <button class="btn ghost" onClick={() => setAsking(false)}>Keep</button>
    </span>
  );
}

// ---------- panels ----------

function Panel({ panel, range, host, tick, theme }) {
  if (panel.type === 'timeseries') return <SeriesPanel panel={panel} range={range} host={host} tick={tick} theme={theme} />;
  if (panel.type === 'stat') return <StatPanel panel={panel} range={range} host={host} tick={tick} />;
  if (panel.type === 'logs') return <LogsPanel panel={panel} range={range} host={host} tick={tick} />;
  return <UptimePanel panel={panel} tick={tick} />;
}

function SeriesPanel({ panel, range, host, tick, theme }) {
  // Memoised so the chart only refetches when the queries really change.
  const queries = useMemo(() => panel.queries.map((q) => ({ query: withHost(q.query, host), label: labelFn(q.label, panel.title) })), [panel, host]);
  return <Chart title={panel.title} unit={panel.unit || 'number'} queries={queries} range={range} refreshKey={tick} theme={theme} />;
}

function StatPanel({ panel, range, host, tick }) {
  const [vals, setVals] = useState(null);
  const [error, setError] = useState(null);
  useEffect(() => {
    api.queryRange(withHost(panel.queries[0].query, host), range.start, range.end)
      .then((r) => { setVals(r.series[0]?.values.filter((v) => v != null) || []); setError(null); })
      .catch((e) => setError(e.message));
  }, [panel, host, range.start, range.end, tick]);
  const fmt = fmtUnit[panel.unit] || fmtUnit.number;
  const last = vals?.length ? vals[vals.length - 1] : null;
  return (
    <div class="card stat">
      <div class="stat-label">{panel.title}</div>
      {error ? <div class="error small">{error}</div> : <>
        <div class="stat-value num">{vals === null ? '…' : last === null ? '–' : fmt(last)}</div>
        <Sparkline values={vals} width={160} height={28} label={`${panel.title} over the selected range`} />
      </>}
    </div>
  );
}

function LogsPanel({ panel, range, host, tick }) {
  const [data, setData] = useState(null);
  const [error, setError] = useState(null);
  const l = panel.logs || {};
  const filters = { start: range.start, end: range.end, q: l.text || '', service: l.service ? [l.service] : [], level: l.level ? [l.level] : [], host: host ? [host] : [] };
  useEffect(() => {
    api.logsHistogram(filters, 60).then((d) => { setData(d); setError(null); }).catch((e) => setError(e.message));
  }, [panel, host, range.start, range.end, tick]);
  const total = data?.counts?.reduce((a, b) => a + b, 0);
  const qs = new URLSearchParams({ ...(l.text ? { q: l.text } : {}), ...(l.level ? { level: l.level } : {}), ...(l.service ? { service: l.service } : {}), ...(host ? { host } : {}) });
  return (
    <div class="card">
      <div class="panel-head"><h2>{panel.title}</h2><Link class="muted small" href={`/logs?${qs}`}>{total == null ? '' : `${total.toLocaleString()} lines · `}Open in Logs</Link></div>
      {error ? <div class="error">{error}</div> : <Histogram data={data} />}
    </div>
  );
}

const checkBadge = { up: ['good', 'Up'], down: ['critical', 'Down'], paused: ['offline', 'Paused'], unknown: ['offline', 'Pending'] };

function UptimePanel({ panel, tick }) {
  const [checks, setChecks] = useState(null);
  useEffect(() => { api.checks().then((r) => setChecks(r.checks)).catch(() => setChecks([])); }, [tick]);
  return (
    <div class="card table-card">
      <h2>{panel.title}</h2>
      {!checks ? <div class="empty muted">Loading…</div> : checks.length === 0 ? <div class="empty muted">No uptime checks. <Link href="/uptime">Add one</Link>.</div> : (
        <table>
          <tbody>
            {checks.map((c) => {
              const [kind, label] = checkBadge[c.status] || checkBadge.unknown;
              return (
                <tr class="clickable" onClick={() => navigate(`/uptime/${c.id}`)}>
                  <td>{c.name}</td>
                  <td><Badge kind={kind}>{label}</Badge></td>
                  <td class="r muted num">{c.last_duration_ms ? fmtMs(c.last_duration_ms / 1000) : '–'}</td>
                </tr>
              );
            })}
          </tbody>
        </table>
      )}
    </div>
  );
}

// ---------- panel editor ----------

function PanelEditor({ panel, onSave, onCancel }) {
  const [p, setP] = useState(() => panel ? structuredClone(panel) : { id: newID(), title: '', type: 'timeseries', width: 6, unit: 'number', queries: [] });
  const [names, setNames] = useState([]);
  const [b, setB] = useState({ metric: '', agg: 'avg', byHost: true });
  const [err, setErr] = useState(null);
  useEffect(() => { api.metricNames().then((d) => setNames(d.names)).catch(() => {}); }, []);

  const set = (k) => (e) => setP({ ...p, [k]: e.currentTarget.type === 'number' ? Number(e.currentTarget.value) : e.currentTarget.value });
  const setQuery = (i, k, v) => setP({ ...p, queries: p.queries.map((q, j) => (j === i ? { ...q, [k]: v } : q)) });
  const built = () => ({ query: buildQuery(b), label: b.byHost ? '{{host}}' : '' });
  const addBuilt = () => {
    if (!b.metric) return;
    setP({ ...p, title: p.title || b.metric, queries: [...p.queries, built()] });
    setB({ ...b, metric: '' }); // ready for the next one; it can't be added twice by accident
  };
  const needsQuery = p.type === 'timeseries' || p.type === 'stat';
  const submit = (e) => {
    e.preventDefault();
    // A metric typed in the builder but not added yet counts too: people
    // expect "Add to dashboard" to use what they just picked.
    let queries = p.queries;
    if (needsQuery && b.metric.trim() && !queries.some((q) => q.query === buildQuery(b))) queries = [...queries, built()];
    const title = p.title.trim() || (needsQuery && b.metric.trim()) || '';
    if (!title) return setErr('Give the panel a title.');
    if (needsQuery && !queries.some((q) => q.query.trim())) return setErr('Pick a metric (or write a query) for the panel.');
    const out = { ...p, title, queries: needsQuery ? queries.filter((q) => q.query.trim()) : [] };
    if (p.type !== 'logs') delete out.logs;
    if (!needsQuery) delete out.unit;
    onSave(out);
  };

  return (
    <form class="card editor panel-editor" onSubmit={submit}>
      <h2>{panel ? 'Edit panel' : 'New panel'}</h2>
      <div class="form-grid">
        <label>Title<input value={p.title} onInput={set('title')} maxLength={120} /></label>
        <label>Type
          <select value={p.type} onChange={set('type')}>
            <option value="timeseries">Chart</option>
            <option value="stat">Number</option>
            <option value="logs">Log histogram</option>
            <option value="uptime">Uptime checks</option>
          </select>
        </label>
        <label>Width
          <select value={p.width} onChange={(e) => setP({ ...p, width: Number(e.currentTarget.value) })}>
            {WIDTHS.map(([w, l]) => <option value={w}>{l}</option>)}
          </select>
        </label>
        {needsQuery && <label>Unit<select value={p.unit || 'number'} onChange={set('unit')}>{UNITS.map(([u, l]) => <option value={u}>{l}</option>)}</select></label>}
      </div>

      {needsQuery && <>
        <h3>Queries</h3>
        <div class="builder">
          <label>Metric
            <input list="metric-names" value={b.metric} placeholder="e.g. system_load1" onInput={(e) => setB({ ...b, metric: e.currentTarget.value })} />
            <datalist id="metric-names">{names.map((n) => <option value={n} />)}</datalist>
          </label>
          <label>Combine
            <select value={b.agg} onChange={(e) => setB({ ...b, agg: e.currentTarget.value })}>
              <option value="avg">Average</option><option value="sum">Sum</option><option value="max">Max</option><option value="min">Min</option>
            </select>
          </label>
          <label class="check-row"><input type="checkbox" checked={b.byHost} onChange={(e) => setB({ ...b, byHost: e.currentTarget.checked })} /> One line per host</label>
          <button type="button" class="btn" disabled={!b.metric} onClick={addBuilt}>Add query</button>
        </div>
        <p class="muted small">Counters (names ending in _total) are shown as a rate per second. You can edit the PromQL below; <code>$host</code> is the host filter and <code>$window</code> the chart step.</p>
        {p.queries.map((q, i) => (
          <div class="query-row">
            <textarea class="code-input" rows={2} aria-label={`Query ${i + 1}`} value={q.query} onInput={(e) => setQuery(i, 'query', e.currentTarget.value)} />
            <input aria-label={`Label for query ${i + 1}`} placeholder="Label, e.g. {{host}}" value={q.label || ''} onInput={(e) => setQuery(i, 'label', e.currentTarget.value)} />
            <button type="button" class="btn ghost" onClick={() => setP({ ...p, queries: p.queries.filter((_, j) => j !== i) })}>Remove</button>
          </div>
        ))}
        {p.queries.length < 6 && <button type="button" class="btn ghost" onClick={() => setP({ ...p, queries: [...p.queries, { query: '', label: '' }] })}>Add raw query</button>}
      </>}

      {p.type === 'logs' && (
        <div class="form-grid">
          <label>Search text<input value={p.logs?.text || ''} placeholder="e.g. timeout" onInput={(e) => setP({ ...p, logs: { ...p.logs, text: e.currentTarget.value } })} /></label>
          <label>Service<input value={p.logs?.service || ''} placeholder="any" onInput={(e) => setP({ ...p, logs: { ...p.logs, service: e.currentTarget.value } })} /></label>
          <label>Level
            <select value={p.logs?.level || ''} onChange={(e) => setP({ ...p, logs: { ...p.logs, level: e.currentTarget.value } })}>
              <option value="">Any</option><option value="error">Error</option><option value="warn">Warn</option><option value="info">Info</option><option value="debug">Debug</option>
            </select>
          </label>
        </div>
      )}
      {p.type === 'uptime' && <p class="muted">Shows every uptime check with its status and response time.</p>}

      {err && <div class="callout critical">{err}</div>}
      <div class="form-actions">
        <button class="btn primary" type="submit">{panel ? 'Apply' : 'Add to dashboard'}</button>
        <button class="btn ghost" type="button" onClick={onCancel}>Cancel</button>
      </div>
    </form>
  );
}
