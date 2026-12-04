// Thin wrapper around the ulm-server JSON API. The session cookie is sent
// automatically (same origin), so there is no token handling here.

export class UnauthorizedError extends Error {}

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

  // Range query. Returns { start, end, step, series: [{labels, values}] }
  // with values aligned to timestamps start, start+step, ..., end.
  queryRange: (query, startSec, endSec) => {
    const q = new URLSearchParams({ query, start: String(startSec), end: String(endSec) });
    return request('GET', `/api/v1/metrics/query_range?${q}`);
  },
};
