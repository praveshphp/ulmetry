// Admin tabs for milestone 11 (growth):
//   AdminWebsite: what the public website puts forward (focus, headline,
//                 product pages, optional pages, the demo).
//   AdminGrowth:  sign-ups by source, how many connect a server, stay and pay.
import { useEffect, useState } from 'preact/hooks';
import { api } from '../api.js';
import { fmtAgo, fmtDateTime } from '../format.js';

const PRODUCTS = [
  ['infrastructure', 'Infrastructure'], ['logs', 'Logs'], ['apm', 'APM and traces'],
  ['uptime', 'Uptime and status pages'], ['alerts', 'Alerts'],
];
const COMPARE = [['datadog', 'Ulmetry vs Datadog'], ['new-relic', 'Ulmetry vs New Relic'], ['uptimerobot', 'Ulmetry vs UptimeRobot']];
const FOCUS_DEFAULTS = {
  general: 'See why your site is slow before your customers tell you.',
  agencies: 'Every client site and server on one screen.',
};

function Msg({ msg }) {
  return msg && <div class={`callout ${msg.kind}`} role="status">{msg.text}</div>;
}

// ---- Website ----

export function AdminWebsite({ onUnauthorized }) {
  const [c, setC] = useState(null);
  const [orgs, setOrgs] = useState([]);
  const [error, setError] = useState(null);
  const [msg, setMsg] = useState(null);
  useEffect(() => {
    Promise.all([api.superSite(), api.superOrgs('')])
      .then(([s, o]) => { setC({ ...s, products: s.products || [], compare: s.compare || [] }); setOrgs(o.orgs || []); })
      .catch((e) => (e.message === 'not logged in' ? onUnauthorized() : setError(e.message)));
  }, []);
  if (!c) return error ? <div class="card empty">{error}</div> : <div class="muted">Loading…</div>;

  const set = (k, v) => setC({ ...c, [k]: v });
  const toggle = (k, key, on) => set(k, on ? [...c[k], key] : c[k].filter((x) => x !== key));
  // Featured products keep their order; up/down moves one.
  const move = (key, d) => {
    const p = [...c.products];
    const i = p.indexOf(key);
    if (i + d < 0 || i + d >= p.length) return;
    [p[i], p[i + d]] = [p[i + d], p[i]];
    set('products', p);
  };
  const save = async (e) => {
    e.preventDefault();
    setMsg(null);
    try {
      setC(await api.superSaveSite({ ...c, demo_org: Number(c.demo_org) || 0 }));
      setMsg({ kind: 'good', text: 'Saved. The website shows the change within 30 seconds.' });
    } catch (err) {
      setMsg({ kind: 'critical', text: err.message });
    }
  };
  const featured = c.products.map((k) => PRODUCTS.find((p) => p[0] === k)).filter(Boolean);
  const hidden = PRODUCTS.filter((p) => !c.products.includes(p[0]));

  return (
    <form class="card editor" onSubmit={save}>
      <Msg msg={msg} />
      <p class="muted small">These settings change what the public website at <a href="/" target="_blank" rel="noopener">/</a> puts forward. Nothing is removed from the product, and every page stays reachable.</p>

      <h2>Who the home page speaks to</h2>
      <div class="scrub-list">
      <div class="check-row">
        <input id="focus-general" type="radio" name="focus" checked={c.focus === 'general'} onChange={() => set('focus', 'general')} />
        <label for="focus-general">Everyone who runs servers (general)</label>
      </div>
      <div class="check-row">
        <input id="focus-agencies" type="radio" name="focus" checked={c.focus === 'agencies'} onChange={() => set('focus', 'agencies')} />
        <label for="focus-agencies">Agencies and freelancers who host client sites</label>
      </div>
      </div>

      <h2>Home page headline</h2>
      <p class="muted small">Leave empty to use the default for the focus above.</p>
      <label class="field-label" for="site-headline">Headline</label>
      <input id="site-headline" class="input" maxLength={120} value={c.headline} placeholder={FOCUS_DEFAULTS[c.focus]}
        onInput={(e) => set('headline', e.target.value)} />
      <label class="field-label" for="site-subhead">Text under the headline</label>
      <textarea id="site-subhead" class="input" rows={3} maxLength={400} value={c.subhead} placeholder="The default text for the focus"
        onInput={(e) => set('subhead', e.target.value)} />

      <h2>Product pages in the menu and on the home page</h2>
      <p class="muted small">In this order. Pages you take out stay online and in the footer.</p>
      <ul class="stack order-list">
        {featured.map(([k, label], i) => (
          <li class="head-row">
            <span>{i + 1}. {label}</span>
            <span>
              <button type="button" class="btn small-btn" disabled={i === 0} onClick={() => move(k, -1)} aria-label={`Move ${label} up`}>↑</button>{' '}
              <button type="button" class="btn small-btn" disabled={i === featured.length - 1} onClick={() => move(k, 1)} aria-label={`Move ${label} down`}>↓</button>{' '}
              <button type="button" class="btn small-btn" onClick={() => toggle('products', k, false)}>Take out</button>
            </span>
          </li>
        ))}
        {hidden.map(([k, label]) => (
          <li class="head-row muted">
            <span>{label} (footer only)</span>
            <button type="button" class="btn small-btn" onClick={() => toggle('products', k, true)}>Put back</button>
          </li>
        ))}
      </ul>

      <h2>Optional pages</h2>
      <div class="check-row">
        <input id="page-agencies" type="checkbox" checked={c.agencies} onChange={(e) => set('agencies', e.target.checked)} />
        <label for="page-agencies"><a href="/for-agencies" target="_blank" rel="noopener">/for-agencies</a>: monitoring for agencies and web hosts</label>
      </div>
      <p class="muted small">Comparison pages. Read each one before you turn it on: other products change their plans, and the page must stay accurate.</p>
      <div class="scrub-list">
        {COMPARE.map(([k, label]) => (
          <div class="check-row">
            <input id={`cmp-${k}`} type="checkbox" checked={c.compare.includes(k)} onChange={(e) => toggle('compare', k, e.target.checked)} />
            <label for={`cmp-${k}`}>{label} (<code>/compare/{k}</code>)</label>
          </div>
        ))}
      </div>

      <h2>Public demo</h2>
      <p class="muted small">
        Visitors who open <code>/demo</code> see this organisation read-only, without signing up. They can't change anything or see
        members, alert destinations, keys or billing, but they <b>do see its hosts, logs, traces and checks</b>. Use an organisation made
        for the demo, with one of your own servers sending data, never a customer's.
      </p>
      <label class="field-label" for="demo-org">Demo organisation</label>
      <select id="demo-org" class="input" value={c.demo_org} onChange={(e) => set('demo_org', Number(e.target.value))}>
        <option value={0}>No demo</option>
        {orgs.map((o) => <option value={o.id}>{o.name}</option>)}
      </select>
      {c.demo_org > 0 && <p class="muted small">Share this link: <code>{location.origin}/demo</code>. Open it in a private window to check it; signed in, it keeps your own account.</p>}

      <div class="form-actions"><button class="btn primary" type="submit">Save</button></div>
    </form>
  );
}

