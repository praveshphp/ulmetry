// One uptime check: status, response-time chart, incidents, edit/delete.
import { useEffect, useMemo, useState } from 'preact/hooks';
import { api } from '../api.js';
import { Chart } from '../components/Chart.jsx';
import { Badge } from '../components/Form.jsx';
import { fmtAgo, fmtDateTime, fmtMs, fmtSpan } from '../format.js';
import { Link, navigate } from '../router.jsx';
import { CheckEditor, checkStatus, tlsDays } from './Uptime.jsx';

const RANGES = [{ key: '1h', s: 3600 }, { key: '24h', s: 86400 }, { key: '7d', s: 604800 }, { key: '30d', s: 2592000 }, { key: '90d', s: 7776000 }];

export function CheckDetail({ id, theme, onUnauthorized }) {
  const [data, setData] = useState(null);
  const [error, setError] = useState(null);
  const [editing, setEditing] = useState(false);
  const [range, setRange] = useState('24h');
  const [tick, setTick] = useState(0);

  useEffect(() => {
    let timer;
    const load = () => api.check(id)
      .then((d) => { setData(d); setError(null); })
      .catch((e) => (e.message === 'not logged in' ? onUnauthorized() : setError(e.message)))
      .finally(() => { timer = setTimeout(() => { setTick((n) => n + 1); load(); }, 15000); });
    load();
    return () => clearTimeout(timer);
  }, [id]);

  const r = useMemo(() => {
    const end = Math.floor(Date.now() / 1000);
    return { start: end - RANGES.find((x) => x.key === range).s, end };
  }, [range, tick]);
  const queries = useMemo(() => [
    { query: `avg_over_time(uptime_response_seconds{check_id="${id}"}[$window])`, label: () => 'response time' },
  ], [id]);
  const regionQueries = useMemo(() => [
    { query: `avg_over_time(uptime_region_response_seconds{check_id="${id}"}[$window])`, label: (l) => l.region || 'region' },
  ], [id]);

  if (error && !data) return <div class="card empty">Couldn’t load check: {error} · <Link href="/uptime">Back</Link></div>;
  if (!data) return <div class="muted">Loading…</div>;
  const c = data.check;
  const [kind, label] = checkStatus[c.status] || checkStatus.unknown;
  const days = tlsDays(c.tls_expiry);

  return (
    <>
      <div class="page-head">
        <Link href="/uptime" class="muted">Uptime</Link><span class="muted">/</span>
        <h1>{c.name}</h1>
        <Badge kind={kind}>{label}{c.status === 'down' && c.down_since ? ` for ${fmtSpan(c.down_since)}` : ''}</Badge>
        <span class="spacer" />
        {!editing && <button class="btn" onClick={() => setEditing(true)}>Edit</button>}
        <DeleteButton onConfirm={async () => { await api.deleteCheck(c.id); navigate('/uptime'); }} />
      </div>
      <div class="facts">
        <span>{c.kind.toUpperCase()} <b class="mono">{c.target}</b></span>
        <span>Every <b>{c.interval_seconds}s</b></span>
        <span>Last check <b>{c.last_at ? fmtAgo(c.last_at) : 'pending'}</b>{c.last_at && <> ({fmtMs(c.last_duration_ms / 1000)}{c.status_code ? `, HTTP ${c.status_code}` : ''})</>}</span>
        <span>Uptime <b>{c.uptime_24h.toFixed(2)}%</b> 24 h · <b>{c.uptime_30d.toFixed(2)}%</b> 30 d</span>
        {days != null && <span>TLS certificate <b class={days < 14 ? 'text-warning' : ''}>{days} days left</b></span>}
      </div>
      {c.last_error && <div class="callout critical"><b>Last error:</b> {c.last_error}</div>}
      {editing && <CheckEditor check={c} onCancel={() => setEditing(false)} onSaved={() => { setEditing(false); api.check(id).then(setData); }} />}

      <div class="filters">
        <div class="seg" role="group" aria-label="Time range">
          {RANGES.map((x) => <button class={x.key === range ? 'on' : ''} aria-pressed={x.key === range} onClick={() => setRange(x.key)}>{x.key}</button>)}
        </div>
      </div>
      <div class="charts one">
        <Chart title="Response time" subtitle="incl. DNS, connect and TLS" unit="seconds" queries={queries} range={r} refreshKey={tick} theme={theme} />
      </div>
      {c.regions && <Regions regions={c.regions} interval={c.interval_seconds} />}
      {c.regions && (
        <div class="charts one">
          <Chart title="Response time by region" unit="seconds" queries={regionQueries} range={r} refreshKey={tick} theme={theme} />
        </div>
      )}

      <div class="card table-card">
        <h2>Incidents</h2>
        {data.incidents.length === 0 ? <div class="empty muted">No downtime recorded.</div> : (
          <table>
            <thead><tr><th>Started</th><th>Ended</th><th class="r">Duration</th><th>Error</th></tr></thead>
            <tbody>
              {data.incidents.map((i) => (
                <tr>
                  <td>{fmtDateTime(i.started_at)}</td>
                  <td>{i.ended_at ? fmtDateTime(i.ended_at) : <Badge kind="critical">Ongoing</Badge>}</td>
                  <td class="r">{fmtSpan(i.started_at, i.ended_at)}</td>
                  <td class="muted">{i.error}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </>
  );
}

// Regions lists each region's latest result. A check is down only when at
// least two regions fail; results older than three intervals don't vote.
function Regions({ regions, interval }) {
  const staleAfter = (3 * Math.max(interval, 10) + 30) * 1000;
  return (
    <div class="card table-card">
      <h2>Regions</h2>
      <table class="data-table">
        <thead><tr><th>Region</th><th>Result</th><th class="r">Response</th><th>Checked</th><th>Error</th></tr></thead>
        <tbody>
          {regions.map((g) => {
            const stale = Date.now() - new Date(g.at).getTime() > staleAfter;
            return (
              <tr>
                <td><b>{g.region}</b></td>
                <td>{stale ? <Badge kind="unknown">No recent result</Badge> : g.ok ? <Badge kind="good">Up</Badge> : <Badge kind="critical">Failing</Badge>}</td>
                <td class="r num">{fmtMs(g.duration_ms / 1000)}{g.status_code ? <span class="muted small"> · {g.status_code}</span> : null}</td>
                <td class="muted">{fmtAgo(g.at)}</td>
                <td class="muted small">{g.error || '–'}</td>
              </tr>
            );
          })}
        </tbody>
      </table>
      <p class="muted small">The check counts as down only when at least two regions see it fail (or every region, while fewer than two report).</p>
    </div>
  );
}

// DeleteButton asks for a second click instead of a browser confirm dialog.
export function DeleteButton({ onConfirm, label = 'Delete' }) {
  const [armed, setArmed] = useState(false);
  useEffect(() => {
    if (!armed) return;
    const t = setTimeout(() => setArmed(false), 4000);
    return () => clearTimeout(t);
  }, [armed]);
  return (
    <button class={`btn ${armed ? 'danger' : 'ghost'}`} onClick={() => (armed ? onConfirm() : setArmed(true))}>
      {armed ? 'Click again to delete' : label}
    </button>
  );
}
