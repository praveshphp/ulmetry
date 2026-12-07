// Admin tabs added for the public launch: uptime probes in other regions,
// the legal documents, and server-wide launch settings (log scrubbing for
// new organisations, the trial upgrade offer, the public manual, and the
// "connect your first server" emails).
import { useEffect, useState } from 'preact/hooks';
import { api } from '../api.js';
import { Badge } from '../components/Form.jsx';
import { Markdown } from '../components/Markdown.jsx';
import { fmtDateTime } from '../format.js';
import { LEGAL_TITLES } from './Legal.jsx';

// useAdminLoad fetches once and offers a reload; 401 logs out.
function useAdminLoad(fn, onUnauthorized, deps = []) {
  const [data, setData] = useState(null);
  const [error, setError] = useState(null);
  const load = () => fn().then((d) => { setData(d); setError(null); })
    .catch((e) => (e.message === 'not logged in' ? onUnauthorized() : setError(e.message)));
  useEffect(() => { load(); }, deps);
  return [data, error, load, setData];
}

function Msg({ msg }) {
  return msg && <div class={`callout ${msg.kind}`} role="status">{msg.text}</div>;
}

// ---- Probes ----

export function AdminProbes({ onUnauthorized }) {
  const [data, error, reload] = useAdminLoad(api.superProbes, onUnauthorized);
  const [name, setName] = useState('');
  const [created, setCreated] = useState(null); // { name, token } shown once
  const [msg, setMsg] = useState(null);
  const [asking, setAsking] = useState(null);
  // Refresh the online state every 30 s while the page is open.
  useEffect(() => { const t = setInterval(reload, 30000); return () => clearInterval(t); }, []);
  if (!data) return error ? <div class="card empty">{error}</div> : <div class="muted">Loading…</div>;

  const create = async (e) => {
    e.preventDefault();
    setMsg(null);
    try {
      const r = await api.superCreateProbe(name);
      setCreated({ name: r.probe.name, token: r.token });
      setName('');
      reload();
    } catch (err) {
      setMsg({ kind: 'critical', text: err.message });
    }
  };
  const remove = async (p) => {
    setAsking(null);
    try {
      await api.superDeleteProbe(p.id);
      setMsg({ kind: 'good', text: `${p.name} removed: its token no longer works.` });
      reload();
    } catch (err) {
      setMsg({ kind: 'critical', text: err.message });
    }
  };
  const online = data.probes.filter((p) => p.online).length + 1;

  return (
    <>
      <Msg msg={msg} />
      {created && (
        <div class="callout good">
          <p><b>{created.name}</b> created. Its token is shown only now. On a small Linux server in that region, with the <code>ulm-server</code> binary:</p>
          <pre class="mono wrap">{`ULM_PROBE_TOKEN=${created.token} \\\n  ulm-server probe -server ${data.server}`}</pre>
          <p class="muted small">To keep it running, use the systemd unit from docs/operations.md ("Uptime probes in other regions"), with the token in its environment file. The probe needs outbound HTTPS to this server only.</p>
          <button class="btn ghost" onClick={() => setCreated(null)}>Done, I saved the token</button>
        </div>
      )}
      <div class="card table-card">
        <div class="panel-head"><h2>Regions</h2><span class="muted small">{online} running</span></div>
        <table class="data-table">
          <thead><tr><th>Region</th><th>Status</th><th>Last report</th><th>Version</th><th /></tr></thead>
          <tbody>
            <tr><td><b>{data.region}</b> <span class="tag">this server</span></td><td><Badge kind="good">Running</Badge></td><td class="muted">–</td><td class="muted">–</td><td /></tr>
            {data.probes.map((p) => (
              <tr>
                <td><b>{p.name}</b></td>
                <td>{p.online ? <Badge kind="good">Running</Badge> : p.last_seen ? <Badge kind="critical">Not reporting</Badge> : <Badge kind="unknown">Never connected</Badge>}</td>
                <td class="muted">{p.last_seen ? fmtDateTime(p.last_seen) : '–'}</td>
                <td class="muted mono">{p.version || '–'}</td>
                <td class="r">
                  {asking === p.id ? (
                    <span class="confirm">Remove {p.name}?
                      <button class="btn danger" onClick={() => remove(p)}>Yes</button>
                      <button class="btn ghost" onClick={() => setAsking(null)}>No</button>
                    </span>
                  ) : <button class="btn ghost" onClick={() => setAsking(p.id)}>Remove</button>}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
        <form class="inline-form" onSubmit={create}>
          <input class="input" placeholder="Region name, e.g. eu-west" value={name} maxLength={32} pattern="[a-z0-9-]+" required
            onInput={(e) => setName(e.target.value.toLowerCase())} aria-label="New region name" />
          <button class="btn primary" type="submit">Add a probe</button>
        </form>
      </div>
      <p class="muted small">
        Every check runs from this server and from each probe. A check counts as failing only when at least two regions see it fail
        (or every region, while fewer than two are reporting), so a network problem in one place doesn't page anyone.
        Results older than three check intervals don't vote. With no probes, everything works as before.
      </p>
    </>
  );
}

// ---- Legal documents ----

export function AdminLegal({ onUnauthorized }) {
  const [kind, setKind] = useState('privacy');
  const [doc, error, reload, setDoc] = useAdminLoad(() => api.superLegal(kind), onUnauthorized, [kind]);
  const [body, setBody] = useState(null);
  const [msg, setMsg] = useState(null);
  useEffect(() => { setBody(null); setMsg(null); }, [kind]);
  const text = body ?? doc?.body ?? '';
  const changed = doc && body !== null && body !== doc.body;

  const publish = async () => {
    setMsg(null);
    try {
      const d = await api.superPublishLegal(kind, text);
      setDoc(d);
      setBody(null);
      setMsg({ kind: 'good', text: `${LEGAL_TITLES[kind]} version ${d.version} published.` });
    } catch (err) {
      setMsg({ kind: 'critical', text: err.message });
    }
  };

  return (
    <>
      <div class="tabs" role="tablist">
        {Object.entries(LEGAL_TITLES).map(([k, l]) => (
          <button role="tab" aria-selected={kind === k} class={kind === k ? 'on' : ''} onClick={() => setKind(k)}>{l}</button>
        ))}
      </div>
      <Msg msg={msg} />
      {!doc ? (error ? <div class="card empty">{error}</div> : <div class="muted">Loading…</div>) : (
        <div class="card editor legal-editor">
          <div class="panel-head">
            <h2>{LEGAL_TITLES[kind]}</h2>
            {doc.template ? <span class="tag">not published · starter template</span>
              : <span class="muted small">Version {doc.version}, published {fmtDateTime(doc.published_at)} · <a href={`/legal/${kind}`} target="_blank" rel="noopener">view</a></span>}
          </div>
          <div class="callout warning">
            These are plain-English starting points, not legal advice. Fill in every [bracketed] part, make sure each section matches
            how you really run the service, and have the final text reviewed by a lawyer before publishing.
            {kind === 'terms' && ' Once the terms are published, new sign-ups must accept them (the version is recorded).'}
          </div>
          <div class="split">
            <label class="field-label">Markdown
              <textarea class="input" value={text} onInput={(e) => setBody(e.target.value)} spellcheck />
            </label>
            <div>
              <span class="field-label">Preview</span>
              <div class="legal-preview"><Markdown text={text} /></div>
            </div>
          </div>
          <div class="form-actions">
            <button class="btn primary" onClick={publish} disabled={!text.trim() || (!doc.template && !changed)}>
              {doc.template ? 'Publish' : 'Publish a new version'}
            </button>
            {changed && <button class="btn ghost" onClick={() => setBody(null)}>Discard changes</button>}
            <button class="btn ghost" onClick={reload}>Reload</button>
          </div>
          <p class="muted small">Every published version is kept. Publishing a new version of the terms doesn't ask existing users to accept again.</p>
        </div>
      )}
    </>
  );
}

// ---- Launch settings ----

const SCRUB = [[1, 'Email addresses'], [2, 'IP addresses'], [4, 'Tokens and keys'], [8, 'Card numbers']];

export function AdminLaunch({ onUnauthorized }) {
  const [s, error, , setS] = useAdminLoad(api.superSettings, onUnauthorized);
  const [msg, setMsg] = useState(null);
  if (!s) return error ? <div class="card empty">{error}</div> : <div class="muted">Loading…</div>;
  const save = async (e) => {
    e.preventDefault();
    setMsg(null);
    try {
      setS(await api.superSaveSettings(s));
      setMsg({ kind: 'good', text: 'Saved.' });
    } catch (err) {
      setMsg({ kind: 'critical', text: err.message });
    }
  };
  return (
    <form class="card editor" onSubmit={save}>
      <Msg msg={msg} />
      <h2>Log scrubbing for new organisations</h2>
      <p class="muted small">What new organisations remove from their logs and traces at ingest. Owners can change it later under Settings → Organisation; existing organisations are not changed.</p>
      <div class="scrub-list">
        {SCRUB.map(([bit, label]) => (
          <div class="check-row">
            <input id={`dscrub${bit}`} type="checkbox" checked={(s.default_scrub & bit) !== 0}
              onChange={(e) => setS({ ...s, default_scrub: e.target.checked ? s.default_scrub | bit : s.default_scrub & ~bit })} />
            <label for={`dscrub${bit}`}>{label}</label>
          </div>
        ))}
      </div>
      <h2>Trial upgrade offer</h2>
      <p class="muted small">Shown in the trial banner and in the trial reminder emails. Leave empty for none. To turn the Free plan into a trial, use "Make it a trial…" under Plans.</p>
      <input class="input" maxLength={300} value={s.trial_offer} onInput={(e) => setS({ ...s, trial_offer: e.target.value })}
        placeholder="e.g. Use code LAUNCH20 for 20% off your first 3 months." aria-label="Trial upgrade offer" />
      <h2>User manual</h2>
      <p class="muted small">The illustrated manual is at <a href="/docs/" target="_blank" rel="noopener">/docs</a>. Until it is public, only super-admins can read it.</p>
      <div class="check-row">
        <input id="docs-public" type="checkbox" checked={!!s.docs_public} onChange={(e) => setS({ ...s, docs_public: e.target.checked })} />
        <label for="docs-public">Public manual: anyone can read /docs (customers, visitors)</label>
      </div>
      <h2>Help for new sign-ups</h2>
      <p class="muted small">
        Emails the owners of new sign-ups that have no server and no uptime check yet: once a day after signing up, and once more after
        four days. It needs email (SMTP) set up on the server. Sign-ups older than 8 days are never emailed, so turning it on doesn't write to
        old accounts. See who signed up under <a href="/admin/growth">Growth</a>.
      </p>
      <div class="check-row">
        <input id="onboarding" type="checkbox" checked={!!s.onboarding_emails} onChange={(e) => setS({ ...s, onboarding_emails: e.target.checked })} />
        <label for="onboarding">Send "connect your first server" emails</label>
      </div>
      <div class="form-actions"><button class="btn primary" type="submit">Save</button></div>
    </form>
  );
}
