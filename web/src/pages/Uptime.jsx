// Uptime: every check with its status, response time and uptime %, an
// "Add check" editor with a Test button, and the public status page setting.
import { useEffect, useState } from 'preact/hooks';
import { api } from '../api.js';
import { Badge, Check, Num, Select, Text, useForm } from '../components/Form.jsx';
import { fmtAgo, fmtMs, fmtSpan } from '../format.js';
import { Link, navigate } from '../router.jsx';

export const checkStatus = {
  up: ['good', 'Up'], down: ['critical', 'Down'], unknown: ['unknown', 'Pending'], paused: ['unknown', 'Paused'],
};

const pct = (v) => (v == null ? '–' : `${v >= 99.995 ? '100' : v.toFixed(2)}%`);

export function tlsDays(iso) {
  if (!iso) return null;
  return Math.floor((new Date(iso) - Date.now()) / 86400000);
}

export function Uptime({ onUnauthorized }) {
  const [checks, setChecks] = useState(null);
  const [error, setError] = useState(null);
  const [adding, setAdding] = useState(false);
  const [refresh, setRefresh] = useState(0);

  useEffect(() => {
    let timer;
    const load = () => api.checks()
      .then((r) => { setChecks(r.checks); setError(null); })
      .catch((e) => (e.message === 'not logged in' ? onUnauthorized() : setError(e.message)))
      .finally(() => { timer = setTimeout(load, 15000); });
    load();
    return () => clearTimeout(timer);
  }, [refresh]);

  if (!checks) return error ? <div class="card empty">Couldn’t load checks: {error}</div> : <div class="muted">Loading…</div>;
  const down = checks.filter((c) => c.status === 'down').length;

  return (
    <>
      <div class="page-head">
        <h1>Uptime</h1>
        <span class="muted small">{checks.length} checks{down > 0 && <> · <b class="text-critical">{down} down</b></>}</span>
        <span class="spacer" />
        {!adding && <button class="btn primary" onClick={() => setAdding(true)}>Add check</button>}
      </div>
      {error && <div class="error">{error}</div>}
      {adding && (
        <CheckEditor onCancel={() => setAdding(false)}
          onSaved={() => { setAdding(false); setRefresh((n) => n + 1); }} />
      )}
      {checks.length === 0 && !adding ? (
        <div class="card empty"><p><b>No checks yet.</b></p><p class="muted">Add an HTTP, TCP or ping check to watch a website or a port.</p></div>
      ) : (
        <div class="card table-card">
          <table>
            <thead><tr><th>Status</th><th>Name</th><th>Target</th><th class="r">Response</th><th class="r">24 h</th><th class="r">30 days</th><th class="r">TLS</th><th>Checked</th></tr></thead>
            <tbody>
              {checks.map((c) => {
                const [kind, label] = checkStatus[c.status] || checkStatus.unknown;
                const days = tlsDays(c.tls_expiry);
                return (
                  <tr class="clickable" onClick={() => navigate(`/uptime/${c.id}`)}>
                    <td><Badge kind={kind}>{label}{c.status === 'down' && c.down_since ? ` ${fmtSpan(c.down_since)}` : ''}</Badge></td>
                    <td><Link href={`/uptime/${c.id}`}>{c.name}</Link>{c.public && <span class="tag">public</span>}</td>
                    <td class="muted mono">{c.kind.toUpperCase()} {c.target}</td>
                    <td class="r">{c.last_at ? fmtMs(c.last_duration_ms / 1000) : '–'}</td>
                    <td class="r">{pct(c.uptime_24h)}</td>
                    <td class="r">{pct(c.uptime_30d)}</td>
                    <td class="r">{days == null ? '–' : <span class={days < 14 ? 'text-warning' : ''}>{days} d</span>}</td>
                    <td class="muted">{c.last_at ? fmtAgo(c.last_at) : 'not yet'}</td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
      <StatusPageSettings />
    </>
  );
}

const emptyCheck = {
  name: '', kind: 'http', target: 'https://', interval_seconds: 60, timeout_seconds: 10, http_method: 'GET',
  expected_status: '200-399', keyword: '', follow_redirects: true, failures_to_alert: 2, public: false, enabled: true,
};

// CheckEditor creates (no `check`) or edits a check.
export function CheckEditor({ check, onSaved, onCancel }) {
  const [f, set] = useForm(check ? { ...emptyCheck, ...check } : emptyCheck);
  const [test, setTest] = useState(null);
  const [error, setError] = useState(null);
  const [busy, setBusy] = useState(false);

  const body = () => {
    const { id, status, last_at, last_duration_ms, last_error, status_code, tls_expiry, down_since, uptime_24h, uptime_30d, ...rest } = f;
    return rest;
  };
  const save = async (e) => {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      const saved = check ? await api.updateCheck(check.id, body()) : await api.createCheck(body());
      onSaved(saved);
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy(false);
    }
  };
  const runTest = async () => {
    setTest({ running: true });
    try {
      setTest(await api.testCheck({ ...body(), name: f.name || 'test' }));
    } catch (err) {
      setTest({ ok: false, error: err.message });
    }
  };
  const placeholder = { http: 'https://example.com/health', tcp: 'db.example.com:3306', ping: 'example.com' }[f.kind];

  return (
    <form class="card editor" onSubmit={save}>
      <h2>{check ? 'Edit check' : 'New check'}</h2>
      <div class="grid">
        <Text label="Name" value={f.name} onInput={set('name')} required placeholder="Shop homepage" />
        <Select label="Type" value={f.kind} onChange={(v) => { set('kind')(v); set('target')(v === 'http' ? 'https://' : ''); }}
          options={[{ value: 'http', label: 'HTTP(S)' }, { value: 'tcp', label: 'TCP port' }, { value: 'ping', label: 'Ping (ICMP)' }]} />
        <Text label={f.kind === 'http' ? 'URL' : f.kind === 'tcp' ? 'Host:port' : 'Host'} value={f.target} onInput={set('target')} required placeholder={placeholder} />
        <Select label="Every" value={String(f.interval_seconds)} onChange={(v) => set('interval_seconds')(Number(v))}
          options={[30, 60, 120, 300].map((s) => ({ value: String(s), label: s < 60 ? `${s} seconds` : `${s / 60} minute${s > 60 ? 's' : ''}` }))} />
        <Num label="Timeout (s)" value={f.timeout_seconds} onInput={set('timeout_seconds')} min="1" max="30" />
        <Num label="Down after failures" value={f.failures_to_alert} onInput={set('failures_to_alert')} min="1" max="10" hint="in a row" />
        {f.kind === 'http' && (
          <>
            <Text label="Expected status" value={f.expected_status} onInput={set('expected_status')} hint='e.g. 200-399 or 200,301' />
            <Text label="Must contain (optional)" value={f.keyword} onInput={set('keyword')} placeholder="Add to cart" />
            <Select label="Method" value={f.http_method} onChange={set('http_method')} options={[{ value: 'GET', label: 'GET' }, { value: 'HEAD', label: 'HEAD' }]} />
          </>
        )}
      </div>
      <div class="checks-row">
        {f.kind === 'http' && <Check label="Follow redirects" checked={f.follow_redirects} onChange={set('follow_redirects')} />}
        <Check label="Show on public status page" checked={f.public} onChange={set('public')} />
        <Check label="Enabled" checked={f.enabled} onChange={set('enabled')} />
      </div>
      {test && (
        <div class={`test-result ${test.running ? '' : test.ok ? 'ok' : 'fail'}`} role="status">
          {test.running ? 'Testing…' : test.ok
            ? <>✓ Works: {test.status_code ? `HTTP ${test.status_code}, ` : ''}{fmtMs(test.duration_ms / 1000)}{test.tls_expiry ? `, certificate valid for ${tlsDays(test.tls_expiry)} days` : ''}</>
            : <>✗ {test.error}</>}
        </div>
      )}
      {error && <div class="error" role="alert">{error}</div>}
      <div class="actions">
        <button class="btn primary" type="submit" disabled={busy}>{busy ? 'Saving…' : 'Save'}</button>
        <button class="btn" type="button" onClick={runTest}>Test</button>
        <button class="btn ghost" type="button" onClick={onCancel}>Cancel</button>
      </div>
    </form>
  );
}

function StatusPageSettings() {
  const [p, setP] = useState(null);
  const [msg, setMsg] = useState('');
  useEffect(() => { api.statusPage().then(setP).catch(() => {}); }, []);
  if (!p) return null;
  const save = async (patch) => {
    const next = { ...p, ...patch };
    setP(next);
    try {
      setP(await api.setStatusPage({ enabled: next.enabled, title: next.title }));
      setMsg('Saved');
    } catch (e) {
      setMsg(e.message);
    }
  };
  return (
    <div class="card editor">
      <h2>Public status page</h2>
      <p class="muted small">Shows the name and status of checks marked “public” — never their addresses. No login needed.</p>
      <div class="checks-row">
        <Check label="Enable public status page" checked={p.enabled} onChange={(v) => save({ enabled: v })} />
        {p.enabled && <a href={p.path} target="_blank" rel="noopener">{location.origin}{p.path} ↗</a>}
      </div>
      <div class="grid">
        <Text label="Page title" value={p.title} onInput={(v) => setP({ ...p, title: v })} placeholder="Service status" onBlur={() => save({})} />
      </div>
      {msg && <span class="muted small">{msg}</span>}
      {p.shared_url && p.enabled && <p class="small">Also at <a href={p.shared_url} target="_blank" rel="noopener">{p.shared_url} ↗</a></p>}
      {p.custom && <CustomDomain info={p.custom} onChange={(custom) => setP({ ...p, custom })} />}
    </div>
  );
}

// CustomDomain puts the status page on the org's own name, e.g.
// status.example.com, verified by a DNS record.
function CustomDomain({ info, onChange }) {
  const [domain, setDomain] = useState(info.domain || '');
  const [msg, setMsg] = useState(null);
  const [busy, setBusy] = useState(false);
  const run = async (fn, ok) => {
    setBusy(true);
    setMsg(null);
    try {
      onChange(await fn());
      if (ok) setMsg({ kind: 'good', text: ok });
    } catch (e) {
      setMsg({ kind: 'critical', text: e.message });
    } finally {
      setBusy(false);
    }
  };
  return (
    <div class="custom-domain">
      <h3>Your own domain</h3>
      <form class="inline-form" onSubmit={(e) => { e.preventDefault(); run(() => api.setStatusDomain(domain), domain ? 'Saved. Now add the DNS record below.' : 'Removed.'); }}>
        <input class="input" placeholder="status.example.com" value={domain} onInput={(e) => setDomain(e.target.value)} aria-label="Status page domain" />
        <button class="btn" type="submit" disabled={busy || domain === (info.domain || '')}>{domain || !info.domain ? 'Save' : 'Remove'}</button>
      </form>
      {info.domain && (info.verified ? (
        <p><Badge kind="good">Verified</Badge> Your status page is at <a href={info.url} target="_blank" rel="noopener">{info.url} ↗</a>. The certificate is issued automatically on the first visit.</p>
      ) : (
        <div class="dns-help">
          <p>Add <b>one</b> of these DNS records at your DNS provider, then press Verify:</p>
          <table class="data-table">
            <thead><tr><th>Type</th><th>Name</th><th>Value</th></tr></thead>
            <tbody>
              {info.cname_target && <tr><td>CNAME</td><td class="mono">{info.domain}</td><td class="mono">{info.cname_target}</td></tr>}
              <tr><td>TXT</td><td class="mono">{info.txt_name}</td><td class="mono">{info.txt_value}</td></tr>
            </tbody>
          </table>
          {!info.cname_target && <p class="muted small">The TXT record proves the domain is yours; point the domain at this server yourself (A record or reverse proxy).</p>}
          <button class="btn primary" disabled={busy} onClick={() => run(() => api.verifyStatusDomain(), 'Verified.')}>{busy ? 'Checking…' : 'Verify'}</button>
        </div>
      ))}
      {msg && <div class={`callout `} role="status">{msg.text}</div>}
    </div>
  );
}
