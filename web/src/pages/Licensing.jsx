// Self-hosted licences, three screens:
//   AdminLicense:   Admin → Licence on a self-hosted server (paste the key).
//   SelfHostTab:    Settings → Self-hosted on app.aivapour.com (owners get a
//                   free key or buy hosts).
//   AdminSelfHost:  Admin → Self-hosted on app.aivapour.com (the offer, every
//                   licence and every server that checks in).
import { useEffect, useState } from 'preact/hooks';
import { api } from '../api.js';
import { Badge, Check, Num, Select, Text } from '../components/Form.jsx';
import { fmtDateTime } from '../format.js';

function useLoad(fn, onUnauthorized) {
  const [data, setData] = useState(null);
  const [error, setError] = useState(null);
  const load = () => fn().then((d) => { setData(d); setError(null); return d; })
    .catch((e) => (e.message === 'not logged in' ? onUnauthorized?.() : setError(e.message)));
  useEffect(() => { load(); }, []);
  return [data, error, load, setData];
}

function Msg({ msg }) {
  return msg && <div class={`callout ${msg.kind}`} role="status">{msg.text}</div>;
}

function Copyable({ value }) {
  const [copied, setCopied] = useState(false);
  const copy = () => navigator.clipboard?.writeText(value).then(() => { setCopied(true); setTimeout(() => setCopied(false), 1500); });
  return <div class="code"><button type="button" class="btn ghost copy" onClick={copy}>{copied ? 'Copied' : 'Copy'}</button><pre class="wrap">{value}</pre></div>;
}

const money = (cents, cur = 'usd') => (cents / 100).toLocaleString(undefined, { style: 'currency', currency: cur.toUpperCase() });
const day = (t) => (t && !t.startsWith('0001') ? new Date(t).toLocaleDateString() : '–');
const KIND = { free: 'Free', monthly: 'Monthly', yearly: 'Yearly', manual: 'Issued by hand' };

// ---- Self-hosted server: Admin → Licence ----

const STATE = {
  trial: ['warning', 'Trial, no key yet'], no_key: ['critical', 'No key'], active: ['good', 'Active'],
  expiring: ['warning', 'Expires soon'], grace: ['warning', 'Expired, grace period'], expired: ['critical', 'Expired'],
  revoked: ['critical', 'Withdrawn'],
};

