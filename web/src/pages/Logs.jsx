// Logs: filters, a histogram of matches, the newest matching lines with
// "load older", and a Live mode that streams new lines as they arrive.
import { useEffect, useMemo, useRef, useState } from 'preact/hooks';
import { api } from '../api.js';
import { Histogram } from '../components/Histogram.jsx';
import { LogList } from '../components/LogList.jsx';

const RANGES = [
  { key: '15m', seconds: 900 }, { key: '1h', seconds: 3600 }, { key: '6h', seconds: 21600 },
  { key: '24h', seconds: 86400 }, { key: '7d', seconds: 604800 },
];
const LEVELS = ['error', 'warn', 'info', 'debug'];
const LIVE_MAX = 500;

// Filters live in the URL (?host=1&level=error&q=…) so views can be shared
// and the host page can link straight to a host's logs.
function readURL() {
  const p = new URLSearchParams(location.search);
  return {
    range: p.get('range') || '1h',
    host: p.getAll('host'),
    service: p.getAll('service'),
    level: p.getAll('level'),
    q: p.get('q') || '',
  };
}

function writeURL(f) {
  const p = new URLSearchParams();
  if (f.range !== '1h') p.set('range', f.range);
  f.host.forEach((h) => p.append('host', h));
  f.service.forEach((s) => p.append('service', s));
  f.level.forEach((l) => p.append('level', l));
  if (f.q) p.set('q', f.q);
  const qs = p.toString();
  history.replaceState(null, '', `/logs${qs ? `?${qs}` : ''}`);
}

