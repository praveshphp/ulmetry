// Admin: the super-admin backend. Every organisation (plan, trial,
// suspension, deletion), plans and their limits, users, and the server's
// own health and backups.
import { useEffect, useState } from 'preact/hooks';
import { api } from '../api.js';
import { Badge } from '../components/Form.jsx';
import { fmtBytes, fmtDateTime } from '../format.js';
import { navigate } from '../router.jsx';
import { Server } from './Server.jsx';
import { AdminLaunch, AdminLegal, AdminProbes } from './AdminLaunch.jsx';
import { AdminLicense, AdminSelfHost } from './Licensing.jsx';
import { AdminGrowth, AdminWebsite } from './AdminGrowth.jsx';

export function Admin({ me, tab = 'orgs', onUnauthorized }) {
  // Licence tabs: "Licence" on a self-hosted server, "Self-hosted" (keys
  // sold to customers) on app.aivapour.com.
  const lic = me.licensing === 'guard' ? [['license', 'Licence']] : me.licensing === 'issuer' ? [['selfhost', 'Self-hosted']] : [];
  const tabs = [['orgs', 'Organisations'], ['plans', 'Plans'], ['users', 'Users'], ...lic, ['probes', 'Probes'], ['legal', 'Legal'], ['launch', 'Launch'], ['website', 'Website'], ['growth', 'Growth'], ['server', 'Server']];
  return (
    <>
      <div class="page-head"><h1>Admin</h1><span class="muted small">Everything on this server · <a href="/docs/" target="_blank" rel="noopener">User manual</a></span></div>
      <div class="tabs" role="tablist">
        {tabs.map(([k, l]) => (
          <button role="tab" aria-selected={tab === k} class={tab === k ? 'on' : ''} onClick={() => navigate(k === 'orgs' ? '/admin' : `/admin/${k}`)}>{l}</button>
        ))}
      </div>
      {tab === 'orgs' && <Orgs onUnauthorized={onUnauthorized} />}
      {tab === 'plans' && <Plans onUnauthorized={onUnauthorized} />}
      {tab === 'users' && <Users me={me} onUnauthorized={onUnauthorized} />}
      {tab === 'license' && me.licensing === 'guard' && <AdminLicense onUnauthorized={onUnauthorized} />}
      {tab === 'selfhost' && me.licensing === 'issuer' && <AdminSelfHost onUnauthorized={onUnauthorized} />}
      {tab === 'probes' && <AdminProbes onUnauthorized={onUnauthorized} />}
      {tab === 'legal' && <AdminLegal onUnauthorized={onUnauthorized} />}
      {tab === 'launch' && <AdminLaunch onUnauthorized={onUnauthorized} />}
      {tab === 'website' && <AdminWebsite onUnauthorized={onUnauthorized} />}
      {tab === 'growth' && <AdminGrowth onUnauthorized={onUnauthorized} />}
      {tab === 'server' && <Server onUnauthorized={onUnauthorized} embedded />}
    </>
  );
}

function useAct(reload) {
  const [msg, setMsg] = useState(null);
  const act = async (fn, ok) => {
    setMsg(null);
    try {
      const res = await fn();
      await reload();
      if (ok) setMsg({ kind: 'good', text: typeof ok === 'function' ? ok(res) : ok });
    } catch (e) {
      setMsg({ kind: 'critical', text: e.message });
    }
  };
  const view = msg && <div class={`callout ${msg.kind}`} role="status">{msg.text}</div>;
  return [act, view, setMsg];
}

function Search({ value, onInput, placeholder }) {
  return <input class="input search-input" type="search" placeholder={placeholder} value={value} onInput={(e) => onInput(e.target.value)} aria-label={placeholder} />;
}

// ---- Organisations ----

