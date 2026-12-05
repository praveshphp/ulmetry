// Server: the monitoring server's own health, storage per org, backups
// and profiling. Only super-admins see it (Admin → Server).
import { useEffect, useState } from 'preact/hooks';
import { api } from '../api.js';
import { Badge } from '../components/Form.jsx';
import { fmtBytes, fmtDateTime, fmtDuration, fmtNumber } from '../format.js';

const perSec = (v) => (v == null ? '–' : v >= 100 ? Math.round(v).toLocaleString() : fmtNumber(v, 1));

export function Server({ onUnauthorized, embedded }) {
  const [info, setInfo] = useState(null);
  const [bk, setBk] = useState(null);
  const [error, setError] = useState(null);
  const [starting, setStarting] = useState(false);

  const load = () => Promise.all([api.serverInfo(), api.backups()])
    .then(([i, b]) => { setInfo(i); setBk(b); setError(null); })
    .catch((e) => (e.message === 'not logged in' ? onUnauthorized() : setError(e.message)));

  useEffect(() => {
    load();
    // Poll faster while a backup runs, so the result shows up promptly.
    const t = setInterval(load, bk?.status?.running ? 2000 : 15000);
    return () => clearInterval(t);
  }, [bk?.status?.running]);

  const backupNow = async () => {
    setStarting(true);
    try {
      await api.startBackup();
      await load();
    } catch (e) {
      setError(e.message);
    } finally {
      setStarting(false);
    }
  };

  if (!info) return error ? <div class="card empty">{error}</div> : <div class="muted">Loading…</div>;
  const st = bk?.status || {};
  const total = (o) => Object.values(o.bytes).reduce((a, b) => a + b, 0);
  return (
    <>
      {!embedded && <div class="page-head"><h1>Server</h1><span class="muted small">This monitoring server’s own health</span></div>}
      {error && <div class="callout critical">{error}</div>}
      <div class="facts">
        <span>Version <b>{info.version}</b></span>
        <span>Up <b>{fmtDuration(info.uptime_s)}</b></span>
        <span>Memory <b>{fmtBytes(info.memory.total_bytes)}</b> (heap {fmtBytes(info.memory.heap_bytes)})</span>
        <span>Goroutines <b>{info.goroutines}</b></span>
        <span>Open TSDBs <b>{info.open_tsdbs}</b></span>
        <span class="muted">{info.go}</span>
      </div>

      <div class="stats">
        {[['Metric samples', info.rates?.metric_samples, info.totals.metric_samples], ['Log lines', info.rates?.log_lines, info.totals.log_lines], ['Spans', info.rates?.spans, info.totals.spans]].map(([label, rate, tot]) => (
          <div class="card stat">
            <div class="stat-label">{label} / s</div>
            <div class="stat-value num">{perSec(rate)}</div>
            <div class="muted small">{tot.toLocaleString()} since start</div>
          </div>
        ))}
      </div>

      <div class="card table-card">
        <h2>Storage by organisation <span class="muted small" style="font-weight:400">refreshed every 5 min</span></h2>
        <table>
          <thead><tr><th>Org</th><th class="r">Metrics</th><th class="r">Rollups</th><th class="r">Logs</th><th class="r">Traces</th><th class="r">Total</th><th>Rollups complete until</th></tr></thead>
          <tbody>
            {info.orgs.map((o) => (
              <tr>
                <td>{o.name || `#${o.org_id}`}</td>
                <td class="r">{fmtBytes(o.bytes.metrics)}</td>
                <td class="r">{fmtBytes(o.bytes.rollups)}</td>
                <td class="r">{fmtBytes(o.bytes.logs)}</td>
                <td class="r">{fmtBytes(o.bytes.traces)}</td>
                <td class="r"><b>{fmtBytes(total(o))}</b></td>
                <td class="muted">{o.rollup_1m_until ? `${fmtDateTime(o.rollup_1m_until)} (1 m) · ${o.rollup_1h_until ? fmtDateTime(o.rollup_1h_until) : '–'} (1 h)` : 'not yet'}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>

      <div class="card editor">
        <div class="panel-head">
          <h2>Backups</h2>
          <button class="btn primary" disabled={!st.enabled || st.running || starting} onClick={backupNow}>{st.running ? 'Backing up…' : 'Back up now'}</button>
        </div>
        {!st.enabled ? (
          <p class="muted">Backups are off. Start the server with <code>-backup-dir /var/backups/ulmetry</code> (daily by default; <code>-backup-every</code>, <code>-backup-keep</code>). A stopped server can be backed up with <code>ulm-server backup</code>.</p>
        ) : (
          <>
            <div class="facts">
              <span>Folder <b class="mono">{bk.dir}</b></span>
              <span>Schedule <b>{st.schedule || 'on request only'}</b></span>
              {st.at && <span>Last run <b>{fmtDateTime(st.at)}</b> ({fmtNumber(st.took_seconds, 1)} s) {st.error ? <Badge kind="critical">Failed</Badge> : <Badge kind="good">OK</Badge>}</span>}
            </div>
            {st.error && <div class="callout critical"><b>Last backup failed:</b> {st.error}</div>}
            {bk.backups.length === 0 ? <p class="muted">No backups yet.</p> : (
              <table>
                <thead><tr><th>File</th><th>Created</th><th class="r">Size</th><th /></tr></thead>
                <tbody>
                  {bk.backups.map((b) => (
                    <tr>
                      <td class="mono">{b.name}</td>
                      <td class="muted">{fmtDateTime(b.created)}</td>
                      <td class="r">{fmtBytes(b.size)}</td>
                      <td class="r"><a class="btn ghost" href={`/api/v1/admin/backups/${encodeURIComponent(b.name)}`} download>Download</a></td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
            <p class="muted small">A backup holds every organisation’s data and the secret key: keep it private. Restore with <code>ulm-server restore -in &lt;file&gt; -data &lt;new folder&gt;</code>.</p>
          </>
        )}
      </div>

      <div class="card editor">
        <h2>Profiling</h2>
        <p class="muted">Go’s profiler is at <a href="/debug/pprof/" target="_blank" rel="noopener">/debug/pprof/</a> (server admin only). For a 30-second CPU profile: <code>go tool pprof http://&lt;server&gt;/debug/pprof/profile</code> with your session cookie, or download it from that page.</p>
      </div>
    </>
  );
}