export function AdminLicense({ onUnauthorized }) {
  const [st, error, , setSt] = useLoad(api.license, onUnauthorized);
  const [key, setKey] = useState('');
  const [msg, setMsg] = useState(null);
  const [busy, setBusy] = useState(false);
  if (!st) return error ? <div class="card empty">{error}</div> : <div class="muted">Loading…</div>;

  const run = async (fn, ok) => {
    setMsg(null);
    setBusy(true);
    try {
      setSt(await fn());
      setMsg({ kind: 'good', text: ok });
    } catch (e) {
      setMsg({ kind: 'critical', text: e.message });
    } finally {
      setBusy(false);
    }
  };
  const save = (e) => {
    e.preventDefault();
    run(() => api.setLicense(key), 'Key saved.').then(() => setKey(''));
  };
  const [kind, label] = STATE[st.state] || ['unknown', st.state];
  const getKey = `${st.server.replace(/\/$/, '')}/settings/selfhost`;

  return (
    <>
      <Msg msg={msg} />
      <div class="card editor">
        <div class="head-row"><h2>Licence</h2><Badge kind={kind}>{label}</Badge></div>
        <dl class="kv">
          <dt>Hosts</dt><dd><b>{st.hosts_used}</b> of {st.hosts_allowed} allowed</dd>
          {st.has_key && <><dt>Licensed to</dt><dd>{st.customer}{st.email && <span class="muted"> ({st.email})</span>}</dd>
            <dt>Kind</dt><dd>{KIND[st.kind] || st.kind}</dd>
            <dt>Valid until</dt><dd>{day(st.expires_at)}</dd></>}
          {!st.has_key && <><dt>Trial ends</dt><dd>{day(st.trial_ends_at)}</dd></>}
          <dt>Last check-in</dt><dd>{st.last_checkin ? fmtDateTime(st.last_checkin) : 'never'}{st.message && <div class="muted small">{st.message}</div>}</dd>
          <dt>Server ID</dt><dd class="mono small">{st.install_id}</dd>
        </dl>
        {!st.release && <p class="muted small">Development build: it accepts development keys only.</p>}
      </div>

      <div class="card editor">
        <h2>{st.has_key ? 'Replace the key' : 'Add a licence key'}</h2>
        <p class="muted">Get a key at <a href={getKey} target="_blank" rel="noopener">{getKey}</a>: free for {st.has_key ? 'the first host' : '1 host'}, or buy more hosts monthly or yearly. Renewals arrive by themselves through the daily check-in, so you paste a key only once.</p>
        <form onSubmit={save} class="stack">
          <textarea class="input mono" rows="3" placeholder="ULM1.…" value={key} onInput={(e) => setKey(e.target.value)} aria-label="Licence key" />
          <div class="row">
            <button class="btn primary" disabled={busy || !key.trim()}>Save key</button>
            <button type="button" class="btn ghost" disabled={busy} onClick={() => run(api.licenseCheckin, 'Checked in.')}>Check in now</button>
            {st.has_key && <button type="button" class="btn ghost" disabled={busy} onClick={() => run(() => api.setLicense(''), 'Key removed.')}>Remove key</button>}
          </div>
        </form>
      </div>

      <div class="card editor">
        <h2>What the check-in sends</h2>
        <p class="muted small">Once a day this server tells {st.server} its server ID, licence ID, version, operating system and how many hosts and organisations it has. Never host names, metrics, logs or traces. If the check-in can't get through, the server keeps working until the key expires, then for 14 more days.</p>
      </div>
    </>
  );
}

// ---- app.aivapour.com: Settings → Self-hosted ----

