// Alerts: what's firing now, rules, notification channels, silences and
// history, as tabs (the tab is kept in the URL: /alerts?tab=rules).
import { useEffect, useState } from 'preact/hooks';
import { api } from '../api.js';
import { Badge, Check, Num, Select, Text, useForm } from '../components/Form.jsx';
import { fmtAgo, fmtDateTime, fmtSpan } from '../format.js';
import { DeleteButton } from './CheckDetail.jsx';

const TABS = [['active', 'Firing now'], ['rules', 'Rules'], ['channels', 'Channels'], ['silences', 'Silences'], ['history', 'History']];
const sev = { critical: ['critical', 'Critical'], warning: ['warning', 'Warning'] };

export function Alerts({ onUnauthorized }) {
  const [tab, setTab] = useState(() => new URLSearchParams(location.search).get('tab') || 'active');
  const pick = (t) => { setTab(t); history.replaceState(null, '', t === 'active' ? '/alerts' : `/alerts?tab=${t}`); };
  // Shared lookups for the editors.
  const [lookups, setLookups] = useState({ channels: [], hosts: [], checks: [], rules: [] });
  const reloadLookups = () => Promise.all([api.channels(), api.hosts(), api.checks(), api.rules()])
    .then(([c, h, k, r]) => setLookups({ channels: c.channels, emailOn: c.email_enabled, hosts: h.hosts, checks: k.checks, rules: r.rules }))
    .catch((e) => e.message === 'not logged in' && onUnauthorized());
  useEffect(() => { reloadLookups(); }, []);

  return (
    <>
      <div class="page-head"><h1>Alerts</h1></div>
      <div class="tabs" role="tablist">
        {TABS.map(([k, label]) => (
          <button role="tab" aria-selected={tab === k} class={tab === k ? 'on' : ''} onClick={() => pick(k)}>{label}</button>
        ))}
      </div>
      {tab === 'active' && <Active />}
      {tab === 'rules' && <Rules lookups={lookups} onChange={reloadLookups} />}
      {tab === 'channels' && <Channels lookups={lookups} onChange={reloadLookups} />}
      {tab === 'silences' && <Silences lookups={lookups} />}
      {tab === 'history' && <History />}
    </>
  );
}

// ---- firing now ----

export function useActiveAlerts(intervalMs = 15000) {
  const [alerts, setAlerts] = useState(null);
  useEffect(() => {
    let timer;
    const load = () => api.activeAlerts().then((r) => setAlerts(r.alerts)).catch(() => {})
      .finally(() => { timer = setTimeout(load, intervalMs); });
    load();
    return () => clearTimeout(timer);
  }, []);
  return alerts;
}