// Words from the search box, for highlighting matches.
const searchWords = (q) => (q.match(/"[^"]+"|[\p{L}\p{N}_]+/gu) || []).map((w) => w.replaceAll('"', ''));

export function Logs({ onUnauthorized }) {
  const [f, setF] = useState(readURL);
  const [text, setText] = useState(f.q); // search box, applied on Enter
  const [labels, setLabels] = useState(null);
  const [entries, setEntries] = useState([]);
  const [next, setNext] = useState('');
  const [hist, setHist] = useState(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState(null);
  const [stats, setStats] = useState(null);
  const [live, setLive] = useState(false);
  const [dropped, setDropped] = useState(0);
  const [refresh, setRefresh] = useState(0);
  const reqId = useRef(0);

  const update = (patch) => setF((old) => ({ ...old, ...patch }));
  useEffect(() => writeURL(f), [f]);

  const handleErr = (e) => (e.message === 'not logged in' ? onUnauthorized() : setError(e.message));

  useEffect(() => { api.logsLabels().then(setLabels).catch(handleErr); }, []);

  // Query filters for the API (time range computed now).
  const filters = useMemo(() => {
    const seconds = RANGES.find((r) => r.key === f.range)?.seconds ?? 3600;
    const end = Math.floor(Date.now() / 1000);
    return { start: end - seconds, end, host: f.host, service: f.service, level: f.level, q: f.q };
  }, [f, refresh]);

  // Search + histogram whenever the filters change (not in live mode).
  useEffect(() => {
    if (live) return;
    const id = ++reqId.current;
    setLoading(true);
    setError(null);
    Promise.all([api.logsSearch(filters, 100), api.logsHistogram(filters, 60)])
      .then(([res, h]) => {
        if (id !== reqId.current) return; // a newer query has started
        setEntries(res.entries);
        setNext(res.next);
        setStats({ scanned: res.blocks_scanned, skipped: res.blocks_skipped });
        setHist(h);
      })
      .catch(handleErr)
      .finally(() => id === reqId.current && setLoading(false));
  }, [filters, live]);

  // Live tail: newest first, capped.
  useEffect(() => {
    if (!live) return;
    setEntries([]);
    setDropped(0);
    const es = api.logsTail(filters,
      (e) => setEntries((old) => [e, ...old].slice(0, LIVE_MAX)),
      (n) => setDropped((d) => d + n));
    es.onerror = () => setError('Live stream interrupted; reconnecting…');
    es.onopen = () => setError(null);
    return () => es.close();
  }, [live, f.host.join(), f.service.join(), f.level.join(), f.q]);

  const loadOlder = () => {
    setLoading(true);
    api.logsSearch(filters, 100, next)
      .then((res) => { setEntries((old) => [...old, ...res.entries]); setNext(res.next); })
      .catch(handleErr)
      .finally(() => setLoading(false));
  };

  const toggle = (key, value) => update({ [key]: f[key].includes(value) ? f[key].filter((v) => v !== value) : [...f[key], value] });
  const words = useMemo(() => searchWords(f.q), [f.q]);
  const multiDay = f.range === '7d' || f.range === '24h';

  return (
    <>
      <div class="page-head">
        <h1>Logs</h1>
        {stats && !live && <span class="muted small">{entries.length}{next ? '+' : ''} lines · {stats.scanned} blocks read, {stats.skipped} skipped by bloom filter</span>}
      </div>

      <form class="filters" onSubmit={(e) => { e.preventDefault(); update({ q: text.trim() }); }}>
        <input class="search" type="search" placeholder='Search words or "exact phrase"' value={text}
          onInput={(e) => setText(e.target.value)} aria-label="Search logs" />
        <button class="btn" type="submit">Search</button>
        <div class="seg" role="group" aria-label="Time range">
          {RANGES.map((r) => (
            <button type="button" class={r.key === f.range ? 'on' : ''} aria-pressed={r.key === f.range}
              disabled={live} onClick={() => update({ range: r.key })}>{r.key}</button>
          ))}
        </div>
        <button type="button" class={`btn live-btn${live ? ' on' : ''}`} aria-pressed={live} onClick={() => setLive(!live)}>
          <span class="live-dot" />{live ? 'Live' : 'Go live'}
        </button>
        {!live && <button type="button" class="btn ghost" onClick={() => setRefresh((n) => n + 1)} title="Refresh">↻</button>}
      </form>

      <div class="filters">
        <div class="seg" role="group" aria-label="Level">
          {LEVELS.map((l) => (
            <button type="button" class={f.level.includes(l) ? 'on' : ''} aria-pressed={f.level.includes(l)} onClick={() => toggle('level', l)}>{l}</button>
          ))}
        </div>
        <Select label="Host" value={f.host} onChange={(v) => update({ host: v })}
          options={(labels?.hosts || []).map((h) => ({ value: String(h.id), label: h.name }))} />
        <Select label="Service" value={f.service} onChange={(v) => update({ service: v })}
          options={(labels?.services || []).map((s) => ({ value: s, label: s }))} />
        {(f.host.length || f.service.length || f.level.length || f.q) ? (
          <button type="button" class="btn ghost" onClick={() => { setText(''); update({ host: [], service: [], level: [], q: '' }); }}>Clear filters</button>
        ) : null}
      </div>

      {!live && (
        <div class="card hist-card">
          <div class="chart-head"><h3>Matching lines</h3>{hist?.partial && <span class="sub">partial: scan limit reached</span>}</div>
          <Histogram data={hist} />
        </div>
      )}
      {live && (
        <div class="live-note muted small">
          Streaming new lines as they arrive (newest first, last {LIVE_MAX} kept).
          {dropped > 0 && <> {dropped} lines skipped because the browser fell behind.</>}
        </div>
      )}

      {error && <div class="error" role="alert">{error}</div>}
      <div class="card log-card">
        {entries.length === 0 && !loading && (
          <div class="empty muted">{live ? 'Waiting for new lines…' : 'No log lines match these filters in this time range.'}</div>
        )}
        <LogList entries={entries} withDate={multiDay} highlight={words} />
        {next && !live && (
          <div class="more"><button class="btn" disabled={loading} onClick={loadOlder}>{loading ? 'Loading…' : 'Load older'}</button></div>
        )}
      </div>
    </>
  );
}

// Select is a single-choice dropdown that stores its value as a list
// (the API accepts several values per filter; the UI offers one for now).
function Select({ label, value, onChange, options }) {
  return (
    <label class="select">
      <span class="muted">{label}</span>
      <select value={value[0] || ''} onChange={(e) => onChange(e.target.value ? [e.target.value] : [])}>
        <option value="">All</option>
        {options.map((o) => <option value={o.value}>{o.label}</option>)}
      </select>
    </label>
  );
}
