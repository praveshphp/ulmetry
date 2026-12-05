// A table of traces (search results): when, what, how long, how many spans,
// and whether it failed. A row opens the waterfall.
import { useEffect, useState } from 'preact/hooks';
import { api } from '../api.js';
import { fmtMs } from '../format.js';
import { Badge, Check } from './Form.jsx';
import { fmtLogTime } from './LogList.jsx';
import { Link, navigate } from '../router.jsx';

// TraceList loads and shows traces for the given filters. rangeSeconds
// sets the time window; the toggles narrow it to errors or sort by duration.
export function TraceList({ service, route, rangeSeconds = 3600, refreshKey, title = 'Traces' }) {
  const [errorsOnly, setErrorsOnly] = useState(false);
  const [slowest, setSlowest] = useState(false);
  const [data, setData] = useState(null);
  const [error, setError] = useState(null);
  useEffect(() => {
    const end = Math.floor(Date.now() / 1000);
    api.tracesSearch({ start: end - rangeSeconds, end, service, route, errors: errorsOnly ? 1 : '', sort: slowest ? 'slowest' : '', limit: 50 })
      .then((d) => { setData(d.traces); setError(null); })
      .catch((e) => setError(e.message));
  }, [service, route, rangeSeconds, refreshKey, errorsOnly, slowest]);

  const max = Math.max(1, ...(data || []).map((t) => t.duration_ms));
  return (
    <div class="card table-card">
      <div class="panel-head">
        <h2>{title}</h2>
        <div class="checks-row" style="margin:0">
          <Check label="Errors only" checked={errorsOnly} onChange={setErrorsOnly} />
          <Check label="Slowest first" checked={slowest} onChange={setSlowest} />
        </div>
      </div>
      {error && <div class="error" style="padding:0 14px">{error}</div>}
      {!data ? <div class="empty muted">Loading…</div> : data.length === 0 ? (
        <div class="empty muted">No traces here. Traces come from apps instrumented with OpenTelemetry — see <Link href="/setup">Setup</Link>. Only errors, slow requests and a sample of the rest are kept.</div>
      ) : (
        <table>
          <thead><tr><th>Time</th><th>Request</th><th>Service</th><th>Duration</th><th class="r">Spans</th><th>Status</th></tr></thead>
          <tbody>
            {data.map((t) => (
              <tr class="clickable" onClick={() => navigate(`/traces/${t.trace_id}`)}>
                <td class="muted num">{fmtLogTime(t.start, rangeSeconds > 86400)}</td>
                <td class="mono">{t.method ? <span class="muted">{t.method} </span> : null}{t.route || t.name}</td>
                <td class="muted">{t.service}</td>
                <td><span class="durbar"><span style={{ width: `${Math.max(2, (t.duration_ms / max) * 100)}%` }} /></span> <span class="num">{fmtMs(t.duration_ms / 1000)}</span></td>
                <td class="r">{t.spans}</td>
                <td>{t.error ? <Badge kind="critical">{t.http_status >= 500 ? `HTTP ${t.http_status}` : 'Error'}</Badge> : <Badge kind="good">{t.http_status ? `HTTP ${t.http_status}` : 'OK'}</Badge>}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </div>
  );
}
