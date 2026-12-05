// Thin wrapper around the ulm-server JSON API. The session cookie is sent
// automatically (same origin), so there is no token handling here.

export class UnauthorizedError extends Error {}

// logParams builds a query string; array values become repeated keys
// (host=1&host=2), empty values are left out.
function logParams(filters, extra = {}) {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries({ ...filters, ...extra })) {
    if (Array.isArray(v)) v.forEach((x) => q.append(k, String(x)));
    else if (v !== undefined && v !== null && v !== '') q.set(k, String(v));
  }
  return q;
}

async function request(method, path, body) {
  const opts = { method, headers: {}, credentials: 'same-origin' };
  if (body !== undefined) {
    opts.headers['Content-Type'] = 'application/json';
    opts.body = JSON.stringify(body);
  }
  const res = await fetch(path, opts);
  if (res.status === 401) throw new UnauthorizedError('not logged in');
  if (res.status === 204) return null;
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
  return data;
}

export const api = {
  me: () => request('GET', '/api/v1/auth/me'),
  login: (email, password) => request('POST', '/api/v1/auth/login', { email, password }),
  logout: () => request('POST', '/api/v1/auth/logout'),
  hosts: () => request('GET', '/api/v1/hosts'),
  host: (id) => request('GET', `/api/v1/hosts/${encodeURIComponent(id)}`),

  // Uptime checks.
  checks: () => request('GET', '/api/v1/checks'),
  check: (id) => request('GET', `/api/v1/checks/${id}`),
  createCheck: (c) => request('POST', '/api/v1/checks', c),
  updateCheck: (id, c) => request('PUT', `/api/v1/checks/${id}`, c),
  deleteCheck: (id) => request('DELETE', `/api/v1/checks/${id}`),
  testCheck: (c) => request('POST', '/api/v1/checks/test', c),
  statusPage: () => request('GET', '/api/v1/status-page'),
  setStatusPage: (p) => request('PUT', '/api/v1/status-page', p),
  publicStatus: (slug) => request('GET', `/api/v1/public/status/${encodeURIComponent(slug)}`),

  // APM (request metrics from access logs; traces from milestone 5).
  apmServices: (range, host) => request('GET', `/api/v1/apm/services?${logParams({ range, host })}`),
  apmEndpoints: (service, range, host, source) => request('GET', `/api/v1/apm/endpoints?${logParams({ service, range, host, source })}`),

  // Traces. filters = { start, end, service, route, errors (1), min_ms, sort, limit }
  tracesSearch: (filters) => request('GET', `/api/v1/traces/search?${logParams(filters)}`),
  trace: (id) => request('GET', `/api/v1/traces/${encodeURIComponent(id)}`),

  // Remote agent config (hostId 0 = all hosts of the org).
  agentConfig: (hostId = 0) => request('GET', `/api/v1/agent-config${hostId ? `?host_id=${hostId}` : ''}`),
  saveAgentConfig: (hostId, yaml) => request('PUT', `/api/v1/agent-config${hostId ? `?host_id=${hostId}` : ''}`, { yaml }),

  // Custom dashboards.
  dashboards: () => request('GET', '/api/v1/dashboards'),
  dashboard: (id) => request('GET', `/api/v1/dashboards/${id}`),
  createDashboard: (name, spec) => request('POST', '/api/v1/dashboards', { name, spec }),
  saveDashboard: (id, name, spec) => request('PUT', `/api/v1/dashboards/${id}`, { name, spec }),
  deleteDashboard: (id) => request('DELETE', `/api/v1/dashboards/${id}`),
  metricNames: () => request('GET', '/api/v1/metrics/names'),

  // Server admin.
  serverInfo: () => request('GET', '/api/v1/admin/server'),
  backups: () => request('GET', '/api/v1/admin/backups'),
  startBackup: () => request('POST', '/api/v1/admin/backups'),

  // Alerts.
  activeAlerts: () => request('GET', '/api/v1/alerts/active'),
  alertHistory: (before = 0) => request('GET', `/api/v1/alerts/history?limit=100${before ? `&before=${before}` : ''}`),
  rules: () => request('GET', '/api/v1/alerts/rules'),
  createRule: (r) => request('POST', '/api/v1/alerts/rules', r),
  updateRule: (id, r) => request('PUT', `/api/v1/alerts/rules/${id}`, r),
  deleteRule: (id) => request('DELETE', `/api/v1/alerts/rules/${id}`),
  channels: () => request('GET', '/api/v1/alerts/channels'),
  createChannel: (c) => request('POST', '/api/v1/alerts/channels', c),
  updateChannel: (id, c) => request('PUT', `/api/v1/alerts/channels/${id}`, c),
  deleteChannel: (id) => request('DELETE', `/api/v1/alerts/channels/${id}`),
  testChannel: (id) => request('POST', `/api/v1/alerts/channels/${id}/test`),
  silences: () => request('GET', '/api/v1/alerts/silences'),
  createSilence: (s) => request('POST', '/api/v1/alerts/silences', s),
  deleteSilence: (id) => request('DELETE', `/api/v1/alerts/silences/${id}`),

  // Logs. `filters` = { start, end (Unix s), host[], service[], level[], q }
  logsSearch: (filters, limit = 100, cursor = '') =>
    request('GET', `/api/v1/logs/search?${logParams(filters, { limit, cursor })}`),
  logsHistogram: (filters, buckets = 60) =>
    request('GET', `/api/v1/logs/histogram?${logParams(filters, { buckets })}`),
  logsLabels: () => request('GET', '/api/v1/logs/labels'),
  // Live tail via Server-Sent Events; returns the EventSource (call .close()).
  logsTail: (filters, onEntry, onDropped) => {
    const { start, end, ...live } = filters; // tail has no time range
    const es = new EventSource(`/api/v1/logs/tail?${logParams(live)}`);
    es.onmessage = (ev) => onEntry(JSON.parse(ev.data));
    es.addEventListener('dropped', (ev) => onDropped?.(Number(ev.data)));
    return es;
  },

  // Range query. Returns { start, end, step, series: [{labels, values}] }
  // with values aligned to timestamps start, start+step, ..., end.
  queryRange: (query, startSec, endSec) => {
    const q = new URLSearchParams({ query, start: String(startSec), end: String(endSec) });
    return request('GET', `/api/v1/metrics/query_range?${q}`);
  },
};
