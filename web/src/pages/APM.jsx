// APM: services → endpoints → endpoint charts and traces. Request numbers
// come from access logs (no code changes in your apps) and from
// OpenTelemetry traces; each source is listed separately so the same
// request is never counted twice.
import { useEffect, useMemo, useState } from 'preact/hooks';
import { api } from '../api.js';
import { Chart } from '../components/Chart.jsx';
import { Badge } from '../components/Form.jsx';
import { Sparkline } from '../components/Sparkline.jsx';
import { TraceList } from '../components/TraceList.jsx';
import { fmtMs } from '../format.js';
import { Link, navigate } from '../router.jsx';

const RANGES = ['15m', '1h', '6h', '24h'];
const rangeSeconds = { '15m': 900, '1h': 3600, '6h': 21600, '24h': 86400 };
const q = (v) => JSON.stringify(v); // PromQL string literal (same escaping as JSON)

const rpm = (rps) => (rps * 60 >= 100 ? Math.round(rps * 60).toLocaleString() : (rps * 60).toFixed(1));
const pctCell = (v, warn) => (v == null ? '–' : <span class={v >= warn ? 'text-critical' : ''}>{v < 0.05 && v > 0 ? '<0.1' : v.toFixed(1)}%</span>);
const msCell = (v) => (v == null ? '–' : fmtMs(v / 1000));

const sourceLabel = { trace: 'Traces', access_log: 'Access log' };
function SourceBadge({ source }) {
  return source ? <Badge kind="neutral">{sourceLabel[source] || source}</Badge> : null;
}
const serviceHref = (s, range) => `/apm/${encodeURIComponent(s.service)}?range=${range}${s.source ? `&source=${s.source}` : ''}`;

function useRange() {
  const [range, setRange] = useState(() => new URLSearchParams(location.search).get('range') || '1h');
  const pick = (r) => {
    setRange(r);
    const p = new URLSearchParams(location.search);
    p.set('range', r);
    history.replaceState(null, '', `${location.pathname}?${p}`);
  };
  return [range, pick];
}

function RangePicker({ range, onPick }) {
  return (
    <div class="seg" role="group" aria-label="Time range">
      {RANGES.map((r) => <button class={r === range ? 'on' : ''} aria-pressed={r === range} onClick={() => onPick(r)}>{r}</button>)}
    </div>
  );
}

export function APM({ service, theme, onUnauthorized }) {
  return service
    ? <ServiceView service={decodeURIComponent(service)} theme={theme} onUnauthorized={onUnauthorized} />
    : <Services onUnauthorized={onUnauthorized} />;
}

