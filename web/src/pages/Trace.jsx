// One trace as a waterfall: spans in call order, each a bar on the
// trace's timeline. The slowest span (by its own time) is highlighted;
// clicking a span shows its attributes and events.
import { useEffect, useMemo, useState } from 'preact/hooks';
import { api } from '../api.js';
import { Badge } from '../components/Form.jsx';
import { fmtMs } from '../format.js';
import { Link } from '../router.jsx';

// order returns spans depth-first (children after their parent, by start
// time), each with its depth. Spans whose parent wasn't received are
// treated as roots.
function order(spans) {
  const byId = new Map(spans.map((s) => [s.span_id, s]));
  const kids = new Map();
  const roots = [];
  for (const s of spans) {
    if (s.parent_id && byId.has(s.parent_id)) {
      if (!kids.has(s.parent_id)) kids.set(s.parent_id, []);
      kids.get(s.parent_id).push(s);
    } else {
      roots.push(s);
    }
  }
  const out = [];
  const walk = (s, depth) => {
    out.push({ ...s, depth });
    (kids.get(s.span_id) || []).sort((a, b) => a.offset_ms - b.offset_ms).forEach((c) => walk(c, depth + 1));
  };
  roots.sort((a, b) => a.offset_ms - b.offset_ms).forEach((r) => walk(r, 0));
  return { rows: out, kids };
}

// selfTime is a span's duration minus the time covered by its children:
// where the time was actually spent.
function selfTimes(rows, kids) {
  const self = new Map();
  for (const s of rows) {
    const children = kids.get(s.span_id) || [];
    let covered = 0;
    let end = s.offset_ms;
    for (const c of [...children].sort((a, b) => a.offset_ms - b.offset_ms)) {
      const cs = Math.max(c.offset_ms, end);
      const ce = Math.min(c.offset_ms + c.duration_ms, s.offset_ms + s.duration_ms);
      if (ce > cs) { covered += ce - cs; end = ce; }
    }
    self.set(s.span_id, Math.max(0, s.duration_ms - covered));
  }
  return self;
}

// The duration label goes after the bar; for bars reaching the right edge
// it goes before the bar, or inside it when the bar starts near 0.
const durPlace = (left, width) => (left + width <= 85 ? '' : left >= 15 ? ' before' : ' inside');
function durStyle(left, width) {
  const place = durPlace(left, width);
  if (place === '') return { left: `${left + width}%` };
  if (place === ' before') return { right: `${100 - left}%` };
  return { right: `${Math.max(0, 100 - left - width)}%` };
}

function spanLabel(s) {
  const a = Object.fromEntries(s.attributes);
  if (a['db.statement'] || a['db.query.text']) return a['db.query.text'] || a['db.statement'];
  if (a['url.full'] || a['http.url']) return `${a['http.request.method'] || a['http.method'] || ''} ${a['url.full'] || a['http.url']}`;
  return '';
}