export function SelfHostTab({ me, onUnauthorized }) {
  const [data, error, reload] = useLoad(api.selfHost, onUnauthorized);
  const [hosts, setHosts] = useState(5);
  const [period, setPeriod] = useState('month');
  const [msg, setMsg] = useState(null);
  const [busy, setBusy] = useState(false);
  if (!data) return error ? <div class="card empty">{error}</div> : <div class="muted">Loading…</div>;
  if (me.user.role !== 'owner') return <div class="card empty">Only owners can see and buy licence keys.</div>;

  const { offer } = data;
  const own = data.licenses.find((l) => l.kind !== 'manual' && l.status !== 'revoked');
  const others = data.licenses.filter((l) => l !== own);
  const free = offer.free_enabled ? offer.free_hosts : 0;
  const price = period === 'year' ? offer.price_yearly : offer.price_monthly;
  const paidHosts = Math.max(0, (Number(hosts) || 0) - free);
  const canBuy = data.billing_enabled && (offer.price_monthly > 0 || offer.price_yearly > 0);
  const paying = own && (own.kind === 'monthly' || own.kind === 'yearly') && own.status === 'active';
  const done = new URLSearchParams(location.search).get('checkout') === 'done';

  const act = async (fn) => {
    setMsg(null);
    setBusy(true);
    try {
      await fn();
    } catch (e) {
      setMsg({ kind: 'critical', text: e.message });
    } finally {
      setBusy(false);
    }
  };
  const getFree = () => act(async () => { await api.selfHostFree(); await reload(); setMsg({ kind: 'good', text: 'Your free key is ready (and on its way by email).' }); });
  const buy = (e) => { e.preventDefault(); act(async () => { location.href = (await api.selfHostCheckout(Number(hosts), period)).url; }); };
  const portal = () => act(async () => { location.href = (await api.billingPortal()).url; });

  return (
    <>
      <Msg msg={msg} />
      {done && <div class="callout good">Thank you. Your licence updates within a minute, and servers using your key pick up the new host count at their next daily check-in (or press "Check in now" under Admin → Licence there).</div>}
      <div class="card editor">
        <h2>Run Ulmetry on your own server</h2>
        <p class="muted">Install <code>ulm-server</code> on your machine, then paste your licence key under <b>Admin → Licence</b> there. {free > 0 ? `The first ${free === 1 ? 'host is' : `${free} hosts are`} free.` : 'Every host needs a paid licence.'} The server checks in once a day; your data never leaves it.</p>
      </div>

      {own ? <LicenseCard l={own} title="Your licence key" /> : (
        <div class="card editor">
          <h2>Get a licence key</h2>
          {offer.free_enabled && offer.free_hosts > 0
            ? <><p class="muted">A free key covers {offer.free_hosts} host{offer.free_hosts === 1 ? '' : 's'} and renews by itself while your server checks in.</p>
              <button class="btn primary" disabled={busy} onClick={getFree}>Get my free key</button></>
            : <p class="muted">Free keys are not offered at the moment. Buy hosts below.</p>}
        </div>
      )}

      {paying ? (
        <div class="card editor">
          <h2>Your subscription</h2>
          <p class="muted">{own.hosts} hosts, billed {own.kind === 'yearly' ? 'yearly' : 'monthly'}. Change the number of hosts, update your card or cancel in the billing portal.</p>
          <button class="btn ghost" disabled={busy} onClick={portal}>Manage billing</button>
        </div>
      ) : canBuy && (
        <form class="card editor" onSubmit={buy}>
          <h2>Buy more hosts</h2>
          <div class="grid">
            <Num label="Hosts on your server" value={hosts} onInput={setHosts} min={free + 1} max={10000} />
            <Select label="Billing" value={period} onChange={setPeriod} options={[
              ...(offer.price_monthly > 0 ? [{ value: 'month', label: `Monthly, ${money(offer.price_monthly, offer.currency)} per host` }] : []),
              ...(offer.price_yearly > 0 ? [{ value: 'year', label: `Yearly, ${money(offer.price_yearly, offer.currency)} per host` }] : []),
            ]} />
          </div>
          <p>{free > 0 && <>First {free} free, </>}{paidHosts} paid: <b>{price > 0 ? money(paidHosts * price, offer.currency) : '–'}</b> per {period === 'year' ? 'year' : 'month'}{free > 0 && own ? '. Your current key keeps working and is upgraded in place' : ''}.</p>
          <button class="btn primary" disabled={busy || paidHosts < 1 || !(price > 0)}>Continue to payment</button>
        </form>
      )}

      {others.map((l) => <LicenseCard l={l} title={`Licence for ${l.customer}`} />)}
    </>
  );
}

function LicenseCard({ l, title }) {
  const status = l.status === 'revoked' ? ['critical', 'Withdrawn'] : l.status === 'canceled' ? ['warning', 'Subscription ended'] : ['good', 'Active'];
  return (
    <div class="card editor">
      <div class="head-row"><h2>{title}</h2><Badge kind={status[0]}>{status[1]}</Badge></div>
      <dl class="kv">
        <dt>Hosts</dt><dd>{l.hosts}</dd>
        <dt>Kind</dt><dd>{KIND[l.kind] || l.kind}</dd>
        <dt>Key valid until</dt><dd>{day(l.expires_at)} <span class="muted small">(renewed automatically while active)</span></dd>
        <dt>Servers using it</dt><dd>{l.installs || 0}{l.last_seen && !l.last_seen.startsWith('0001') && <span class="muted"> · last check-in {fmtDateTime(l.last_seen)}</span>}</dd>
      </dl>
      <Copyable value={l.key} />
    </div>
  );
}

// ---- app.aivapour.com: Admin → Self-hosted ----

