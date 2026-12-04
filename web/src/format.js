// Number and time formatting shared by tiles, tables and charts.

export function fmtPercent(v, digits = 1) {
  if (v == null || Number.isNaN(v)) return '–';
  return `${v.toFixed(v >= 100 ? 0 : digits)}%`;
}

const byteUnits = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];

// Decimal (SI) units, as disks and network links are sold.
export function fmtBytes(v, digits = 1) {
  if (v == null || Number.isNaN(v)) return '–';
  let i = 0;
  let n = Math.abs(v);
  while (n >= 1000 && i < byteUnits.length - 1) {
    n /= 1000;
    i++;
  }
  return `${(Math.sign(v) * n).toFixed(i === 0 ? 0 : digits)} ${byteUnits[i]}`;
}

export const fmtRate = (v) => (v == null || Number.isNaN(v) ? '–' : `${fmtBytes(v)}/s`);

export function fmtNumber(v, digits = 2) {
  if (v == null || Number.isNaN(v)) return '–';
  return v.toFixed(digits);
}

export function fmtDuration(seconds) {
  if (seconds == null || seconds < 0) return '–';
  const d = Math.floor(seconds / 86400);
  const h = Math.floor((seconds % 86400) / 3600);
  const m = Math.floor((seconds % 3600) / 60);
  if (d > 0) return `${d}d ${h}h`;
  if (h > 0) return `${h}h ${m}m`;
  if (m > 0) return `${m}m`;
  return `${Math.floor(seconds)}s`;
}

export function fmtAgo(iso) {
  if (!iso) return 'never';
  const s = (Date.now() - new Date(iso).getTime()) / 1000;
  if (s < 5) return 'just now';
  return `${fmtDuration(s)} ago`;
}

export function fmtTime(sec, withDate = false) {
  const d = new Date(sec * 1000);
  const t = d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' });
  return withDate ? `${d.toLocaleDateString([], { month: 'short', day: 'numeric' })} ${t}` : t;
}

// Status thresholds for utilisation percentages. Status colours always ship
// with a text label (never colour alone).
export function utilStatus(v) {
  if (v == null || Number.isNaN(v)) return { key: 'unknown', label: 'No data' };
  if (v >= 90) return { key: 'critical', label: 'Critical' };
  if (v >= 75) return { key: 'warning', label: 'High' };
  return { key: 'good', label: 'OK' };
}

// fmtMs formats seconds as "245 ms" or "1.24 s".
export function fmtMs(seconds) {
  if (seconds == null || Number.isNaN(seconds)) return '–';
  const ms = seconds * 1000;
  if (ms < 10) return `${ms.toFixed(1)} ms`;
  return ms < 1000 ? `${Math.round(ms)} ms` : `${(ms / 1000).toFixed(2)} s`;
}

export function fmtDateTime(iso) {
  if (!iso) return '–';
  return new Date(iso).toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
}

// fmtSpan is a human duration between two ISO times (end defaults to now).
export function fmtSpan(startIso, endIso) {
  const end = endIso ? new Date(endIso) : new Date();
  return fmtDuration((end - new Date(startIso)) / 1000);
}