export function Trace({ id }) {
  const [t, setT] = useState(null);
  const [error, setError] = useState(null);
  const [sel, setSel] = useState(null);
  useEffect(() => { api.trace(id).then(setT).catch((e) => setError(e.message)); }, [id]);

  const view = useMemo(() => {
    if (!t) return null;
    const { rows, kids } = order(t.spans);
    const self = selfTimes(rows, kids);
    let slowest = null;
    for (const s of rows) if (s.depth > 0 && (!slowest || self.get(s.span_id) > self.get(slowest))) slowest = s.span_id;
    return { rows, self, slowest };
  }, [t]);

  if (error) return <div class="card empty">Couldn’t load trace: {error}</div>;
  if (!t) return <div class="muted">Loading…</div>;
  const root = view.rows[0];
  const failed = t.spans.some((s) => s.error);
  const selected = view.rows.find((s) => s.span_id === sel);
  const services = [...new Set(t.spans.map((s) => s.service))];
  // Logs of this request: the trace ID is one searchable word.
  const logsHref = `/logs?q=${t.trace_id}&range=${Date.now() - t.start > 86400000 ? '7d' : '24h'}`;

  return (
    <>
      <div class="page-head">
        <Link href="/apm" class="muted">APM</Link><span class="muted">/</span>
        <h1 class="mono">{root.name}</h1>
        {failed ? <Badge kind="critical">Error</Badge> : <Badge kind="good">OK</Badge>}
        <span class="spacer" />
        <Link class="btn" href={logsHref}>View logs</Link>
      </div>
      <div class="facts">
        <span>Duration <b>{fmtMs(t.duration_ms / 1000)}</b></span>
        <span>Spans <b>{t.spans.length}</b></span>
        <span>Services <b>{services.join(', ')}</b></span>
        <span>Started <b>{new Date(t.start).toLocaleString()}</b></span>
        <span class="mono">Trace {t.trace_id}</span>
      </div>

      <div class="card waterfall" role="tree" aria-label="Spans of this trace">
        <div class="wf-head"><span>Span</span><span class="wf-scale"><span>0</span><span>{fmtMs(t.duration_ms / 2000)}</span><span>{fmtMs(t.duration_ms / 1000)}</span></span></div>
        {view.rows.map((s) => {
          const left = (s.offset_ms / t.duration_ms) * 100;
          const width = Math.max(0.3, (s.duration_ms / t.duration_ms) * 100);
          const detail = spanLabel(s);
          return (
            <button role="treeitem" aria-level={s.depth + 1} aria-selected={sel === s.span_id}
              class={`wf-row${sel === s.span_id ? ' on' : ''}${s.span_id === view.slowest ? ' slowest' : ''}`} onClick={() => setSel(sel === s.span_id ? null : s.span_id)}>
              <span class="wf-name" style={{ paddingLeft: `${8 + s.depth * 14}px` }}>
                {s.error && <span class="wf-err" title="error">!</span>}
                <span>{s.name}</span>
                {s.service !== root.service && <span class="tag">{s.service}</span>}
                {detail && <span class="muted wf-detail">{detail}</span>}
              </span>
              <span class="wf-track">
                <span class={`wf-bar k-${s.kind}${s.error ? ' err' : ''}`} style={{ left: `${left}%`, width: `${width}%` }} />
                <span class={`wf-dur num${durPlace(left, width)}`} style={durStyle(left, width)}>{fmtMs(s.duration_ms / 1000)}</span>
              </span>
            </button>
          );
        })}
      </div>
      <p class="muted small">Highlighted: the span with the most time of its own (excluding its children). Bars: blue = server, aqua = outgoing calls (DB, HTTP), grey = internal.</p>

      {selected && (
        <div class="card editor span-detail">
          <h2 class="mono">{selected.name}</h2>
          <div class="facts">
            <span>Kind <b>{selected.kind}</b></span>
            <span>Duration <b>{fmtMs(selected.duration_ms / 1000)}</b> (own time {fmtMs(view.self.get(selected.span_id) / 1000)})</span>
            <span>Starts at <b>+{fmtMs(selected.offset_ms / 1000)}</b></span>
            <span>Service <b>{selected.service}</b>{selected.host && ` on ${selected.host}`}</span>
          </div>
          {selected.error && <div class="callout critical"><b>Error:</b> {selected.status_message || 'span marked as failed'}</div>}
          <table>
            <tbody>
              {selected.attributes.map(([k, v]) => <tr><td class="muted mono">{k}</td><td class="mono wrap">{v}</td></tr>)}
              <tr><td class="muted mono">span_id</td><td class="mono">{selected.span_id}</td></tr>
              {selected.scope && <tr><td class="muted mono">instrumentation</td><td class="mono">{selected.scope}</td></tr>}
            </tbody>
          </table>
          {selected.events.length > 0 && <>
            <h2 style="margin-top:12px">Events</h2>
            {selected.events.map((e) => (
              <div class="event">
                <b>{e.name}</b> <span class="muted">at +{fmtMs(e.offset_ms / 1000)}</span>
                {e.attributes.map(([k, v]) => <pre class="lfull"><span class="muted">{k}: </span>{v}</pre>)}
              </div>
            ))}
          </>}
        </div>
      )}
    </>
  );
}