// ---- Growth ----

const pct = (n, of) => (of ? `${Math.round((n / of) * 100)}%` : '–');

function FunnelRow({ r, label }) {
  return (
    <tr>
      <th scope="row">{label || r.source}</th>
      <td class="num">{r.signups}</td>
      <td class="num">{r.with_server} <span class="muted small">{pct(r.with_server, r.signups)}</span></td>
      <td class="num">{r.with_check} <span class="muted small">{pct(r.with_check, r.signups)}</span></td>
      <td class="num">{r.active_14d} <span class="muted small">of {r.eligible_14d}</span></td>
      <td class="num">{r.paying} <span class="muted small">{pct(r.paying, r.signups)}</span></td>
    </tr>
  );
}

export function AdminGrowth({ onUnauthorized }) {
  const [days, setDays] = useState(90);
  const [data, setData] = useState(null);
  const [error, setError] = useState(null);
  useEffect(() => {
    api.superGrowth(days).then((d) => { setData(d.growth); setError(null); })
      .catch((e) => (e.message === 'not logged in' ? onUnauthorized() : setError(e.message)));
  }, [days]);
  if (!data) return error ? <div class="card empty">{error}</div> : <div class="muted">Loading…</div>;
  const origin = location.origin;

  return (
    <>
      <div class="card editor">
        <div class="head-row">
          <h2>Sign-ups and what happened next</h2>
          <select class="input inline" value={days} onChange={(e) => setDays(Number(e.target.value))} aria-label="Period">
            <option value={30}>Last 30 days</option>
            <option value={90}>Last 90 days</option>
            <option value={365}>Last year</option>
            <option value={3650}>All time</option>
          </select>
        </div>
        <p class="muted small">
          Where people came from is the <code>ref</code> or <code>utm_source</code> of the link they followed, for example{' '}
          <code>{origin}/?ref=lowendtalk</code> or <code>{origin}/signup?ref=reddit</code>. Use a different word for each place you post.
          “Still sending after 14 days” only counts sign-ups at least 14 days old.
        </p>
      </div>
      <div class="card table-card">
        <table class="data-table">
          <thead>
            <tr><th scope="col">Came from</th><th scope="col" class="num">Signed up</th><th scope="col" class="num">Connected a server</th>
              <th scope="col" class="num">Added an uptime check</th><th scope="col" class="num">Still sending after 14 days</th><th scope="col" class="num">Paying</th></tr>
          </thead>
          <tbody>
            {data.sources.length === 0 && <tr><td colSpan={6} class="muted">No sign-ups in this period yet.</td></tr>}
            {data.sources.map((r) => <FunnelRow r={r} />)}
            {data.sources.length > 1 && <FunnelRow r={data.total} label="All" />}
          </tbody>
        </table>
        {data.other_orgs > 0 && <p class="muted small">{data.other_orgs} more organisation{data.other_orgs === 1 ? ' was' : 's were'} created in this period by existing users in the dashboard, or before sign-ups were tracked. They aren't counted above.</p>}
      </div>

      <div class="card table-card">
        <h2>Latest sign-ups</h2>
        <p class="muted small">Who to help: an owner with no servers after a day or two may be stuck. Their email address is here so you can write to them.</p>
        <table class="data-table">
          <thead>
            <tr><th scope="col">Organisation</th><th scope="col">Owner</th><th scope="col">Came from</th><th scope="col">Signed up</th>
              <th scope="col" class="num">Servers</th><th scope="col" class="num">Checks</th><th scope="col">Last data</th><th scope="col">Paying</th></tr>
          </thead>
          <tbody>
            {data.recent.length === 0 && <tr><td colSpan={8} class="muted">No sign-ups in this period yet.</td></tr>}
            {data.recent.map((s) => (
              <tr>
                <td>{s.name}</td>
                <td>{s.owner ? <a href={`mailto:${s.owner}`}>{s.owner}</a> : <span class="muted">none</span>}</td>
                <td>{s.source}</td>
                <td title={fmtDateTime(s.created_at)}>{fmtAgo(s.created_at)}</td>
                <td class="num">{s.hosts}</td>
                <td class="num">{s.checks}</td>
                <td>{s.last_data && !s.last_data.startsWith('0001') ? fmtAgo(s.last_data) : <span class="muted">never</span>}{s.onboarding_emails > 0 && <span class="muted small"> · {s.onboarding_emails} reminder{s.onboarding_emails === 1 ? '' : 's'} sent</span>}</td>
                <td>{s.paying ? 'Yes' : <span class="muted">No</span>}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </>
  );
}
