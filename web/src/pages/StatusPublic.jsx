// The public status page (/status/<slug>): no login, read-only, only the
// checks an org marked public, by name.
import { useEffect, useState } from 'preact/hooks';
import { api } from '../api.js';
import { Badge } from '../components/Form.jsx';
import { LegalLinks, useLegal } from './Legal.jsx';

const label = { up: ['good', 'Operational'], down: ['critical', 'Down'], unknown: ['unknown', 'Checking…'], paused: ['unknown', 'Paused'] };

// ownDomain: served on a status domain, where only this page exists, so
// the legal links (served by the app) are left out.
export function StatusPublic({ slug, ownDomain }) {
  const legal = useLegal(ownDomain);
  const [data, setData] = useState(null);
  const [error, setError] = useState(null);
  useEffect(() => {
    let timer;
    const load = () => api.publicStatus(slug).then((d) => { setData(d); setError(null); document.title = d.title; })
      .catch((e) => setError(e.message)).finally(() => { timer = setTimeout(load, 60000); });
    load();
    return () => clearTimeout(timer);
  }, [slug]);

  if (error) return <main class="status-public"><div class="card empty">This status page doesn’t exist or isn’t public.</div></main>;
  if (!data) return <main class="status-public muted">Loading…</main>;
  return (
    <main class="status-public">
      <h1>{data.title}</h1>
      <div class={`card banner ${data.all_up ? 'good' : 'critical'}`}>
        <Badge kind={data.all_up ? 'good' : 'critical'}>{data.all_up ? 'All systems operational' : 'Some systems are down'}</Badge>
      </div>
      <div class="card table-card">
        <table>
          <thead><tr><th>Service</th><th>Status</th><th class="r">24 h</th><th class="r">30 days</th></tr></thead>
          <tbody>
            {data.checks.map((c) => {
              const [k, l] = label[c.status] || label.unknown;
              return <tr><td>{c.name}</td><td><Badge kind={k}>{l}</Badge></td><td class="r">{c.uptime_24h.toFixed(2)}%</td><td class="r">{c.uptime_30d.toFixed(2)}%</td></tr>;
            })}
          </tbody>
        </table>
      </div>
      <p class="muted small">Updated {new Date(data.updated_at).toLocaleTimeString()} · refreshes every minute · Powered by Ulmetry</p>
      {!ownDomain && <LegalLinks versions={legal} external />}
    </main>
  );
}
