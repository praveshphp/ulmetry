// Settings: the open organisation (name, 2FA rule, plan and usage), its
// members and invites, API keys, and the user's own account (password and
// two-factor login).
import { useEffect, useState } from 'preact/hooks';
import { api } from '../api.js';
import { Badge } from '../components/Form.jsx';
import { fmtBytes, fmtDateTime } from '../format.js';
import { navigate } from '../router.jsx';
import { SelfHostTab } from './Licensing.jsx';

const ROLES = [['owner', 'Owner'], ['admin', 'Admin'], ['viewer', 'Viewer']];
const roleLabel = Object.fromEntries(ROLES);

export function Settings({ me, tab = 'org', onMe, onUnauthorized }) {
  const canWrite = me.user.role === 'owner' || me.user.role === 'admin';
  // Self-hosted licence keys are sold on app.aivapour.com, to owners.
  const selfHost = me.licensing === 'issuer' && me.user.role === 'owner';
  const tabs = [['org', 'Organisation'], ['members', 'Members'], ...(canWrite ? [['keys', 'API keys']] : []), ['billing', 'Billing'],
    ...(selfHost ? [['selfhost', 'Self-hosted']] : []), ['account', 'My account']];
  const noOrg = !me.org;
  return (
    <>
      <div class="page-head"><h1>Settings</h1>{me.org && <span class="muted small">{me.org.name}</span>}</div>
      <div class="tabs" role="tablist">
        {tabs.map(([k, l]) => (
          <button role="tab" aria-selected={tab === k} class={tab === k ? 'on' : ''} disabled={noOrg && k !== 'account'}
            onClick={() => navigate(k === 'org' ? '/settings' : `/settings/${k}`)}>{l}</button>
        ))}
      </div>
      {tab === 'org' && !noOrg && <OrgTab me={me} onMe={onMe} onUnauthorized={onUnauthorized} />}
      {tab === 'members' && !noOrg && <MembersTab me={me} canWrite={canWrite} onUnauthorized={onUnauthorized} />}
      {tab === 'keys' && canWrite && <KeysTab onUnauthorized={onUnauthorized} />}
      {tab === 'billing' && !noOrg && <BillingTab me={me} onUnauthorized={onUnauthorized} />}
      {tab === 'selfhost' && selfHost && !noOrg && <SelfHostTab me={me} onUnauthorized={onUnauthorized} />}
      {tab === 'account' && <AccountTab me={me} onMe={onMe} />}
    </>
  );
}

// useLoad fetches data and offers a reload; 401 logs out.
function useLoad(fn, onUnauthorized) {
  const [data, setData] = useState(null);
  const [error, setError] = useState(null);
  const load = () => fn().then((d) => { setData(d); setError(null); })
    .catch((e) => (e.message === 'not logged in' ? onUnauthorized?.() : setError(e.message)));
  useEffect(() => { load(); }, []);
  return [data, error, load];
}

// Copyable shows a value with a Copy button (keys, invite links).
function Copyable({ value }) {
  const [copied, setCopied] = useState(false);
  const copy = () => navigator.clipboard?.writeText(value).then(() => { setCopied(true); setTimeout(() => setCopied(false), 1500); });
  return (
    <div class="code"><button type="button" class="btn ghost copy" onClick={copy}>{copied ? 'Copied' : 'Copy'}</button><pre>{value}</pre></div>
  );
}

// ConfirmButton asks for a second click instead of a browser dialog.
function ConfirmButton({ label, question, onConfirm, disabled }) {
  const [asking, setAsking] = useState(false);
  if (!asking) return <button class="btn ghost" disabled={disabled} onClick={() => setAsking(true)}>{label}</button>;
  return (
    <span class="confirm">{question}
      <button class="btn danger" onClick={() => { setAsking(false); onConfirm(); }}>Yes</button>
      <button class="btn ghost" onClick={() => setAsking(false)}>No</button>
    </span>
  );
}

// ---- Organisation ----

function limitText(used, max, fmt = (v) => v.toLocaleString()) {
  return max ? `${fmt(used)} of ${fmt(max)}` : `${fmt(used)} (no limit)`;
}

