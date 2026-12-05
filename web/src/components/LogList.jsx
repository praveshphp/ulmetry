// A list of log entries: time, level, host, service, message. Click a row
// to expand it (full message, parsed fields, source).
import { useState } from 'preact/hooks';
import { Link } from '../router.jsx';

const levelLabel = { error: 'Error', warn: 'Warn', info: 'Info', debug: 'Debug' };

export function LevelBadge({ level }) {
  // Error/warn use the reserved status colours, always with a text label.
  return <span class={`lvl lvl-${level || 'none'}`}>{levelLabel[level] || '—'}</span>;
}

export function fmtLogTime(ms, withDate) {
  const d = new Date(ms);
  const time = d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false });
  const milli = String(d.getMilliseconds()).padStart(3, '0');
  const date = withDate ? `${d.toLocaleDateString([], { month: 'short', day: 'numeric' })} ` : '';
  return `${date}${time}.${milli}`;
}

export function LogList({ entries, showHost = true, withDate = false, highlight }) {
  const [open, setOpen] = useState(null);
  if (!entries.length) return null;
  return (
    <div class={`loglist${showHost ? '' : ' nohost'}`} role="list">
      {entries.map((e) => {
        const key = e.ts_ns + e.host_id + e.source + e.message.length;
        const isOpen = open === key;
        return (
          <div class={`logrow${isOpen ? ' open' : ''}`} role="listitem" key={key}>
            <button class="logline" aria-expanded={isOpen} onClick={() => setOpen(isOpen ? null : key)}>
              <span class="ltime num">{fmtLogTime(e.ts, withDate)}</span>
              <LevelBadge level={e.level} />
              {showHost && <span class="lhost">{e.host}</span>}
              <span class="lsvc">{e.service}</span>
              <span class="lmsg">{highlight ? highlightText(firstLine(e.message), highlight) : firstLine(e.message)}</span>
            </button>
            {isOpen && <LogDetail e={e} />}
          </div>
        );
      })}
    </div>
  );
}

// Field names apps commonly use for the OpenTelemetry trace ID.
const traceFields = ['trace_id', 'traceId', 'traceid', 'trace.id', 'otelTraceID'];

// traceIdOf returns a log entry's trace ID (32 hex chars) if it has one.
function traceIdOf(e) {
  for (const k of traceFields) {
    const v = e.fields?.[k];
    if (v && /^[0-9a-fA-F]{32}$/.test(v)) return v.toLowerCase();
  }
  return '';
}

function LogDetail({ e }) {
  const fields = Object.entries(e.fields || {});
  const traceId = traceIdOf(e);
  return (
    <div class="logdetail">
      {traceId && <Link class="btn" href={`/traces/${traceId}`} style="float:right">View trace</Link>}
      <pre class="lfull">{e.message}</pre>
      <dl class="lfields">
        <dt>source</dt><dd>{e.source}</dd>
        <dt>host</dt><dd>{e.host}</dd>
        {fields.map(([k, v]) => (<><dt>{k}</dt><dd>{v}</dd></>))}
        <dt>timestamp</dt><dd class="num">{new Date(e.ts).toISOString()} ({e.ts_ns} ns)</dd>
      </dl>
    </div>
  );
}

const firstLine = (s) => {
  const i = s.indexOf('\n');
  return i < 0 ? s : `${s.slice(0, i)} …`;
};

// highlightText marks search words in a line (case-insensitive).
function highlightText(text, words) {
  if (!words.length) return text;
  const re = new RegExp(`(${words.map((w) => w.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).join('|')})`, 'gi');
  return text.split(re).map((part, i) => (i % 2 === 1 ? <mark>{part}</mark> : part));
}