function Active() {
  const alerts = useActiveAlerts();
  if (!alerts) return <div class="muted">Loading…</div>;
  if (alerts.length === 0) return <div class="card empty"><p><b>All clear.</b></p><p class="muted">No alert is firing or pending.</p></div>;
  return (
    <div class="card table-card">
      <table>
        <thead><tr><th>State</th><th>Rule</th><th>Details</th><th>Since</th></tr></thead>
        <tbody>
          {alerts.map((a) => (
            <tr>
              <td>{a.state === 'firing' ? <Badge kind={sev[a.severity]?.[0]}>{sev[a.severity]?.[1]}</Badge> : <Badge kind="unknown">Pending</Badge>}</td>
              <td>{a.rule}</td>
              <td class="wrap">{a.summary}</td>
              <td class="muted">{fmtSpan(a.fired_at || a.since)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

// ---- rules ----

const KINDS = [
  { value: 'metric', label: 'Metric threshold' }, { value: 'host_down', label: 'Host down' },
  { value: 'log', label: 'Log match' }, { value: 'uptime', label: 'Uptime check down' }, { value: 'tls', label: 'TLS certificate expiry' },
  { value: 'apm', label: 'APM (errors / latency)' }, { value: 'container', label: 'Container' },
];
const APM_METRICS = { error_rate: 'Error rate (5xx %)', p95: 'p95 latency', p99: 'p99 latency', p50: 'Median latency', rps: 'Requests per second' };
const METRICS = [
  ['system_cpu_usage_percent', 'CPU usage %'], ['system_memory_used_percent', 'Memory used %'],
  ['system_filesystem_used_percent', 'Disk used % (per mount)'], ['system_swap_used_percent', 'Swap used %'],
  ['system_load1', 'Load (1 min)'], ['system_disk_busy_percent', 'Disk busy %'],
  ['system_network_receive_bytes_per_second', 'Network in (bytes/s)'], ['system_network_transmit_bytes_per_second', 'Network out (bytes/s)'],
  ['agent_check_up', 'Local check up (1 = up)'], ['container_memory_used_bytes', 'Container memory (bytes)'],
];
const defaultConfig = {
  metric: { metric: 'system_cpu_usage_percent', op: '>', threshold: 90 },
  host_down: { minutes: 2 }, log: { text: '', threshold: 10, window_seconds: 300 }, uptime: {}, tls: { days: 14 },
  apm: { metric: 'error_rate', op: '>', threshold: 5, min_rps: 0.1 },
  container: { metric: 'restarts', threshold: 3, window_minutes: 10 },
};

function describeAPM(c) {
  const unit = c.metric === 'error_rate' ? '%' : c.metric === 'rps' ? ' req/s' : ' ms';
  const where = c.route ? `${c.service || 'any service'} ${c.method || ''} ${c.route}` : c.service || 'any service';
  return `${APM_METRICS[c.metric] || c.metric} ${c.op} ${c.threshold}${unit} on ${where}`;
}

function describeContainer(c) {
  if (c.metric === 'restarts') return `more than ${c.threshold ?? 3} restarts in ${c.window_minutes || 10} min`;
  return c.metric === 'unhealthy' ? 'health check failing' : 'container not running';
}

function describeRule(r, lookups) {
  const c = r.config || {};
  const host = (id) => lookups.hosts.find((h) => h.id === id)?.hostname || `host ${id}`;
  switch (r.kind) {
    case 'metric': return c.query ? `query: ${c.query} ${c.op} ${c.threshold}` :
      `${METRICS.find((m) => m[0] === c.metric)?.[1] || c.metric} ${c.op} ${c.threshold}${c.host_id ? ` on ${host(c.host_id)}` : ' on any host'}`;
    case 'host_down': return `no data for ${c.minutes} min`;
    case 'log': return `more than ${c.threshold} lines${c.text ? ` matching “${c.text}”` : ''} in ${Math.round((c.window_seconds || 300) / 60)} min`;
    case 'uptime': return c.check_ids?.length ? `${c.check_ids.length} checks` : 'any check';
    case 'tls': return `expires within ${c.days} days`;
    case 'apm': return describeAPM(c);
    case 'container': return describeContainer(c);
  }
  return '';
}

function Rules({ lookups, onChange }) {
  const [editing, setEditing] = useState(null); // rule object, or {} for new
  const rules = lookups.rules;
  return (
    <>
      <div class="toolbar">
        <span class="muted small">Every rule is checked every 30 s. Notifications go to the rule's channels.</span>
        <span class="spacer" />
        {!editing && <button class="btn primary" onClick={() => setEditing({})}>Add rule</button>}
      </div>
      {editing && <RuleEditor rule={editing.id ? editing : null} lookups={lookups}
        onDone={() => { setEditing(null); onChange(); }} />}
      <div class="card table-card">
        <table>
          <thead><tr><th>Rule</th><th>Condition</th><th>For</th><th>Severity</th><th>Channels</th><th /></tr></thead>
          <tbody>
            {rules.map((r) => (
              <tr class={r.enabled ? '' : 'disabled'}>
                <td>{r.name}{!r.enabled && <span class="tag">off</span>}</td>
                <td class="wrap muted">{describeRule(r, lookups)}</td>
                <td class="muted">{r.for_seconds ? `${r.for_seconds / 60} min` : '–'}</td>
                <td><Badge kind={sev[r.severity][0]}>{sev[r.severity][1]}</Badge></td>
                <td>{r.channel_ids.length === 0 ? <span class="text-warning small">none — history only</span>
                  : r.channel_ids.map((id) => lookups.channels.find((c) => c.id === id)?.name).filter(Boolean).join(', ')}</td>
                <td class="r"><button class="btn ghost" onClick={() => setEditing(r)}>Edit</button></td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </>
  );
}

function RuleEditor({ rule, lookups, onDone }) {
  const [f, set, setF] = useForm(rule ? { ...rule, config: { ...rule.config } } :
    { name: '', kind: 'metric', config: defaultConfig.metric, for_seconds: 300, repeat_seconds: 0, severity: 'warning', enabled: true, channel_ids: [] });
  const [error, setError] = useState(null);
  const cfg = f.config;
  const setCfg = (k) => (v) => setF((o) => ({ ...o, config: { ...o.config, [k]: v } }));
  const filterText = Object.entries(cfg.filter || {}).map(([k, v]) => `${k}=${v}`).join(', ');
  const parseFilter = (s) => Object.fromEntries(s.split(',').map((p) => p.split('=').map((x) => x.trim())).filter((p) => p[0] && p[1] !== undefined));

  const save = async (e) => {
    e.preventDefault();
    setError(null);
    const body = { name: f.name, kind: f.kind, config: f.config, for_seconds: Number(f.for_seconds) || 0,
      repeat_seconds: Number(f.repeat_seconds) || 0, severity: f.severity, enabled: f.enabled, channel_ids: f.channel_ids };
    try {
      rule ? await api.updateRule(rule.id, body) : await api.createRule(body);
      onDone();
    } catch (err) { setError(err.message); }
  };
  const hostOptions = [{ value: '0', label: 'Any host' }, ...lookups.hosts.map((h) => ({ value: String(h.id), label: h.hostname }))];

  return (
    <form class="card editor" onSubmit={save}>
      <h2>{rule ? 'Edit rule' : 'New rule'}</h2>
      <div class="grid">
        <Text label="Name" value={f.name} onInput={set('name')} required placeholder="Disk almost full" />
        <Select label="Type" value={f.kind} onChange={(k) => setF((o) => ({ ...o, kind: k, config: { ...defaultConfig[k] } }))} options={KINDS} />
        <Select label="Severity" value={f.severity} onChange={set('severity')} options={[{ value: 'warning', label: 'Warning' }, { value: 'critical', label: 'Critical' }]} />
      </div>
      <div class="grid">
        {f.kind === 'metric' && <>
          <Select label="Metric" value={cfg.metric} onChange={setCfg('metric')} options={METRICS.map(([v, l]) => ({ value: v, label: l }))} />
          <Select label="Condition" value={cfg.op} onChange={setCfg('op')} options={['>', '>=', '<', '<='].map((o) => ({ value: o, label: o }))} />
          <Num label="Threshold" value={cfg.threshold} onInput={setCfg('threshold')} step="any" />
          <Select label="Host" value={String(cfg.host_id || 0)} onChange={(v) => setCfg('host_id')(Number(v) || undefined)} options={hostOptions} />
          <Text label="Label filter (optional)" value={filterText} onInput={(v) => setCfg('filter')(parseFilter(v))} placeholder="mountpoint=/" hint="comma-separated key=value" />
        </>}
        {f.kind === 'host_down' && <Num label="No data for (minutes)" value={cfg.minutes} onInput={setCfg('minutes')} min="1" />}
        {f.kind === 'log' && <>
          <Text label="Log text" value={cfg.text} onInput={setCfg('text')} placeholder='"PHP Fatal error"' hint='words, or "exact phrase"' />
          <Text label="Service (optional)" value={cfg.service || ''} onInput={setCfg('service')} placeholder="php" />
          <Select label="Level" value={cfg.level || ''} onChange={setCfg('level')} options={[{ value: '', label: 'Any' }, ...['error', 'warn', 'info', 'debug'].map((l) => ({ value: l, label: l }))]} />
          <Num label="More than (lines)" value={cfg.threshold} onInput={setCfg('threshold')} min="0" />
          <Num label="Within (minutes)" value={Math.round((cfg.window_seconds || 300) / 60)} onInput={(v) => setCfg('window_seconds')(Number(v) * 60)} min="1" max="60" />
        </>}
        {f.kind === 'tls' && <Num label="Expires within (days)" value={cfg.days} onInput={setCfg('days')} min="1" max="365" />}
        {f.kind === 'apm' && <>
          <Select label="Measure" value={cfg.metric} onChange={setCfg('metric')} options={Object.entries(APM_METRICS).map(([v, l]) => ({ value: v, label: l }))} />
          <Select label="Condition" value={cfg.op} onChange={setCfg('op')} options={['>', '>=', '<', '<='].map((o) => ({ value: o, label: o }))} />
          <Num label={cfg.metric === 'error_rate' ? 'Threshold (%)' : cfg.metric === 'rps' ? 'Threshold (req/s)' : 'Threshold (ms)'} value={cfg.threshold} onInput={setCfg('threshold')} step="any" />
          <Text label="Service (optional)" value={cfg.service || ''} onInput={setCfg('service')} placeholder="any service" />
          <Text label="Route (optional)" value={cfg.route || ''} onInput={setCfg('route')} placeholder="/checkout" hint="as shown on the APM page" />
          <Num label="Ignore below (req/s)" value={cfg.min_rps ?? 0.05} onInput={setCfg('min_rps')} step="any" min="0" hint="so quiet endpoints can't trigger it" />
        </>}
        {f.kind === 'container' && <>
          <Select label="When" value={cfg.metric} onChange={setCfg('metric')} options={[
            { value: 'restarts', label: 'Restarting too often' }, { value: 'unhealthy', label: 'Health check failing' }, { value: 'not_running', label: 'Not running' }]} />
          {cfg.metric === 'restarts' && <>
            <Num label="More than (restarts)" value={cfg.threshold ?? 3} onInput={setCfg('threshold')} min="0" />
            <Num label="Within (minutes)" value={cfg.window_minutes || 10} onInput={setCfg('window_minutes')} min="1" />
          </>}
          <Text label="Container name (optional)" value={cfg.container || ''} onInput={setCfg('container')} placeholder="any container" />
          <Select label="Host" value={String(cfg.host_id || 0)} onChange={(v) => setCfg('host_id')(Number(v) || undefined)} options={hostOptions} />
        </>}
        {(f.kind === 'uptime' || f.kind === 'tls') && lookups.checks.length > 0 && (
          <div class="field wide">
            <span class="field-label">Checks (none selected = all)</span>
            <div class="checks-row">
              {lookups.checks.map((c) => (
                <Check label={c.name} checked={(cfg.check_ids || []).includes(c.id)}
                  onChange={(on) => setCfg('check_ids')(on ? [...(cfg.check_ids || []), c.id] : (cfg.check_ids || []).filter((x) => x !== c.id))} />
              ))}
            </div>
          </div>
        )}
      </div>
      <div class="grid">
        <Num label="Only after (minutes)" value={f.for_seconds / 60} onInput={(v) => set('for_seconds')(Number(v) * 60)} min="0" hint="condition must hold this long" />
        <Num label="Remind every (minutes)" value={f.repeat_seconds / 60} onInput={(v) => set('repeat_seconds')(Number(v) * 60)} min="0" hint="0 = no reminders; at least 5" />
      </div>
      <div class="field wide">
        <span class="field-label">Notify</span>
        {lookups.channels.length === 0 ? <span class="muted small">No channels yet — add one in the Channels tab.</span> : (
          <div class="checks-row">
            {lookups.channels.map((c) => (
              <Check label={`${c.name} (${c.kind})`} checked={f.channel_ids.includes(c.id)}
                onChange={(on) => set('channel_ids')(on ? [...f.channel_ids, c.id] : f.channel_ids.filter((x) => x !== c.id))} />
            ))}
          </div>
        )}
      </div>
      <Check label="Enabled" checked={f.enabled} onChange={set('enabled')} />
      {error && <div class="error" role="alert">{error}</div>}
      <div class="actions">
        <button class="btn primary" type="submit">Save</button>
        <button class="btn ghost" type="button" onClick={onDone}>Cancel</button>
        <span class="spacer" />
        {rule && <DeleteButton onConfirm={async () => { await api.deleteRule(rule.id); onDone(); }} />}
      </div>
    </form>
  );
}

// ---- channels ----

const CHANNEL_KINDS = [
  { value: 'telegram', label: 'Telegram' }, { value: 'email', label: 'Email' }, { value: 'slack', label: 'Slack' },
  { value: 'discord', label: 'Discord' }, { value: 'webhook', label: 'Webhook (JSON)' },
];

function Channels({ lookups, onChange }) {
  const [editing, setEditing] = useState(null);
  const [tests, setTests] = useState({});
  const test = async (c) => {
    setTests((t) => ({ ...t, [c.id]: { running: true } }));
    const r = await api.testChannel(c.id).catch((e) => ({ ok: false, error: e.message }));
    setTests((t) => ({ ...t, [c.id]: r }));
  };
  return (
    <>
      <div class="toolbar">
        <span class="muted small">Secrets are stored encrypted and shown only as their last characters.</span>
        <span class="spacer" />
        {!editing && <button class="btn primary" onClick={() => setEditing({})}>Add channel</button>}
      </div>
      {editing && <ChannelEditor channel={editing.id ? editing : null} emailOn={lookups.emailOn} onDone={() => { setEditing(null); onChange(); }} />}
      {lookups.channels.length === 0 && !editing ? <div class="card empty muted">No channels yet. Add Telegram, email, Slack, Discord or a webhook.</div> : (
        <div class="card table-card">
          <table>
            <thead><tr><th>Name</th><th>Type</th><th>Destination</th><th>Test</th><th /></tr></thead>
            <tbody>
              {lookups.channels.map((c) => {
                const t = tests[c.id];
                return (
                  <tr>
                    <td>{c.name}</td>
                    <td class="muted">{c.kind}</td>
                    <td class="muted mono">{c.config.chat_id ? `chat ${c.config.chat_id}` : c.config.to?.join(', ') || c.config.webhook_url || c.config.url}</td>
                    <td>
                      <button class="btn" onClick={() => test(c)}>Send test</button>
                      {t && <span class={`small ${t.running ? 'muted' : t.ok ? 'text-good' : 'text-critical'}`}> {t.running ? 'sending…' : t.ok ? '✓ sent' : `✗ ${t.error}`}</span>}
                    </td>
                    <td class="r"><button class="btn ghost" onClick={() => setEditing(c)}>Edit</button></td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </>
  );
}

function ChannelEditor({ channel, emailOn, onDone }) {
  const [f, set, setF] = useForm(channel ? { name: channel.name, kind: channel.kind, config: { ...channel.config } } : { name: '', kind: 'telegram', config: {} });
  const [error, setError] = useState(null);
  const setCfg = (k) => (v) => setF((o) => ({ ...o, config: { ...o.config, [k]: v } }));
  const save = async (e) => {
    e.preventDefault();
    setError(null);
    try {
      channel ? await api.updateChannel(channel.id, { name: f.name, config: f.config }) : await api.createChannel(f);
      onDone();
    } catch (err) { setError(err.message); }
  };
  const c = f.config;
  return (
    <form class="card editor" onSubmit={save}>
      <h2>{channel ? 'Edit channel' : 'New channel'}</h2>
      <div class="grid">
        <Text label="Name" value={f.name} onInput={set('name')} required placeholder="Ops on Telegram" />
        {!channel && <Select label="Type" value={f.kind} onChange={(k) => setF((o) => ({ ...o, kind: k, config: {} }))} options={CHANNEL_KINDS} />}
        {f.kind === 'telegram' && <>
          <Text label="Bot token" value={c.bot_token} onInput={setCfg('bot_token')} placeholder="123456:ABC…" hint="from @BotFather" />
          <Text label="Chat ID" value={c.chat_id} onInput={setCfg('chat_id')} placeholder="-1001234567890" hint="add the bot to the chat first" />
        </>}
        {f.kind === 'email' && <Text label="Recipients" value={(c.to || []).join(', ')} onInput={(v) => setCfg('to')(v.split(',').map((x) => x.trim()).filter(Boolean))}
          placeholder="ops@example.com, me@example.com" hint={emailOn ? 'comma-separated' : 'Email is not configured on this server (ULM_SMTP_HOST)'} />}
        {(f.kind === 'slack' || f.kind === 'discord') && <Text label="Webhook URL" value={c.webhook_url} onInput={setCfg('webhook_url')} placeholder="https://hooks.slack.com/services/…" />}
        {f.kind === 'webhook' && <Text label="URL" value={c.url} onInput={setCfg('url')} placeholder="https://example.com/ulmetry-hook" />}
      </div>
      {f.kind === 'webhook' && c.secret && <p class="small muted">Signing secret: <code class="mono">{c.secret}</code> — verify <code>X-Ulmetry-Signature: sha256=HMAC(secret, body)</code>.</p>}
      {error && <div class="error" role="alert">{error}</div>}
      <div class="actions">
        <button class="btn primary" type="submit">Save</button>
        <button class="btn ghost" type="button" onClick={onDone}>Cancel</button>
        <span class="spacer" />
        {channel && <DeleteButton onConfirm={async () => { await api.deleteChannel(channel.id); onDone(); }} />}
      </div>
    </form>
  );
}

// ---- silences ----

function Silences({ lookups }) {
  const [list, setList] = useState(null);
  const [f, set] = useForm({ rule_id: '0', host_id: '0', minutes: '60', reason: '' });
  const [error, setError] = useState(null);
  const load = () => api.silences().then((r) => setList(r.silences)).catch((e) => setError(e.message));
  useEffect(() => { load(); }, []);
  const add = async (e) => {
    e.preventDefault();
    setError(null);
    try {
      await api.createSilence({ rule_id: Number(f.rule_id), host_id: Number(f.host_id), minutes: Number(f.minutes), reason: f.reason });
      load();
    } catch (err) { setError(err.message); }
  };
  const ruleName = (id) => (id ? lookups.rules.find((r) => r.id === id)?.name || `rule ${id}` : 'All rules');
  const hostName = (id) => (id ? lookups.hosts.find((h) => h.id === id)?.hostname || `host ${id}` : 'all hosts');
  return (
    <>
      <form class="card editor" onSubmit={add}>
        <h2>Silence notifications</h2>
        <p class="muted small">During maintenance: alerts still show here and in history, but no messages are sent.</p>
        <div class="grid">
          <Select label="Rule" value={f.rule_id} onChange={set('rule_id')} options={[{ value: '0', label: 'All rules' }, ...lookups.rules.map((r) => ({ value: String(r.id), label: r.name }))]} />
          <Select label="Host" value={f.host_id} onChange={set('host_id')} options={[{ value: '0', label: 'All hosts' }, ...lookups.hosts.map((h) => ({ value: String(h.id), label: h.hostname }))]} />
          <Select label="For" value={f.minutes} onChange={set('minutes')} options={[['30', '30 minutes'], ['60', '1 hour'], ['120', '2 hours'], ['240', '4 hours'], ['1440', '1 day'], ['10080', '1 week']].map(([v, l]) => ({ value: v, label: l }))} />
          <Text label="Reason" value={f.reason} onInput={set('reason')} placeholder="Server upgrade" />
        </div>
        {error && <div class="error">{error}</div>}
        <div class="actions"><button class="btn primary" type="submit">Silence</button></div>
      </form>
      {list && list.length > 0 && (
        <div class="card table-card">
          <table>
            <thead><tr><th>Scope</th><th>From</th><th>Until</th><th>Reason</th><th>By</th><th /></tr></thead>
            <tbody>
              {list.map((s) => (
                <tr>
                  <td>{ruleName(s.rule_id)} on {hostName(s.host_id)}</td>
                  <td>{fmtDateTime(s.starts_at)}</td><td>{fmtDateTime(s.ends_at)}</td>
                  <td class="muted">{s.reason}</td><td class="muted">{s.created_by}</td>
                  <td class="r"><button class="btn ghost" onClick={async () => { await api.deleteSilence(s.id); load(); }}>End now</button></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </>
  );
}

// ---- history ----

const eventBadge = { firing: ['critical', 'Fired'], resolved: ['good', 'Resolved'], reminder: ['warning', 'Reminder'] };

function History() {
  const [events, setEvents] = useState([]);
  const [next, setNext] = useState(0);
  const [loaded, setLoaded] = useState(false);
  const load = (before = 0) => api.alertHistory(before).then((r) => {
    setEvents((old) => (before ? [...old, ...r.events] : r.events));
    setNext(r.next_before);
    setLoaded(true);
  });
  useEffect(() => { load(); }, []);
  if (!loaded) return <div class="muted">Loading…</div>;
  if (events.length === 0) return <div class="card empty muted">No alerts yet.</div>;
  return (
    <div class="card table-card">
      <table>
        <thead><tr><th>When</th><th>Event</th><th>Rule</th><th>Details</th></tr></thead>
        <tbody>
          {events.map((e) => (
            <tr>
              <td class="muted" title={e.at}>{fmtAgo(e.at)}</td>
              <td><Badge kind={eventBadge[e.event][0]}>{eventBadge[e.event][1]}</Badge>{e.silenced && <span class="tag">silenced</span>}</td>
              <td>{e.rule}</td>
              <td class="wrap muted">{e.summary}</td>
            </tr>
          ))}
        </tbody>
      </table>
      {next > 0 && <div class="more"><button class="btn" onClick={() => load(next)}>Load older</button></div>}
    </div>
  );
}