function Meter({ label, used, max, fmt }) {
  const pct = max ? Math.min(100, (used / max) * 100) : 0;
  const kind = pct >= 100 ? 'critical' : pct >= 80 ? 'warning' : '';
  return (
    <div class="usage-row">
      <span class="usage-label">{label}</span>
      <span class="track" role="img" aria-label={`${label}: ${limitText(used, max, fmt)}`}>{max > 0 && <span class={`fill ${kind}`} style={{ width: `${pct}%` }} />}</span>
      <span class="usage-val">{limitText(used, max, fmt)}</span>
    </div>
  );
}

function OrgTab({ me, onMe, onUnauthorized }) {
  const [org, error, reload] = useLoad(api.org, onUnauthorized);
  const [name, setName] = useState(null);
  const [msg, setMsg] = useState(null);
  const owner = me.user.role === 'owner';
  if (!org) return error ? <div class="card empty">{error}</div> : <div class="muted">Loading…</div>;
  const q = org.quota || { plan: {}, today: {} };
  const p = q.plan || {};
  const today = q.today || {};

  const save = async (patch) => {
    setMsg(null);
    try {
      await api.updateOrg(patch);
      await reload();
      onMe(await api.me());
      setMsg({ kind: 'good', text: 'Saved.' });
    } catch (e) {
      setMsg({ kind: 'critical', text: e.message });
    }
  };

  return (
    <>
      {msg && <div class={`callout ${msg.kind}`} role="status">{msg.text}</div>}
      <div class="card editor">
        <h2>Organisation</h2>
        <label class="field-label" for="orgname">Name</label>
        <form class="inline-form" onSubmit={(e) => { e.preventDefault(); save({ name: name ?? org.name }); }}>
          <input id="orgname" class="input" value={name ?? org.name} disabled={!owner} onInput={(e) => setName(e.target.value)} maxLength={100} />
          {owner && <button class="btn" type="submit" disabled={name === null || name === org.name}>Rename</button>}
        </form>
        <p class="muted small">Slug <code>{org.slug}</code> · created {fmtDateTime(org.created_at)}</p>
        <div class="check-row">
          <input id="req2fa" type="checkbox" checked={org.require_2fa} disabled={!owner} onChange={(e) => save({ require_2fa: e.target.checked })} />
          <label for="req2fa">Require two-factor login for every member</label>
        </div>
        <p class="muted small">Members without it can only open their account page until they set it up.{owner && !me.user.two_factor && ' Switch it on for your own account first.'}</p>
      </div>

      <div class="card editor">
        <h2>Plan and usage {p.name && <span class="tag">{p.name}</span>}</h2>
        {q.blocked && <div class="callout critical">{q.blocked}</div>}
        {org.trial_ends_at && <p>Free trial {new Date(org.trial_ends_at) > new Date() ? 'ends' : 'ended'} <b>{fmtDateTime(org.trial_ends_at)}</b>.</p>}
        <Meter label="Hosts" used={org.hosts} max={p.max_hosts} />
        <Meter label="Uptime checks" used={org.checks} max={p.max_checks} />
        <Meter label="Logs today" used={today.log_bytes || 0} max={p.log_bytes_per_day} fmt={(v) => fmtBytes(v)} />
        <Meter label="Spans today" used={today.spans || 0} max={p.spans_per_day} />
        <p class="muted small">
          Metrics: {p.samples_per_sec ? `up to ${p.samples_per_sec.toLocaleString()} samples/s` : 'no rate limit'}
          {p.min_check_seconds ? ` · checks every ${p.min_check_seconds} s or slower` : ''}. Daily limits reset at midnight UTC.
          {(today.dropped_samples || today.dropped_log_bytes || today.dropped_spans) ? ' Data over a limit is dropped.' : ''}
        </p>
        {org.usage.length > 0 && (
          <table class="data-table">
            <thead><tr><th>Day (UTC)</th><th class="r">Samples</th><th class="r">Logs</th><th class="r">Spans</th><th class="r">Dropped</th></tr></thead>
            <tbody>
              {[...org.usage].reverse().slice(0, 14).map((u) => {
                const d = String(u.day);
                const dropped = [u.dropped_samples && `${u.dropped_samples.toLocaleString()} samples`, u.dropped_log_bytes && fmtBytes(u.dropped_log_bytes), u.dropped_spans && `${u.dropped_spans.toLocaleString()} spans`].filter(Boolean).join(', ');
                return (
                  <tr>
                    <td>{`${d.slice(0, 4)}-${d.slice(4, 6)}-${d.slice(6)}`}</td>
                    <td class="r num">{u.samples.toLocaleString()}</td>
                    <td class="r num">{fmtBytes(u.log_bytes)}</td>
                    <td class="r num">{u.spans.toLocaleString()}</td>
                    <td class={`r ${dropped ? 'text-critical' : 'muted'}`}>{dropped || '–'}</td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        )}
      </div>
      <Retention ret={org.retention} />
      <Scrubbing flags={org.scrub} owner={owner} onSave={(scrub) => save({ scrub })} />
      {me.can_create_orgs && <NewOrg onMe={onMe} />}
      {owner && <DeleteOrg org={org} />}
    </>
  );
}

// Retention shows how long this org's data is kept (server limits capped
// by the plan).
function Retention({ ret }) {
  if (!ret) return null;
  const d = (n) => (n >= 365 ? `${Math.round(n / 365 * 10) / 10} year${n >= 730 ? 's' : ''}` : `${Math.round(n * 10) / 10} day${n === 1 ? '' : 's'}`);
  return (
    <div class="card editor">
      <h2>Data retention</h2>
      <table class="data-table">
        <tbody>
          <tr><td>Metrics</td><td>{d(ret.metrics_days)}{ret.metrics_raw_days < ret.metrics_days && <span class="muted small"> (full 10-second detail for {d(ret.metrics_raw_days)}, then 1-minute and 1-hour averages)</span>}</td></tr>
          <tr><td>Logs</td><td>{d(ret.logs_days)}</td></tr>
          <tr><td>Traces</td><td>{d(ret.traces_days)}</td></tr>
        </tbody>
      </table>
      <p class="muted small">Older data is deleted automatically, within about an hour. Set by your plan.</p>
    </div>
  );
}

// Scrub flags (internal/scrub).
const SCRUB = [
  [1, 'Email addresses', 'name@example.com → [email]'],
  [2, 'IP addresses', '203.0.113.7, 2001:db8::1 → [ip]'],
  [4, 'Tokens and keys', 'Bearer and Basic credentials, JWTs, API keys (Stripe, GitHub, AWS…), password=… and api_key=… values, long hex secrets → [token]'],
  [8, 'Card numbers', 'payment card numbers (checksum-verified) → [card]'],
];

function Scrubbing({ flags, owner, onSave }) {
  return (
    <div class="card editor">
      <h2>Log scrubbing</h2>
      <p class="muted small">Removes personal data and secrets from log lines and trace attributes as they arrive, before anything is stored. Data already stored is not changed. Trace IDs, span IDs and routes are never scrubbed.</p>
      <div class="scrub-list">
        {SCRUB.map(([bit, label, hint]) => (
          <div class="check-row">
            <input id={`scrub${bit}`} type="checkbox" checked={(flags & bit) !== 0} disabled={!owner}
              onChange={(e) => onSave(e.target.checked ? flags | bit : flags & ~bit)} />
            <label for={`scrub${bit}`}>{label} <span class="muted small">{hint}</span></label>
          </div>
        ))}
      </div>
      {!owner && <p class="muted small">Only owners can change this.</p>}
    </div>
  );
}

// DeleteOrg deletes the open organisation and all its data (owners only).
function DeleteOrg({ org }) {
  const [open, setOpen] = useState(false);
  const [f, setF] = useState({ confirm: '', password: '' });
  const [error, setError] = useState(null);
  const submit = async (e) => {
    e.preventDefault();
    setError(null);
    try {
      await api.deleteOrg(f.confirm, f.password);
      location.href = '/'; // reload: the org is gone
    } catch (err) {
      setError(err.message);
    }
  };
  return (
    <div class="card editor danger-zone">
      <h2>Delete this organisation</h2>
      <p class="muted small">Deletes {org.name}, its members' access, keys, checks, alerts, dashboards and all its metrics, logs and traces. This can't be undone. Cancel any subscription under Billing first.</p>
      {!open ? <button class="btn ghost" onClick={() => setOpen(true)}>Delete organisation…</button> : (
        <form class="form-grid narrow" onSubmit={submit}>
          <label>Type <code>{org.slug}</code> to confirm<input value={f.confirm} onInput={(e) => setF({ ...f, confirm: e.target.value })} required /></label>
          <label>Your password<input type="password" autocomplete="current-password" value={f.password} onInput={(e) => setF({ ...f, password: e.target.value })} required /></label>
          <div class="form-actions">
            <button class="btn danger" type="submit" disabled={f.confirm !== org.slug || !f.password}>Delete {org.name} for good</button>
            <button class="btn ghost" type="button" onClick={() => setOpen(false)}>Cancel</button>
          </div>
          {error && <div class="error" role="alert">{error}</div>}
        </form>
      )}
    </div>
  );
}

function NewOrg({ onMe }) {
  const [name, setName] = useState('');
  const [error, setError] = useState(null);
  const create = async (e) => {
    e.preventDefault();
    try {
      onMe(await api.createOrg(name));
      setName('');
      navigate('/welcome');
    } catch (err) {
      setError(err.message);
    }
  };
  return (
    <div class="card editor">
      <h2>New organisation</h2>
      <p class="muted small">A separate space with its own hosts, keys, members and data. You'll be its owner.</p>
      <form class="inline-form" onSubmit={create}>
        <input class="input" placeholder="Name" value={name} onInput={(e) => setName(e.target.value)} maxLength={100} required aria-label="New organisation name" />
        <button class="btn" type="submit">Create</button>
      </form>
      {error && <div class="error" role="alert">{error}</div>}
    </div>
  );
}

// ---- Members ----

// What the signed-in user may do to a member with role `target`.
const canManage = (actor, target) => actor === 'owner' || (actor === 'admin' && target !== 'owner');

function MembersTab({ me, canWrite, onUnauthorized }) {
  const [data, error, reload] = useLoad(api.members, onUnauthorized);
  const [msg, setMsg] = useState(null);
  const [inv, setInv] = useState({ email: '', role: 'viewer' });
  const [link, setLink] = useState(null);
  const act = async (fn, ok) => {
    setMsg(null);
    try {
      await fn();
      await reload();
      if (ok) setMsg({ kind: 'good', text: ok });
    } catch (e) {
      setMsg({ kind: 'critical', text: e.message });
    }
  };
  if (!data) return error ? <div class="card empty">{error}</div> : <div class="muted">Loading…</div>;
  const myRole = me.user.role;
  const invite = (e) => {
    e.preventDefault();
    act(async () => {
      const res = await api.invite(inv.email, inv.role);
      setLink(res.emailed ? null : { email: res.invite.email, url: res.invite.link });
      setInv({ email: '', role: inv.role });
      setMsg({ kind: 'good', text: res.emailed ? `Invitation emailed to ${res.invite.email}.` : `Invitation created for ${res.invite.email}.` });
    });
  };
  return (
    <>
      {msg && <div class={`callout ${msg.kind}`} role="status">{msg.text}</div>}
      <div class="card table-card">
        <h2>Members</h2>
        <table class="data-table">
          <thead><tr><th>Email</th><th>Role</th><th>Two-factor</th><th>Since</th><th /></tr></thead>
          <tbody>
            {data.members.map((m) => {
              const self = m.user_id === me.user.id;
              const editable = canWrite && !self && canManage(myRole, m.role);
              return (
                <tr>
                  <td>{m.email}{self && <span class="tag">you</span>}</td>
                  <td>
                    {editable ? (
                      <select class="input inline" aria-label={`Role of ${m.email}`} value={m.role}
                        onChange={(e) => act(() => api.setMemberRole(m.user_id, e.target.value), 'Role changed.')}>
                        {ROLES.filter(([r]) => myRole === 'owner' || r !== 'owner').map(([r, l]) => <option value={r}>{l}</option>)}
                      </select>
                    ) : roleLabel[m.role]}
                  </td>
                  <td>{m.two_factor ? <Badge kind="good">On</Badge> : <span class="muted">Off</span>}</td>
                  <td class="muted">{fmtDateTime(m.since)}</td>
                  <td class="r">
                    {self ? <ConfirmButton label="Leave" question="Leave this organisation?" onConfirm={() => act(async () => { await api.removeMember(m.user_id); location.assign('/'); })} />
                      : editable && <ConfirmButton label="Remove" question={`Remove ${m.email}?`} onConfirm={() => act(() => api.removeMember(m.user_id), 'Member removed.')} />}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
        <p class="muted small"><b>Owners</b> manage everything, including members and the organisation. <b>Admins</b> change settings, checks, alerts and keys. <b>Viewers</b> only look.</p>
      </div>

      {canWrite && (
        <div class="card editor">
          <h2>Invite someone</h2>
          <form class="inline-form" onSubmit={invite}>
            <input class="input" type="email" placeholder="name@example.com" required value={inv.email} onInput={(e) => setInv({ ...inv, email: e.target.value })} aria-label="Email to invite" />
            <select class="input inline" value={inv.role} onChange={(e) => setInv({ ...inv, role: e.target.value })} aria-label="Role">
              {ROLES.filter(([r]) => myRole === 'owner' || r !== 'owner').map(([r, l]) => <option value={r}>{l}</option>)}
            </select>
            <button class="btn primary" type="submit">Invite</button>
          </form>
          {!data.email_on && <p class="muted small">This server can't send email: copy the link and send it yourself.</p>}
          {link && <><p class="small">Invitation link for <b>{link.email}</b> (works for 7 days):</p><Copyable value={link.url} /></>}
          {data.invites.length > 0 && (
            <table class="data-table">
              <thead><tr><th>Pending invitation</th><th>Role</th><th>Invited by</th><th>Expires</th><th /></tr></thead>
              <tbody>
                {data.invites.map((i) => (
                  <tr>
                    <td>{i.email}</td><td>{roleLabel[i.role]}</td><td class="muted">{i.invited_by || '–'}</td>
                    <td class="muted">{fmtDateTime(i.expires_at)}</td>
                    <td class="r"><ConfirmButton label="Withdraw" question="Withdraw?" onConfirm={() => act(() => api.deleteInvite(i.id), 'Invitation withdrawn.')} /></td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </div>
      )}
    </>
  );
}

// ---- API keys ----

function KeysTab({ onUnauthorized }) {
  const [data, error, reload] = useLoad(api.keys, onUnauthorized);
  const [form, setForm] = useState({ name: '', kind: 'ingest' });
  const [created, setCreated] = useState(null);
  const [msg, setMsg] = useState(null);
  if (!data) return error ? <div class="card empty">{error}</div> : <div class="muted">Loading…</div>;
  const create = async (e) => {
    e.preventDefault();
    setMsg(null);
    try {
      setCreated(await api.createKey(form.name, form.kind));
      setForm({ ...form, name: '' });
      reload();
    } catch (err) {
      setMsg(err.message);
    }
  };
  const revoke = async (id) => {
    try {
      await api.revokeKey(id);
      if (created?.id === id) setCreated(null);
      reload();
    } catch (err) {
      setMsg(err.message);
    }
  };
  return (
    <>
      {msg && <div class="callout critical" role="alert">{msg}</div>}
      {created && (
        <div class="callout good">
          <p><b>New {created.kind} key “{created.name}”.</b> Copy it now: it is shown only once.</p>
          <Copyable value={created.key} />
        </div>
      )}
      <div class="card editor">
        <h2>Create a key</h2>
        <form class="inline-form" onSubmit={create}>
          <input class="input" placeholder="Name, e.g. web servers" required maxLength={100} value={form.name} onInput={(e) => setForm({ ...form, name: e.target.value })} aria-label="Key name" />
          <select class="input inline" value={form.kind} onChange={(e) => setForm({ ...form, kind: e.target.value })} aria-label="Key type">
            <option value="ingest">Ingest (agents, OpenTelemetry)</option>
            <option value="read">Read (API)</option>
          </select>
          <button class="btn primary" type="submit">Create key</button>
        </form>
        <p class="muted small"><b>Ingest keys</b> can only send data. <b>Read keys</b> can only read it, with <code>Authorization: Bearer &lt;key&gt;</code> on the API (see docs/api.md).</p>
      </div>
      <div class="card table-card">
        <h2>Active keys</h2>
        {data.keys.length === 0 ? <p class="muted">No keys yet.</p> : (
          <table class="data-table">
            <thead><tr><th>Name</th><th>Type</th><th>Key</th><th>Created</th><th>Last used</th><th /></tr></thead>
            <tbody>
              {data.keys.map((k) => (
                <tr>
                  <td>{k.name}</td>
                  <td>{k.kind === 'ingest' ? 'Ingest' : 'Read'}</td>
                  <td class="mono">{k.prefix}…</td>
                  <td class="muted">{fmtDateTime(k.created_at)}</td>
                  <td class="muted">{k.last_used_at ? fmtDateTime(k.last_used_at) : 'never'}</td>
                  <td class="r"><ConfirmButton label="Revoke" question="Revoke? Senders using it stop working." onConfirm={() => revoke(k.id)} /></td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </>
  );
}

// ---- My account ----

function AccountTab({ me, onMe }) {
  return (
    <>
      <div class="card editor">
        <h2>My account</h2>
        <p>{me.user.email}{me.user.super_admin && <span class="tag">super-admin</span>}</p>
        <PasswordForm />
      </div>
      <TwoFactor me={me} onMe={onMe} />
      <DeleteAccount me={me} />
    </>
  );
}

// DeleteAccount deletes the user's own login. Organisations where they are
// the only member go with it; the server refuses while they are the last
// owner of an organisation that has other members.
function DeleteAccount({ me }) {
  const [open, setOpen] = useState(false);
  const [password, setPassword] = useState('');
  const [error, setError] = useState(null);
  const submit = async (e) => {
    e.preventDefault();
    setError(null);
    try {
      await api.deleteAccount(password);
      location.href = '/';
    } catch (err) {
      setError(err.message);
    }
  };
  return (
    <div class="card editor danger-zone">
      <h2>Delete my account</h2>
      <p class="muted small">Deletes the login {me.user.email}. Organisations where you are the only member are deleted with all their data; in the others you simply stop being a member. This can't be undone.</p>
      {!open ? <button class="btn ghost" onClick={() => setOpen(true)}>Delete my account…</button> : (
        <form class="form-grid narrow" onSubmit={submit}>
          <label>Your password<input type="password" autocomplete="current-password" value={password} onInput={(e) => setPassword(e.target.value)} required /></label>
          <div class="form-actions">
            <button class="btn danger" type="submit" disabled={!password}>Delete my account for good</button>
            <button class="btn ghost" type="button" onClick={() => setOpen(false)}>Cancel</button>
          </div>
          {error && <div class="error" role="alert">{error}</div>}
        </form>
      )}
    </div>
  );
}

function PasswordForm() {
  const [f, setF] = useState({ current: '', next: '' });
  const [msg, setMsg] = useState(null);
  const submit = async (e) => {
    e.preventDefault();
    try {
      await api.changePassword(f.current, f.next);
      setF({ current: '', next: '' });
      setMsg({ kind: 'good', text: 'Password changed. Your other devices were signed out.' });
    } catch (err) {
      setMsg({ kind: 'critical', text: err.message });
    }
  };
  return (
    <form class="form-grid narrow" onSubmit={submit}>
      <label>Current password<input type="password" autocomplete="current-password" required value={f.current} onInput={(e) => setF({ ...f, current: e.target.value })} /></label>
      <label>New password (8+ characters)<input type="password" autocomplete="new-password" minLength={8} required value={f.next} onInput={(e) => setF({ ...f, next: e.target.value })} /></label>
      <div class="form-actions"><button class="btn" type="submit">Change password</button></div>
      {msg && <div class={`callout ${msg.kind}`} role="status">{msg.text}</div>}
    </form>
  );
}

function TwoFactor({ me, onMe }) {
  const [step, setStep] = useState('idle'); // idle | password | scan | codes | disable | regen
  const [password, setPassword] = useState('');
  const [code, setCode] = useState('');
  const [setup, setSetup] = useState(null);
  const [codes, setCodes] = useState(null);
  const [left, setLeft] = useState(null);
  const [error, setError] = useState(null);
  const on = me.user.two_factor;
  useEffect(() => { if (on) api.twoFactor().then((s) => setLeft(s.recovery_codes_left)).catch(() => {}); }, [on, codes]);

  const run = async (fn) => {
    setError(null);
    try { await fn(); } catch (err) { setError(err.message); }
  };
  const reset = () => { setStep('idle'); setPassword(''); setCode(''); setSetup(null); setError(null); };

  return (
    <div class="card editor">
      <h2>Two-factor login {on ? <Badge kind="good">On</Badge> : <Badge kind="unknown">Off</Badge>}</h2>
      <p class="muted">After your password, sign-in asks for a 6-digit code from an authenticator app (Google Authenticator, 1Password, Authy…).</p>
      {me.needs_2fa && <div class="callout warning">{me.org.name} requires two-factor login. Set it up to continue.</div>}

      {step === 'codes' && codes && (
        <div class="callout good">
          <p><b>Two-factor login is on.</b> Save these recovery codes somewhere safe. Each works once if you lose your phone; they won't be shown again.</p>
          <Copyable value={codes.join('\n')} />
          <div class="form-actions"><button class="btn primary" onClick={() => { setCodes(null); reset(); }}>I saved them</button></div>
        </div>
      )}

      {step === 'idle' && !on && <button class="btn primary" onClick={() => setStep('password')}>Set up two-factor login</button>}
      {step === 'idle' && on && (
        <div class="form-actions">
          <span class="muted small">{left != null && `${left} recovery code${left === 1 ? '' : 's'} left.`}</span>
          <button class="btn" onClick={() => setStep('regen')}>New recovery codes</button>
          <button class="btn ghost" onClick={() => setStep('disable')}>Turn off</button>
        </div>
      )}

      {(step === 'password' || step === 'regen') && (
        <form class="inline-form" onSubmit={(e) => {
          e.preventDefault();
          run(async () => {
            if (step === 'password') { setSetup(await api.setup2FA(password)); setStep('scan'); }
            else { setCodes((await api.newRecoveryCodes(password)).recovery_codes); setStep('codes'); }
            setPassword('');
          });
        }}>
          <input class="input" type="password" autocomplete="current-password" placeholder="Confirm your password" required value={password} onInput={(e) => setPassword(e.target.value)} aria-label="Password" autofocus />
          <button class="btn primary" type="submit">Continue</button>
          <button class="btn ghost" type="button" onClick={reset}>Cancel</button>
        </form>
      )}

      {step === 'scan' && setup && (
        <form onSubmit={(e) => {
          e.preventDefault();
          run(async () => {
            const res = await api.enable2FA(code);
            setCodes(res.recovery_codes);
            setStep('codes');
            onMe(await api.me());
          });
        }}>
          <div class="totp-setup">
            <img src={setup.qr} width="200" height="200" alt="QR code for your authenticator app" />
            <div>
              <p>1. Scan the code with your authenticator app.</p>
              <p class="muted small">Can't scan? Enter this key by hand:</p>
              <p class="mono totp-secret">{setup.secret.replace(/(.{4})/g, '$1 ').trim()}</p>
              <p>2. Enter the 6-digit code it shows:</p>
              <div class="inline-form">
                <input class="input" autocomplete="one-time-code" inputmode="numeric" pattern="[0-9 ]{6,7}" required value={code} onInput={(e) => setCode(e.target.value)} aria-label="6-digit code" autofocus />
                <button class="btn primary" type="submit">Turn on</button>
                <button class="btn ghost" type="button" onClick={reset}>Cancel</button>
              </div>
            </div>
          </div>
        </form>
      )}

      {step === 'disable' && (
        <form class="inline-form" onSubmit={(e) => { e.preventDefault(); run(async () => { await api.disable2FA(password, code); reset(); onMe(await api.me()); }); }}>
          <input class="input" type="password" autocomplete="current-password" placeholder="Password" required value={password} onInput={(e) => setPassword(e.target.value)} aria-label="Password" />
          <input class="input" autocomplete="one-time-code" placeholder="Code or recovery code" required value={code} onInput={(e) => setCode(e.target.value)} aria-label="Code" />
          <button class="btn danger" type="submit">Turn off</button>
          <button class="btn ghost" type="button" onClick={reset}>Cancel</button>
        </form>
      )}
      {error && <div class="error" role="alert">{error}</div>}
    </div>
  );
}

// ---- Billing ----

const money = (cents, currency = 'usd') =>
  (cents / 100).toLocaleString(undefined, { style: 'currency', currency: currency.toUpperCase() });

// planPrice describes a plan's price in one line.
function planPrice(p) {
  const parts = [];
  if (p.price_monthly) parts.push(`${money(p.price_monthly, p.currency)}/month`);
  if (p.price_per_host) parts.push(`${money(p.price_per_host, p.currency)} per host${p.included_hosts ? ` after ${p.included_hosts}` : ''}`);
  if (p.price_per_log_gb) parts.push(`${money(p.price_per_log_gb, p.currency)} per GB of logs${p.included_log_gb ? ` after ${p.included_log_gb} GB` : ''}`);
  if (p.price_per_million_spans) parts.push(`${money(p.price_per_million_spans, p.currency)} per million spans${p.included_million_spans ? ` after ${p.included_million_spans} M` : ''}`);
  return parts.length ? parts.join(' · ') : 'Free';
}

function planLimits(p) {
  const l = [];
  l.push(p.max_hosts ? `${p.max_hosts} host${p.max_hosts === 1 ? '' : 's'}` : 'unlimited hosts');
  if (p.log_bytes_per_day) l.push(`${fmtBytes(p.log_bytes_per_day)} logs/day`);
  if (p.spans_per_day) l.push(`${p.spans_per_day.toLocaleString()} spans/day`);
  l.push(p.max_checks ? `${p.max_checks} uptime checks` : 'unlimited checks');
  if (p.trial_days) l.push(`${p.trial_days}-day trial`);
  return l.join(' · ');
}

function BillingTab({ me, onUnauthorized }) {
  const [b, error, reload] = useLoad(api.billing, onUnauthorized);
  const [msg, setMsg] = useState(null);
  const [busy, setBusy] = useState(false);
  const returned = new URLSearchParams(location.search).get('checkout') === 'done';
  // After Checkout, Stripe tells the server by webhook; poll briefly.
  useEffect(() => {
    if (!returned) return;
    const t = setInterval(reload, 3000);
    const stop = setTimeout(() => clearInterval(t), 30000);
    return () => { clearInterval(t); clearTimeout(stop); };
  }, []);
  if (!b) return error ? <div class="card empty">{error}</div> : <div class="muted">Loading…</div>;
  const go = async (fn) => {
    setBusy(true);
    setMsg(null);
    try {
      location.assign((await fn()).url); // Stripe's pages
    } catch (e) {
      setMsg(e.message);
      setBusy(false);
    }
  };
  const p = b.plan || {};
  const cur = p.currency || 'usd';
  return (
    <>
      {returned && !b.has_subscription && <div class="callout good" role="status">Thanks! Your plan changes as soon as Stripe confirms the payment (usually a few seconds).</div>}
      {returned && b.has_subscription && <div class="callout good" role="status">Your subscription is active.</div>}
      {b.status === 'past_due' && (
        <div class="callout critical" role="alert">
          A payment failed. Update your card {b.grace_ends && <>before <b>{fmtDateTime(b.grace_ends)}</b></>}, or data stops being accepted.
        </div>
      )}
      {msg && <div class="callout critical" role="alert">{msg}</div>}
      <div class="card editor">
        <h2>Current plan <span class="tag">{p.name || 'No plan (no limits)'}</span></h2>
        {p.id ? <p>{planPrice(p)}<br /><span class="muted small">{planLimits(p)}</span></p> : <p class="muted">This server has no plans set up.</p>}
        {b.has_customer && b.can_manage && b.enabled && (
          <button class="btn" disabled={busy} onClick={() => go(api.billingPortal)}>Manage billing (card, invoices, cancel)</button>
        )}
      </div>

      {b.estimate.lines.length > 0 && (
        <div class="card table-card">
          <h2>This month so far ({b.month})</h2>
          <table class="data-table">
            <tbody>
              {b.estimate.lines.map((l) => <tr><td>{l.label}</td><td class="r num">{money(l.amount, cur)}</td></tr>)}
              <tr><td><b>Estimated total</b></td><td class="r num"><b>{money(b.estimate.total, cur)}</b></td></tr>
            </tbody>
          </table>
          <p class="muted small">Based on {b.usage.hosts} active host{b.usage.hosts === 1 ? '' : 's'}, {fmtBytes(b.usage.log_bytes)} of logs and {b.usage.spans.toLocaleString()} spans so far. Stripe's invoice is the final amount.</p>
        </div>
      )}

      {b.plans.length > 1 && (
        <div class="card editor">
          <h2>Plans</h2>
          {!b.enabled && <p class="muted">Online payment isn't set up on this server: ask the administrator to change your plan.</p>}
          <div class="plan-grid">
            {b.plans.map((pl) => {
              const paid = !!(pl.price_monthly || pl.price_per_host || pl.price_per_log_gb || pl.price_per_million_spans);
              return (
                <div class={`plan-card ${pl.current ? 'current' : ''}`}>
                  <h3>{pl.name}{pl.current && <span class="tag">current</span>}</h3>
                  <p class="plan-price">{planPrice(pl)}</p>
                  <p class="muted small">{planLimits(pl)}</p>
                  {!pl.current && paid && b.enabled && b.can_manage && !b.has_subscription && (
                    <button class="btn primary" disabled={busy} onClick={() => go(() => api.checkout(pl.id))}>Choose {pl.name}</button>
                  )}
                  {!pl.current && !paid && b.has_subscription && b.can_manage && (
                    <p class="muted small">To move here, cancel under Manage billing.</p>
                  )}
                </div>
              );
            })}
          </div>
          {!b.can_manage && <p class="muted small">Only owners can change the plan.</p>}
        </div>
      )}
    </>
  );
}