function Services({ onUnauthorized }) {
  const [range, pick] = useRange();
  const [data, setData] = useState(null);
  const [error, setError] = useState(null);
  useEffect(() => {
    let timer;
    const load = () => api.apmServices(range)
      .then((d) => { setData(d.services); setError(null); })
      .catch((e) => (e.message === 'not logged in' ? onUnauthorized() : setError(e.message)))
      .finally(() => { timer = setTimeout(load, 30000); });
    load();
    return () => clearTimeout(timer);
  }, [range]);

  return (
    <>
      <div class="page-head"><h1>APM</h1><span class="muted small">Request rate, errors and latency per service</span></div>
      <div class="filters"><RangePicker range={range} onPick={pick} /></div>
      {error && <div class="error">{error}</div>}
      {!data ? <div class="muted">Loading…</div> : data.length === 0 ? <NoData /> : (
        <div class="card table-card">
          <table>
            <thead><tr><th>Service</th><th class="r">Requests/min</th><th>Trend</th><th class="r">Errors (5xx)</th><th class="r">4xx</th><th class="r">Avg</th><th class="r">p95</th></tr></thead>
            <tbody>
              {data.map((s) => (
                <tr class="clickable" onClick={() => navigate(serviceHref(s, range))}>
                  <td><Link href={serviceHref(s, range)}>{s.service}</Link> <SourceBadge source={s.source} /></td>
                  <td class="r">{rpm(s.rps)}</td>
                  <td><Sparkline values={s.spark} label={`requests per second over the last ${range}`} /></td>
                  <td class="r">{pctCell(s.error_rate, 5)}</td>
                  <td class="r">{pctCell(s.client_error_rate, 101)}</td>
                  <td class="r">{msCell(s.avg_ms)}</td>
                  <td class="r">{msCell(s.p95_ms)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </>
  );
}

function NoData() {
  return (
    <div class="card empty help">
      <p><b>No request data yet.</b></p>
      <p class="muted">Ship an Nginx, Apache or OpenLiteSpeed access log with <code>parser: access</code> in the agent config. Add the request time to the log format to get latency: <code>$request_time</code> in Nginx, <code>%D</code> in Apache and OpenLiteSpeed.</p>
      <p class="muted">Or instrument your app with OpenTelemetry to get traces too — see <Link href="/setup">Setup</Link>.</p>
    </div>
  );
}

function ServiceView({ service, theme, onUnauthorized }) {
  const [range, pick] = useRange();
  const [rows, setRows] = useState(null);
  const [error, setError] = useState(null);
  const [open, setOpen] = useState(null); // selected endpoint key
  const [tick, setTick] = useState(0);
  const source = new URLSearchParams(location.search).get('source') || '';
  useEffect(() => {
    let timer;
    const load = () => api.apmEndpoints(service, range, undefined, source)
      .then((d) => { setRows(d.endpoints); setError(null); })
      .catch((e) => (e.message === 'not logged in' ? onUnauthorized() : setError(e.message)))
      .finally(() => { timer = setTimeout(() => { setTick((n) => n + 1); load(); }, 30000); });
    load();
    return () => clearTimeout(timer);
  }, [service, range, source]);

  const r = useMemo(() => {
    const end = Math.floor(Date.now() / 1000);
    return { start: end - rangeSeconds[range], end };
  }, [range, tick]);
  const sel = `service=${q(service)}${source ? `,source=${q(source)}` : ''}`;
  const charts = useMemo(() => endpointCharts(sel), [sel]);
  const selected = rows?.find((x) => `${x.method} ${x.route}` === open);
  const epCharts = useMemo(() => (selected ? endpointCharts(`${sel},method=${q(selected.method)},route=${q(selected.route)}`) : null), [open, sel]);

  return (
    <>
      <div class="page-head">
        <Link href={`/apm?range=${range}`} class="muted">APM</Link><span class="muted">/</span><h1>{service}</h1>
        <SourceBadge source={source} />
      </div>
      <div class="filters"><RangePicker range={range} onPick={pick} /></div>
      <div class="charts">
        {charts.map((c) => <Chart key={c.title} {...c} range={r} refreshKey={tick} theme={theme} />)}
      </div>
      {error && <div class="error">{error}</div>}
      <div class="card table-card">
        <h2>Endpoints <span class="muted small" style="font-weight:400">sorted by total time spent (calls × average latency)</span></h2>
        {!rows ? <div class="empty muted">Loading…</div> : rows.length === 0 ? <div class="empty muted">No requests in this time range.</div> : (
          <table>
            <thead><tr><th>Endpoint</th><th>Share of time</th><th class="r">Req/min</th><th class="r">Errors</th><th class="r">p50</th><th class="r">p95</th><th class="r">p99</th></tr></thead>
            <tbody>
              {rows.map((x) => {
                const key = `${x.method} ${x.route}`;
                return (
                  <tr class={`clickable${open === key ? ' selected' : ''}`} onClick={() => setOpen(open === key ? null : key)} aria-expanded={open === key}>
                    <td class="mono"><span class="muted">{x.method}</span> {x.route}</td>
                    <td><span class="share"><span style={{ width: `${Math.round(x.time_share * 100)}%` }} /></span> <span class="muted small">{Math.round(x.time_share * 100)}%</span></td>
                    <td class="r">{rpm(x.rps)}</td>
                    <td class="r">{pctCell(x.error_rate, 5)}</td>
                    <td class="r">{msCell(x.p50_ms)}</td>
                    <td class="r">{msCell(x.p95_ms)}</td>
                    <td class="r">{msCell(x.p99_ms)}</td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        )}
      </div>
      {selected && (
        <>
          <h2 class="section-title mono">{selected.method} {selected.route}</h2>
          <div class="charts">
            {epCharts.map((c) => <Chart key={`ep-${c.title}`} {...c} range={r} refreshKey={tick} theme={theme} />)}
          </div>
        </>
      )}
      {source !== 'access_log' && (
        <TraceList service={service} route={selected?.route} rangeSeconds={rangeSeconds[range]} refreshKey={tick}
          title={selected ? `Traces of ${selected.method} ${selected.route}` : 'Traces'} />
      )}
    </>
  );
}

const classColor = { '2xx': '--series-1', '3xx': '--series-3', '4xx': '--series-4', '5xx': '--series-8', '1xx': '--series-7', unknown: '--series-5' };
const pColor = { p50: '--series-1', p95: '--series-2', p99: '--series-7' };

function endpointCharts(sel) {
  const bucket = (p) => `histogram_quantile(${p}, sum by (le) (rate(http_server_request_duration_seconds_bucket{${sel}}[$window])))`;
  return [
    {
      title: 'Requests', subtitle: 'per second, by status', unit: 'number',
      queries: [{ query: `sum by (status_class) (rate(http_server_requests_total{${sel}}[$window]))`, label: (l) => l.status_class }],
      colorFor: (name) => classColor[name] || '--series-6',
    },
    {
      title: 'Error rate', subtitle: '% of requests that are 5xx', unit: 'percent',
      queries: [{ query: `100 * (sum(rate(http_server_requests_total{${sel},status_class="5xx"}[$window])) or vector(0)) / sum(rate(http_server_requests_total{${sel}}[$window]))`, label: () => '5xx' }],
      colorFor: () => '--series-8',
    },
    {
      title: 'Latency', subtitle: 'p50 / p95 / p99', unit: 'seconds',
      queries: [
        { query: bucket('0.5'), label: () => 'p50' },
        { query: bucket('0.95'), label: () => 'p95' },
        { query: bucket('0.99'), label: () => 'p99' },
      ],
      colorFor: (name) => pColor[name],
    },
  ];
}