export function AdminSelfHost({ onUnauthorized }) {
  const [data, error, reload] = useLoad(api.superSelfHost, onUnauthorized);
  const [offer, setOffer] = useState(null);
  const [form, setForm] = useState({ customer: '', email: '', hosts: 5, expires: '', note: '', org_id: '' });
  const [issued, setIssued] = useState(null);
  const [shown, setShown] = useState({}); // licence id -> key
  const [msg, setMsg] = useState(null);
  useEffect(() => { if (data && !offer) setOffer({ ...data.offer, price_monthly: data.offer.price_monthly / 100, price_yearly: data.offer.price_yearly / 100 }); }, [data]);
  if (!data || !offer) return error ? <div class="card empty">{error}</div> : <div class="muted">Loading…</div>;

  const act = async (fn, ok) => {
    setMsg(null);
    try {
      const r = await fn();
      await reload();
      if (ok) setMsg({ kind: 'good', text: ok });
      return r;
    } catch (e) {
      setMsg({ kind: 'critical', text: e.message });
    }
  };
  const saveOffer = (e) => {
    e.preventDefault();
    act(() => api.superSaveSelfHostOffer({ ...offer, free_hosts: Number(offer.free_hosts),
      price_monthly: Math.round(Number(offer.price_monthly) * 100), price_yearly: Math.round(Number(offer.price_yearly) * 100) }), 'Offer saved.');
  };
  const issue = async (e) => {
    e.preventDefault();
    const r = await act(() => api.superCreateLicense({ ...form, hosts: Number(form.hosts), org_id: Number(form.org_id) || 0 }), 'Licence issued.');
    if (r) { setIssued(r); setForm({ customer: '', email: '', hosts: 5, expires: '', note: '', org_id: '' }); }
  };
  const showKey = async (l) => { const r = await act(() => api.superLicenseKey(l.id)); if (r) setShown((s) => ({ ...s, [l.id]: r.key })); };
  const set = (k) => (v) => setForm((f) => ({ ...f, [k]: v }));
  const setO = (k) => (v) => setOffer((o) => ({ ...o, [k]: v }));
  const recent = (t) => t && !t.startsWith('0001') && Date.now() - new Date(t) < 3 * 86400000;

  return (
    <>
      <Msg msg={msg} />
      <form class="card editor" onSubmit={saveOffer}>
        <h2>Offer</h2>
        <Check label="Give free keys (and keep renewing existing free keys)" checked={offer.free_enabled} onChange={setO('free_enabled')} />
        <div class="grid">
          <Num label="Free hosts per key" value={offer.free_hosts} onInput={setO('free_hosts')} min={0} max={1000} />
          <Num label="Price per host per month" value={offer.price_monthly} onInput={setO('price_monthly')} min={0} step="0.01" hint="0 = not sold monthly" />
          <Num label="Price per host per year" value={offer.price_yearly} onInput={setO('price_yearly')} min={0} step="0.01" hint="0 = not sold yearly" />
          <Text label="Currency" value={offer.currency} onInput={setO('currency')} maxLength={3} />
        </div>
        {!data.billing_enabled && <p class="muted small">Stripe isn't set up on this server, so paid licences can't be bought yet; you can still issue keys by hand below.</p>}
        <p class="muted small">Turning free keys off stops new ones and stops renewing existing ones: those servers stop accepting data 14 days after their key expires (within about 7 weeks).</p>
        <button class="btn primary">Save offer</button>
      </form>

      <form class="card editor" onSubmit={issue}>
        <h2>Issue a key by hand</h2>
        <p class="muted small">For customers paying by invoice, partners, or your own servers. Nothing is charged.</p>
        <div class="grid">
          <Text label="Customer" value={form.customer} onInput={set('customer')} required />
          <Text label="Email" value={form.email} onInput={set('email')} type="email" />
          <Num label="Hosts" value={form.hosts} onInput={set('hosts')} min={1} />
          <Text label="Valid until" value={form.expires} onInput={set('expires')} type="date" required />
          <Text label="Organisation ID (optional)" value={form.org_id} onInput={set('org_id')} hint="Shows the key to that organisation's owners" />
          <Text label="Note" value={form.note} onInput={set('note')} />
        </div>
        <button class="btn primary">Issue key</button>
        {issued && <div class="callout good"><p>Key for <b>{issued.customer}</b> ({issued.hosts} hosts, until {day(issued.expires_at)}):</p><Copyable value={issued.key} /></div>}
      </form>

      <div class="card table-card">
        <div class="panel-head"><h2>Licences</h2><span class="muted small">{data.licenses.length}</span></div>
        <table class="data-table">
          <thead><tr><th>Customer</th><th>Kind</th><th class="r">Hosts</th><th>Valid until</th><th>Servers</th><th>Status</th><th /></tr></thead>
          <tbody>
            {data.licenses.map((l) => (
              <>
                <tr>
                  <td><b>{l.customer}</b><div class="muted small">{l.email}{l.org_id ? ` · org ${l.org_id}` : ''}{l.note ? ` · ${l.note}` : ''}</div></td>
                  <td>{KIND[l.kind] || l.kind}</td>
                  <td class="r">{l.hosts}</td>
                  <td>{day(l.expires_at)}</td>
                  <td>{l.installs > 1 ? <Badge kind="warning">{l.installs} servers</Badge> : l.installs || 0}{l.last_seen && !l.last_seen.startsWith('0001') && <div class="muted small">{fmtDateTime(l.last_seen)}</div>}</td>
                  <td><Badge kind={l.status === 'active' ? 'good' : l.status === 'revoked' ? 'critical' : 'warning'}>{l.status}</Badge></td>
                  <td class="actions">
                    <button class="btn ghost small-btn" onClick={() => showKey(l)}>Key</button>
                    {l.status === 'revoked'
                      ? <button class="btn ghost small-btn" onClick={() => act(() => api.superEditLicense(l.id, { revoke: false, note: l.note }), 'Licence restored.')}>Restore</button>
                      : <button class="btn ghost small-btn" onClick={() => act(() => api.superEditLicense(l.id, { revoke: true, note: l.note }), 'Licence withdrawn: its servers stop accepting data at their next check-in.')}>Withdraw</button>}
                  </td>
                </tr>
                {shown[l.id] && <tr><td colspan="7"><Copyable value={shown[l.id]} /></td></tr>}
              </>
            ))}
            {!data.licenses.length && <tr><td colspan="7" class="muted">No licences yet.</td></tr>}
          </tbody>
        </table>
      </div>

      <div class="card table-card">
        <div class="panel-head"><h2>Self-hosted servers</h2><span class="muted small">{data.installs.filter((i) => recent(i.last_seen)).length} checked in during the last 3 days</span></div>
        <table class="data-table">
          <thead><tr><th>Server ID</th><th>Licence</th><th>Version</th><th>System</th><th class="r">Hosts</th><th class="r">Orgs</th><th>First seen</th><th>Last check-in</th></tr></thead>
          <tbody>
            {data.installs.map((i) => (
              <tr>
                <td class="mono small">{i.install_id.slice(0, 13)}…</td>
                <td>{i.license_id ? <>{i.customer || `#${i.license_id}`}</> : <span class="muted">no key (trial)</span>}</td>
                <td>{i.version}</td><td>{i.os}</td>
                <td class="r">{i.hosts}</td><td class="r">{i.orgs}</td>
                <td>{day(i.first_seen)}</td>
                <td>{recent(i.last_seen) ? fmtDateTime(i.last_seen) : <Badge kind="warning">{fmtDateTime(i.last_seen)}</Badge>}</td>
              </tr>
            ))}
            {!data.installs.length && <tr><td colspan="8" class="muted">No self-hosted server has checked in yet.</td></tr>}
          </tbody>
        </table>
      </div>
    </>
  );
}