function Orgs({ onUnauthorized }) {
  const [q, setQ] = useState('');
  const [orgs, setOrgs] = useState(null);
  const [plans, setPlans] = useState([]);
  const [error, setError] = useState(null);
  const [deleting, setDeleting] = useState(null); // { id, slug, typed }
  const load = () => Promise.all([api.superOrgs(q), api.superPlans()])
    .then(([o, p]) => { setOrgs(o.orgs); setPlans(p.plans); setError(null); })
    .catch((e) => (e.message === 'not logged in' ? onUnauthorized() : setError(e.message)));
  useEffect(() => { const t = setTimeout(load, 200); return () => clearTimeout(t); }, [q]);
  const [act, msgView] = useAct(load);
  if (!orgs) return error ? <div class="card empty">{error}</div> : <div class="muted">Loading…</div>;
  const defaultPlan = plans.find((p) => p.default);

  return (
    <>
      {msgView}
      <div class="toolbar"><Search value={q} onInput={setQ} placeholder="Search name, slug or member email" /><span class="muted small">{orgs.length} shown</span></div>
      <div class="card table-card">
        <table class="data-table">
          <thead><tr><th>Organisation</th><th>Owner</th><th>Plan</th><th class="r">Members</th><th class="r">Hosts</th><th class="r">Today</th><th>Trial</th><th>Status</th><th /></tr></thead>
          <tbody>
            {orgs.map((o) => {
              const t = o.quota?.today || {};
              const trialOver = o.trial_ends_at && new Date(o.trial_ends_at) < new Date();
              return (
                <tr>
                  <td><b>{o.name}</b><div class="muted small mono">{o.slug} · #{o.id}</div></td>
                  <td class="muted">{o.owner || '–'}</td>
                  <td>
                    <select class="input inline" aria-label={`Plan of ${o.name}`} value={o.plan_id}
                      onChange={(e) => act(() => api.superUpdateOrg(o.id, { plan_id: Number(e.target.value) }), `${o.name}: plan changed.`)}>
                      <option value={0}>Default{defaultPlan ? ` (${defaultPlan.name})` : ' (no limits)'}</option>
                      {plans.map((p) => <option value={p.id}>{p.name}</option>)}
                    </select>
                  </td>
                  <td class="r num">{o.members}</td>
                  <td class="r num">{o.hosts}</td>
                  <td class="r small">{fmtBytes(t.log_bytes || 0)} logs<br />{(t.spans || 0).toLocaleString()} spans
                    {o.quota?.over?.length > 0 && <div class="text-critical">over: {o.quota.over.join(', ')}</div>}</td>
                  <td class="small">
                    {o.trial_ends_at ? <span class={trialOver ? 'text-critical' : ''}>{trialOver ? 'ended ' : 'until '}{fmtDateTime(o.trial_ends_at)}</span> : <span class="muted">–</span>}
                    <div><button class="btn ghost small-btn" onClick={() => act(() => api.superUpdateOrg(o.id, { extend_trial_days: 14 }), `${o.name}: trial extended by 14 days.`)}>+14 days</button></div>
                  </td>
                  <td>{o.suspended ? <><Badge kind="critical">Suspended</Badge><div class="muted small">{o.suspended}</div></> : <Badge kind="good">Active</Badge>}</td>
                  <td class="r">
                    {o.suspended
                      ? <button class="btn ghost" onClick={() => act(() => api.superUpdateOrg(o.id, { suspend: false }), `${o.name} resumed.`)}>Resume</button>
                      : <SuspendButton onSuspend={(reason) => act(() => api.superUpdateOrg(o.id, { suspend: true, reason }), `${o.name} suspended.`)} />}
                    {deleting?.id === o.id ? (
                      <span class="confirm">Type <code>{o.slug}</code>:
                        <input class="input inline" value={deleting.typed} onInput={(e) => setDeleting({ ...deleting, typed: e.target.value })} aria-label="Type the slug to confirm" />
                        <button class="btn danger" disabled={deleting.typed !== o.slug}
                          onClick={() => { setDeleting(null); act(() => api.superDeleteOrg(o.id, o.slug), (r) => r?.warning || `${o.name} and all its data deleted.`); }}>Delete</button>
                        <button class="btn ghost" onClick={() => setDeleting(null)}>Cancel</button>
                      </span>
                    ) : <button class="btn ghost" onClick={() => setDeleting({ id: o.id, typed: '' })}>Delete…</button>}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
      <p class="muted small">Suspended organisations and ended trials can still sign in and read their data, but nothing new is accepted and settings are read-only. Deleting removes every record and data file of the organisation; it can't be undone (except from a backup).</p>
    </>
  );
}

function SuspendButton({ onSuspend }) {
  const [open, setOpen] = useState(false);
  const [reason, setReason] = useState('');
  if (!open) return <button class="btn ghost" onClick={() => setOpen(true)}>Suspend…</button>;
  return (
    <span class="confirm">
      <input class="input inline" placeholder="Reason shown to the org" value={reason} onInput={(e) => setReason(e.target.value)} aria-label="Suspension reason" />
      <button class="btn danger" onClick={() => { setOpen(false); onSuspend(reason); }}>Suspend</button>
      <button class="btn ghost" onClick={() => setOpen(false)}>Cancel</button>
    </span>
  );
}

// ---- Plans ----

const GB = 1024 ** 3;
const emptyPlan = {
  id: 0, name: '', max_hosts: 0, samples_per_sec: 0, log_bytes_per_day: 0, spans_per_day: 0, max_checks: 0, min_check_seconds: 0, trial_days: 0, default: false,
  currency: 'usd', price_monthly: 0, price_per_host: 0, included_hosts: 0, price_per_log_gb: 0, included_log_gb: 0, price_per_million_spans: 0, included_million_spans: 0,
  metric_days: 0, log_days: 0, trace_days: 0,
};
const PRICE_FIELDS = ['price_monthly', 'price_per_host', 'price_per_log_gb', 'price_per_million_spans'];
const money = (cents, cur = 'usd') => (cents / 100).toLocaleString(undefined, { style: 'currency', currency: cur.toUpperCase() });
const priceSummary = (p) => [
  p.price_monthly && `${money(p.price_monthly, p.currency)}/mo`,
  p.price_per_host && `${money(p.price_per_host, p.currency)}/host`,
  p.price_per_log_gb && `${money(p.price_per_log_gb, p.currency)}/GB`,
  p.price_per_million_spans && `${money(p.price_per_million_spans, p.currency)}/M spans`,
].filter(Boolean).join(' + ') || 'Free';
const unlimited = (v, fmt = (x) => x.toLocaleString()) => (v ? fmt(v) : '∞');

function Plans({ onUnauthorized }) {
  const [plans, setPlans] = useState(null);
  const [error, setError] = useState(null);
  const [trial, setTrial] = useState(null); // plan being switched to a trial
  const [edit, setEdit] = useState(null);
  const load = () => api.superPlans().then((r) => { setPlans(r.plans); setError(null); })
    .catch((e) => (e.message === 'not logged in' ? onUnauthorized() : setError(e.message)));
  useEffect(() => { load(); }, []);
  const [act, msgView] = useAct(load);
  if (!plans) return error ? <div class="card empty">{error}</div> : <div class="muted">Loading…</div>;
  return (
    <>
      {msgView}
      <div class="card table-card">
        <div class="panel-head"><h2>Plans</h2><button class="btn primary" onClick={() => setEdit({ ...emptyPlan })}>New plan</button></div>
        {plans.length === 0 ? <p class="muted">No plans yet: every organisation runs without limits. Create one and make it the default to apply limits to new and existing organisations.</p> : (
          <table class="data-table">
            <thead><tr><th>Plan</th><th class="r">Hosts</th><th class="r">Samples/s</th><th class="r">Logs/day</th><th class="r">Spans/day</th><th class="r">Checks</th><th class="r">Min interval</th><th class="r">Trial</th><th>Kept (metrics/logs/traces)</th><th>Price</th><th class="r">Orgs</th><th /></tr></thead>
            <tbody>
              {plans.map((p) => (
                <tr>
                  <td><b>{p.name}</b>{p.default && <span class="tag">default</span>}</td>
                  <td class="r num">{unlimited(p.max_hosts)}</td>
                  <td class="r num">{unlimited(p.samples_per_sec)}</td>
                  <td class="r num">{unlimited(p.log_bytes_per_day, (v) => fmtBytes(v))}</td>
                  <td class="r num">{unlimited(p.spans_per_day)}</td>
                  <td class="r num">{unlimited(p.max_checks)}</td>
                  <td class="r num">{p.min_check_seconds ? `${p.min_check_seconds} s` : '–'}</td>
                  <td class="r num">{p.trial_days ? `${p.trial_days} d` : '–'}</td>
                  <td class="small num">{[p.metric_days, p.log_days, p.trace_days].map((d) => (d ? `${d} d` : 'max')).join(' / ')}</td>
                  <td class="small">{priceSummary(p)}</td>
                  <td class="r num">{p.orgs}</td>
                  <td class="r">
                    <button class="btn ghost" onClick={() => setEdit({ ...p })}>Edit</button>
                    {!priceSummary(p).startsWith('Free') ? null : <button class="btn ghost" onClick={() => setTrial(p)}>Make it a trial…</button>}
                    <button class="btn ghost" disabled={p.orgs > 0} title={p.orgs > 0 ? 'Move its organisations first' : undefined}
                      onClick={() => act(() => api.superDeletePlan(p.id), `${p.name} deleted.`)}>Delete</button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
      {trial && <TrialSwitch plan={trial} onCancel={() => setTrial(null)}
        onDone={(body) => act(async () => { const r = await api.superTrialSwitch(trial.id, body); setTrial(null); return r; },
          (r) => `${trial.name} is now a ${body.trial_days}-day trial. ${r.orgs} existing organisation${r.orgs === 1 ? '' : 's'} got a trial ending ${fmtDateTime(r.trial_ends_at)}.`)} />}
      {edit && <PlanEditor plan={edit} onCancel={() => setEdit(null)}
        onSave={(p) => act(async () => { const r = await api.superSavePlan(p); setEdit(null); return r; }, (r) => r?.warning || `${p.name} saved.`)} />}
    </>
  );
}

function PlanEditor({ plan, onSave, onCancel }) {
  // Prices are edited in currency units (19.00) and stored in cents.
  const [p, setP] = useState(() => {
    const start = { ...emptyPlan, ...plan, log_gb: plan.log_bytes_per_day ? +(plan.log_bytes_per_day / GB).toFixed(3) : 0 };
    PRICE_FIELDS.forEach((k) => { start[k] = (start[k] || 0) / 100; });
    return start;
  });
  const num = (k) => (e) => setP({ ...p, [k]: e.target.value === '' ? 0 : Number(e.target.value) });
  const field = (k, label, hint, step = 1) => (
    <label>{label}<input type="number" min="0" step={step} value={p[k]} onInput={num(k)} />{hint && <span class="field-hint">{hint}</span>}</label>
  );
  const submit = (e) => {
    e.preventDefault();
    const { log_gb, orgs, warning, ...rest } = p;
    PRICE_FIELDS.forEach((k) => { rest[k] = Math.round((rest[k] || 0) * 100); });
    onSave({ ...rest, log_bytes_per_day: Math.round(log_gb * GB) });
  };
  return (
    <form class="card editor" onSubmit={submit}>
      <h2>{plan.id ? `Edit ${plan.name}` : 'New plan'}</h2>
      <p class="muted small">0 means unlimited. Changes apply to every organisation on the plan within seconds.</p>
      <div class="form-grid">
        <label>Name<input required maxLength={60} value={p.name} onInput={(e) => setP({ ...p, name: e.target.value })} /></label>
        {field('max_hosts', 'Hosts')}
        {field('samples_per_sec', 'Metric samples per second', 'one host sends about 10–40')}
        {field('log_gb', 'Log GB per day', 'message text, UTC days', 0.001)}
        {field('spans_per_day', 'Trace spans per day')}
        {field('max_checks', 'Uptime checks')}
        {field('min_check_seconds', 'Shortest check interval (s)')}
        {field('trial_days', 'Trial days', 'used for new organisations when this is the default plan; data stops when it ends')}
      </div>
      <h3>Retention <span class="muted small">(days; 0 = as long as the server keeps data)</span></h3>
      <div class="form-grid">
        {field('metric_days', 'Metrics', 'raw data and rollups')}
        {field('log_days', 'Logs')}
        {field('trace_days', 'Traces')}
      </div>
      <h3>Prices <span class="muted small">(all 0 = a free plan; with a price, owners can buy it under Settings → Billing)</span></h3>
      <div class="form-grid">
        <label>Currency<input maxLength={3} value={p.currency} onInput={(e) => setP({ ...p, currency: e.target.value.toLowerCase() })} /><span class="field-hint">usd, eur, inr…</span></label>
        {field('price_monthly', 'Monthly fee', '', 0.01)}
        {field('price_per_host', 'Per host per month', '', 0.01)}
        {field('included_hosts', 'Hosts included')}
        {field('price_per_log_gb', 'Per GB of logs', '', 0.01)}
        {field('included_log_gb', 'Log GB included per month')}
        {field('price_per_million_spans', 'Per million spans', '', 0.01)}
        {field('included_million_spans', 'Million spans included per month')}
      </div>
      {plan.id > 0 && <p class="muted small">Changing a price creates new Stripe prices; existing subscriptions keep their old price until they subscribe again.</p>}
      <div class="check-row"><input id="pdef" type="checkbox" checked={p.default} onChange={(e) => setP({ ...p, default: e.target.checked })} /><label for="pdef">Default plan (new organisations, and those without a plan)</label></div>
      <div class="form-actions"><button class="btn primary" type="submit">Save plan</button><button class="btn ghost" type="button" onClick={onCancel}>Cancel</button></div>
    </form>
  );
}

// ---- Users ----

function Users({ me, onUnauthorized }) {
  const [q, setQ] = useState('');
  const [users, setUsers] = useState(null);
  const [error, setError] = useState(null);
  const [link, setLink] = useState(null);
  const load = () => api.superUsers(q).then((r) => { setUsers(r.users); setError(null); })
    .catch((e) => (e.message === 'not logged in' ? onUnauthorized() : setError(e.message)));
  useEffect(() => { const t = setTimeout(load, 200); return () => clearTimeout(t); }, [q]);
  const [act, msgView] = useAct(load);
  if (!users) return error ? <div class="card empty">{error}</div> : <div class="muted">Loading…</div>;
  return (
    <>
      {msgView}
      {link && <div class="callout good"><p>Password reset link for <b>{link.email}</b> (works once, for an hour). Send it to them privately:</p><pre class="mono wrap">{link.url}</pre></div>}
      <div class="toolbar"><Search value={q} onInput={setQ} placeholder="Search email" /><span class="muted small">{users.length} shown</span></div>
      <div class="card table-card">
        <table class="data-table">
          <thead><tr><th>Email</th><th class="r">Orgs</th><th>Email confirmed</th><th>Two-factor</th><th>Super-admin</th><th>Joined</th><th /></tr></thead>
          <tbody>
            {users.map((u) => {
              const self = u.id === me.user.id;
              return (
                <tr>
                  <td>{u.email}{self && <span class="tag">you</span>}</td>
                  <td class="r num">{u.orgs}</td>
                  <td>{u.verified ? 'Yes' : <button class="btn ghost small-btn" onClick={() => act(() => api.superUpdateUser(u.id, { verified: true }), `${u.email} marked as confirmed.`)}>Mark confirmed</button>}</td>
                  <td>{u.two_factor ? <>On <button class="btn ghost small-btn" onClick={() => act(() => api.superUpdateUser(u.id, { disable_2fa: true }), `Two-factor login turned off for ${u.email}.`)}>Turn off</button></> : <span class="muted">Off</span>}</td>
                  <td>
                    <input type="checkbox" checked={u.super_admin} disabled={self} aria-label={`Super-admin: ${u.email}`}
                      onChange={(e) => act(() => api.superUpdateUser(u.id, { super_admin: e.target.checked }), `${u.email}: ${e.target.checked ? 'now' : 'no longer'} a super-admin.`)} />
                  </td>
                  <td class="muted">{fmtDateTime(u.created_at)}</td>
                  <td class="r">
                    <button class="btn ghost" onClick={() => act(async () => { const r = await api.superResetLink(u.id); setLink({ email: u.email, url: r.link }); })}>Reset link</button>
                    {!self && <DeleteUser email={u.email} onDelete={() => act(() => api.superDeleteUser(u.id), `${u.email} deleted.`)} />}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
    </>
  );
}

function DeleteUser({ email, onDelete }) {
  const [asking, setAsking] = useState(false);
  if (!asking) return <button class="btn ghost" onClick={() => setAsking(true)}>Delete</button>;
  return (
    <span class="confirm">Delete {email}?
      <button class="btn danger" onClick={() => { setAsking(false); onDelete(); }}>Yes</button>
      <button class="btn ghost" onClick={() => setAsking(false)}>No</button>
    </span>
  );
}

// TrialSwitch turns a free plan into a trial (public launch): new
// organisations get the trial length, existing ones a notice period.
function TrialSwitch({ plan, onDone, onCancel }) {
  // 60-day trial at launch (docs/PLAN.md, "Hosted trial and free customers").
  const [f, setF] = useState({ trial_days: 60, notice_days: 30, offer: '' });
  const n = (k) => (e) => setF({ ...f, [k]: Number(e.target.value) });
  return (
    <form class="card editor" onSubmit={(e) => { e.preventDefault(); onDone(f); }}>
      <h2>Make {plan.name} a trial</h2>
      <p class="muted small">
        New organisations on {plan.name} get a trial of the length below. The {plan.orgs} organisation{plan.orgs === 1 ? '' : 's'} already
        on it without a subscription get a trial ending after the notice period. They see a banner with your offer, and owners get
        reminder emails 30, 7 and 1 days before the end (with SMTP set). When a trial ends, new data is no longer accepted until
        the organisation chooses a paid plan. Organisations that already have a trial keep it.
      </p>
      <div class="form-grid">
        <label>Trial for new organisations (days)<input type="number" min="1" max="365" required value={f.trial_days} onInput={n('trial_days')} /></label>
        <label>Notice for existing organisations (days)<input type="number" min="1" max="365" required value={f.notice_days} onInput={n('notice_days')} /></label>
      </div>
      <label class="field-label" for="offer">Upgrade offer (optional, shown in the banner and emails)</label>
      <input id="offer" class="input" maxLength={300} placeholder="e.g. Use code LAUNCH20 for 20% off your first 3 months." value={f.offer} onInput={(e) => setF({ ...f, offer: e.target.value })} />
      <div class="form-actions"><button class="btn primary" type="submit">Make it a trial</button><button class="btn ghost" type="button" onClick={onCancel}>Cancel</button></div>
    </form>
  );
}
