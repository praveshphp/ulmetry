// Remote agent config editor: YAML that agents fetch from the server and
// apply on top of their local file, without a restart. hostId = 0 edits
// the org-wide config; a host's own config is applied on top of it.
import { useEffect, useState } from 'preact/hooks';
import { api } from '../api.js';
import { Badge } from './Form.jsx';

const EXAMPLE = `# Applied on top of each agent's local agent.yaml. A section set here
# replaces the local one. Allowed: interval, process_interval,
# top_processes, logs, apm, checks.
logs:
  files:
    - path: /var/log/nginx/access.log
      service: nginx
      parser: access
checks:
  - name: mysql
    type: tcp
    target: 127.0.0.1:3306
`;

export function AgentConfig({ hostId = 0, status }) {
  const [text, setText] = useState(null);
  const [saved, setSaved] = useState('');
  const [orgYAML, setOrgYAML] = useState('');
  const [msg, setMsg] = useState(null);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    api.agentConfig(hostId).then((d) => {
      const own = hostId ? d.config.host_yaml : d.config.org_yaml;
      setText(own);
      setSaved(own);
      setOrgYAML(d.config.org_yaml);
    }).catch((e) => setMsg({ kind: 'critical', text: e.message }));
  }, [hostId]);

  const save = async (value) => {
    setBusy(true);
    setMsg(null);
    try {
      await api.saveAgentConfig(hostId, value);
      setSaved(value);
      setText(value);
      setMsg({ kind: 'good', text: value.trim() ? 'Saved. Agents pick it up within about 10 seconds.' : 'Removed.' });
    } catch (e) {
      setMsg({ kind: 'critical', text: e.message }); // validation errors from the server
    } finally {
      setBusy(false);
    }
  };

  if (text === null) return <div class="card editor"><h2>Agent config</h2>{msg ? <div class="error">{msg.text}</div> : <span class="muted">Loading…</span>}</div>;
  const dirty = text !== saved;
  return (
    <div class="card editor">
      <div class="panel-head">
        <h2>{hostId ? 'Agent config for this host' : 'Agent config for all hosts'}</h2>
        {status && (status.expected === '0' && status.applied === '0' ? null
          : status.in_sync ? <Badge kind="good">Agent up to date</Badge> : <Badge kind="warning">Waiting for the agent</Badge>)}
      </div>
      <p class="muted small">
        {hostId
          ? <>Applied on top of the all-hosts config{orgYAML.trim() ? '' : ' (none set)'} and the agent’s local file. </>
          : <>Every agent in this organisation applies this on top of its local <code>agent.yaml</code>. </>}
        Changes reach agents within about 10 seconds; they restart their collectors without restarting the process.
      </p>
      <label class="sr-only" for={`agentcfg-${hostId}`}>Agent config YAML</label>
      <textarea id={`agentcfg-${hostId}`} class="code-input" rows={Math.min(24, Math.max(8, text.split('\n').length + 1))}
        spellcheck={false} placeholder={EXAMPLE} value={text} onInput={(e) => setText(e.currentTarget.value)} />
      {msg && <div class={`callout ${msg.kind}`}>{msg.text}</div>}
      <div class="form-actions">
        <button class="btn primary" disabled={!dirty || busy} onClick={() => save(text)}>{busy ? 'Saving…' : 'Save'}</button>
        {saved.trim() && <button class="btn ghost" disabled={busy} onClick={() => save('')}>Remove</button>}
        {!text.trim() && <button class="btn ghost" onClick={() => setText(EXAMPLE)}>Insert example</button>}
      </div>
    </div>
  );
}
