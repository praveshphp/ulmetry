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
  // A 401 from a login step carries a message (wrong password, wrong
  // code); elsewhere it means the session ended.
  if (res.status === 401 && !/^\/api\/v1\/auth\/(login|2fa)$/.test(path)) throw new UnauthorizedError('not logged in');
  if (res.status === 204) return null;
  const data = await res.json().catch(() => ({}));
  if (!res.ok) {
    // code is a machine-readable reason (e.g. "2fa_required", "unverified").
    const err = new Error(data.error || `HTTP ${res.status}`);
    err.status = res.status;
    err.code = data.code;
    throw err;
  }
  return data;
}

export const api = {
  me: () => request('GET', '/api/v1/auth/me'),
  login: (email, password) => request('POST', '/api/v1/auth/login', { email, password }),
  logout: () => request('POST', '/api/v1/auth/logout'),
  authConfig: () => request('GET', '/api/v1/auth/config'),
  loginSecondStep: (ticket, code) => request('POST', '/api/v1/auth/2fa', { ticket, code }),
  signup: (email, password, org_name, accept_terms, source) => request('POST', '/api/v1/auth/signup', { email, password, org_name, accept_terms, source }),
  verifyEmail: (token) => request('POST', '/api/v1/auth/verify', { token }),
  resendVerification: (email) => request('POST', '/api/v1/auth/resend-verification', { email }),
  forgotPassword: (email) => request('POST', '/api/v1/auth/forgot', { email }),
  resetPassword: (token, password) => request('POST', '/api/v1/auth/reset', { token, password }),
  switchOrg: (org_id) => request('POST', '/api/v1/auth/switch', { org_id }),
  createOrg: (name) => request('POST', '/api/v1/orgs', { name }),

  // Account (own password and two-factor login).
  changePassword: (current, next) => request('POST', '/api/v1/account/password', { current, new: next }),
  twoFactor: () => request('GET', '/api/v1/account/2fa'),
  setup2FA: (password) => request('POST', '/api/v1/account/2fa/setup', { password }),
  enable2FA: (code) => request('POST', '/api/v1/account/2fa/enable', { code }),
  disable2FA: (password, code) => request('POST', '/api/v1/account/2fa/disable', { password, code }),
  newRecoveryCodes: (password) => request('POST', '/api/v1/account/2fa/recovery-codes', { password }),
  deleteAccount: (password) => request('DELETE', '/api/v1/account', { password }),

  // Organisation settings, members, invites, API keys.
  org: () => request('GET', '/api/v1/org'),
  updateOrg: (o) => request('PUT', '/api/v1/org', o),
  deleteOrg: (confirm, password) => request('DELETE', '/api/v1/org', { confirm, password }),
  members: () => request('GET', '/api/v1/members'),
  setMemberRole: (id, role) => request('PUT', `/api/v1/members/${id}`, { role }),
  removeMember: (id) => request('DELETE', `/api/v1/members/${id}`),
  invite: (email, role) => request('POST', '/api/v1/invites', { email, role }),
  deleteInvite: (id) => request('DELETE', `/api/v1/invites/${id}`),
  showInvite: (token) => request('GET', `/api/v1/invites/accept/${encodeURIComponent(token)}`),
  acceptInvite: (token, password, accept_terms) => request('POST', `/api/v1/invites/accept/${encodeURIComponent(token)}`, { password, accept_terms }),
  keys: () => request('GET', '/api/v1/keys'),
  createKey: (name, kind) => request('POST', '/api/v1/keys', { name, kind }),
  revokeKey: (id) => request('DELETE', `/api/v1/keys/${id}`),

  // Super-admin backend.
  superOrgs: (q = '') => request('GET', `/api/v1/super/orgs?q=${encodeURIComponent(q)}`),
  superUpdateOrg: (id, u) => request('PUT', `/api/v1/super/orgs/${id}`, u),
  superDeleteOrg: (id, confirm) => request('DELETE', `/api/v1/super/orgs/${id}`, { confirm }),
  superPlans: () => request('GET', '/api/v1/super/plans'),
  superSavePlan: (p) => (p.id ? request('PUT', `/api/v1/super/plans/${p.id}`, p) : request('POST', '/api/v1/super/plans', p)),
  superDeletePlan: (id) => request('DELETE', `/api/v1/super/plans/${id}`),
  superUsers: (q = '') => request('GET', `/api/v1/super/users?q=${encodeURIComponent(q)}`),
  superUpdateUser: (id, u) => request('PUT', `/api/v1/super/users/${id}`, u),
  superDeleteUser: (id) => request('DELETE', `/api/v1/super/users/${id}`),
  superResetLink: (id) => request('POST', `/api/v1/super/users/${id}/reset-link`),
  superTrialSwitch: (planId, body) => request('POST', `/api/v1/super/plans/${planId}/trial`, body),
  superSettings: () => request('GET', '/api/v1/super/settings'),
  superSaveSettings: (s) => request('PUT', '/api/v1/super/settings', s),
  superSite: () => request('GET', '/api/v1/super/site'),
  superSaveSite: (c) => request('PUT', '/api/v1/super/site', c),
  superGrowth: (days) => request('GET', `/api/v1/super/growth?days=${days}`),
  superLegal: (kind) => request('GET', `/api/v1/super/legal/${kind}`),
  superPublishLegal: (kind, body) => request('PUT', `/api/v1/super/legal/${kind}`, { body }),
  superProbes: () => request('GET', '/api/v1/super/probes'),
  superCreateProbe: (name) => request('POST', '/api/v1/super/probes', { name }),
  superDeleteProbe: (id) => request('DELETE', `/api/v1/super/probes/${id}`),

  // Legal documents (public).
  legal: () => request('GET', '/api/v1/legal'),
  legalDoc: (kind) => request('GET', `/api/v1/legal/${encodeURIComponent(kind)}`),
  hosts: () => request('GET', '/api/v1/hosts'),
  host: (id) => request('GET', `/api/v1/hosts/${encodeURIComponent(id)}`),
  deleteHost: (id) => request('DELETE', `/api/v1/hosts/${encodeURIComponent(id)}`),

  // Uptime checks.
  checks: () => request('GET', '/api/v1/checks'),
  check: (id) => request('GET', `/api/v1/checks/${id}`),
  createCheck: (c) => request('POST', '/api/v1/checks', c),
  updateCheck: (id, c) => request('PUT', `/api/v1/checks/${id}`, c),
  deleteCheck: (id) => request('DELETE', `/api/v1/checks/${id}`),
  testCheck: (c) => request('POST', '/api/v1/checks/test', c),
  statusPage: () => request('GET', '/api/v1/status-page'),
  setStatusPage: (p) => request('PUT', '/api/v1/status-page', p),
  setStatusDomain: (domain) => request('PUT', '/api/v1/status-page/domain', { domain }),
  verifyStatusDomain: () => request('POST', '/api/v1/status-page/domain/verify'),
  billing: () => request('GET', '/api/v1/billing'),
  checkout: (plan_id) => request('POST', '/api/v1/billing/checkout', { plan_id }),
  billingPortal: () => request('POST', '/api/v1/billing/portal'),

  // Self-hosted licences: this server's key (self-hosted), or keys sold here (app.aivapour.com).
  license: () => request('GET', '/api/v1/super/license'),
  setLicense: (key) => request('PUT', '/api/v1/super/license', { key }),
  licenseCheckin: () => request('POST', '/api/v1/super/license/checkin'),
  selfHost: () => request('GET', '/api/v1/selfhost'),
  selfHostFree: () => request('POST', '/api/v1/selfhost/free'),
  selfHostCheckout: (hosts, interval) => request('POST', '/api/v1/selfhost/checkout', { hosts, interval }),
  superSelfHost: () => request('GET', '/api/v1/super/selfhost'),
  superSaveSelfHostOffer: (o) => request('PUT', '/api/v1/super/selfhost/offer', o),
  superCreateLicense: (l) => request('POST', '/api/v1/super/selfhost/licenses', l),
  superEditLicense: (id, l) => request('PATCH', `/api/v1/super/selfhost/licenses/${id}`, l),
  superLicenseKey: (id) => request('GET', `/api/v1/super/selfhost/licenses/${id}/key`),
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
