// Time-series chart backed by uPlot (draws 100k+ points in milliseconds).
//
// Props:
//   title, unit ('percent' | 'bytes' | 'rate' | 'number'), queries,
//   range {start, end} in Unix seconds, refreshKey (changes trigger refetch),
//   theme (changes re-create the chart with the new colours).
// Each entry of `queries` is { query, label: (labels) => string }.
// Series colour follows the series' label (its entity), never its position
// in the response, so a series keeps its colour across refreshes.
import { useEffect, useRef, useState } from 'preact/hooks';
import uPlot from 'uplot';
import 'uplot/dist/uPlot.min.css';
import { api } from '../api.js';
import { fmtBytes, fmtMs, fmtNumber, fmtPercent, fmtRate, fmtTime } from '../format.js';

const formatters = {
  percent: (v) => fmtPercent(v),
  bytes: (v) => fmtBytes(v),
  rate: (v) => fmtRate(v),
  number: (v) => fmtNumber(v),
  seconds: (v) => fmtMs(v),
};

// Reads a CSS custom property (resolved for the current theme).
const cssVar = (name) => getComputedStyle(document.documentElement).getPropertyValue(name).trim();

export function Chart({ title, subtitle, unit = 'number', queries, range, refreshKey, theme, colorFor, yMax }) {
  const bodyRef = useRef(null);
  const plotRef = useRef(null);
  const tipRef = useRef(null);
  const [state, setState] = useState({ loading: true, error: null, data: null, names: [] });
  const [showTable, setShowTable] = useState(false);
  const fmt = formatters[unit] || formatters.number;

  // Fetch: run every query for the same range and merge the columns. All
  // queries share start/end, so the server picks the same step for each and
  // the timestamps line up.
  useEffect(() => {
    let cancelled = false;
    Promise.all(queries.map((q) => api.queryRange(q.query, range.start, range.end)))
      .then((results) => {
        if (cancelled) return;
        const first = results[0];
        const n = Math.round((first.end - first.start) / first.step) + 1;
        const ts = Array.from({ length: n }, (_, i) => first.start + i * first.step);
        const names = [];
        const cols = [];
        results.forEach((res, qi) => {
          const sorted = [...res.series].sort((a, b) =>
            queries[qi].label(a.labels).localeCompare(queries[qi].label(b.labels)));
          for (const s of sorted) {
            names.push(queries[qi].label(s.labels));
            cols.push(s.values);
          }
        });
        setState({ loading: false, error: null, data: [ts, ...cols], names });
      })
      .catch((err) => !cancelled && setState((s) => ({ ...s, loading: false, error: err.message })));
    return () => { cancelled = true; };
  }, [range.start, range.end, refreshKey, queries]);

  // Draw (or redraw) the uPlot instance when data, theme or size changes.
  useEffect(() => {
    const el = bodyRef.current;
    if (!el || !state.data || state.names.length === 0) return;

    const grid = cssVar('--grid');
    const axisInk = cssVar('--text-2');
    const axis = {
      stroke: axisInk,
      grid: { stroke: grid, width: 1 },
      ticks: { stroke: grid, width: 1, size: 4 },
      font: '11px system-ui, sans-serif',
    };
    const multi = state.names.length > 1;
    const opts = {
      width: el.clientWidth,
      height: 200,
      padding: [8, 24, 0, 0], // right padding keeps the last time label inside the card
      cursor: { y: false, points: { size: 8 } }, // vertical crosshair, ≥8px hover markers
      legend: { show: multi, live: false }, // legend for ≥2 series; none for one
      scales: {
        x: { time: true },
        y: { range: (u, min, max) => [Math.min(0, min), yMax != null ? Math.max(yMax, max) : (max > 0 ? max * 1.1 : 1)] },
      },
      axes: [
        { ...axis },
        { ...axis, size: 64, values: (u, splits) => splits.map((v) => (unit === "percent" ? fmtPercent(v, tickDigits(splits)) : fmt(v))) },
      ],
      series: [
        {},
        ...state.names.map((name, i) => ({
          label: name,
          stroke: cssVar(colorFor ? colorFor(name, i) : `--series-${(i % 8) + 1}`),
          width: 2,
          points: { show: false },
          spanGaps: false, // a gap in data stays a gap
          value: (u, v) => fmt(v),
        })),
      ],
      plugins: [tooltipPlugin(tipRef, fmt)],
    };
    const data = state.data.map((col, i) => (i === 0 ? col : col.map((v) => (v == null ? null : v))));
    plotRef.current?.destroy();
    plotRef.current = new uPlot(opts, data, el);

    // Keep the chart as wide as its card.
    const ro = new ResizeObserver(() => plotRef.current?.setSize({ width: el.clientWidth, height: 200 }));
    ro.observe(el);
    return () => {
      ro.disconnect();
      plotRef.current?.destroy();
      plotRef.current = null;
    };
  }, [state.data, state.names, theme]);

  const noData = state.data && state.names.length === 0;
  return (
    <div class="card chart">
      <div class="chart-head">
        <h3>{title}</h3>
        <span class="sub">
          {subtitle}
          {state.data && state.names.length > 0 && (
            <button class="btn ghost" style="padding:0 6px;font-size:12px" onClick={() => setShowTable(!showTable)}>
              {showTable ? 'Chart' : 'Table'}
            </button>
          )}
        </span>
      </div>
      <div class="chart-body" style={showTable ? 'display:none' : ''}>
        <div ref={bodyRef} />
        <div ref={tipRef} class="tooltip" />
        {state.loading && !state.data && <div class="chart-msg">Loading…</div>}
        {state.error && <div class="chart-msg">Couldn’t load: {state.error}</div>}
        {noData && <div class="chart-msg">No data in this time range</div>}
      </div>
      {showTable && state.data && <DataTable data={state.data} names={state.names} fmt={fmt} />}
    </div>
  );
}

// Accessible alternative to the chart: the most recent 30 points as a table.
function DataTable({ data, names, fmt }) {
  const ts = data[0];
  const rows = [];
  for (let i = ts.length - 1; i >= 0 && rows.length < 30; i--) {
    if (names.some((_, s) => data[s + 1][i] != null)) rows.push(i);
  }
  return (
    <div class="data-table">
      <table>
        <thead>
          <tr><th>Time</th>{names.map((n) => <th class="r">{n}</th>)}</tr>
        </thead>
        <tbody>
          {rows.map((i) => (
            <tr><td class="num">{fmtTime(ts[i], true)}</td>{names.map((_, s) => <td class="r">{fmt(data[s + 1][i])}</td>)}</tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

// tooltipPlugin shows a crosshair tooltip listing every series' value at
// the hovered time. It positions a plain div inside the chart body.
function tooltipPlugin(tipRef, fmt) {
  return {
    hooks: {
      setCursor: (u) => {
        const tip = tipRef.current;
        if (!tip) return;
        const idx = u.cursor.idx;
        if (idx == null || u.cursor.left < 0) {
          tip.style.display = 'none';
          return;
        }
        const rows = u.series.slice(1).map((s, i) => {
          if (!s.show) return '';
          const v = u.data[i + 1][idx];
          return `<div class="row"><span class="sw" style="background:${s.stroke()}"></span>` +
            `<span>${escapeHTML(s.label)}</span><span class="v">${escapeHTML(fmt(v))}</span></div>`;
        });
        tip.innerHTML = `<div class="t">${fmtTime(u.data[0][idx], true)}</div>${rows.join('')}`;
        tip.style.display = 'block';
        // Flip to the left of the cursor near the right edge.
        const left = u.cursor.left + u.bbox.left / devicePixelRatio;
        const flip = left + tip.offsetWidth + 16 > u.over.clientWidth + u.bbox.left / devicePixelRatio;
        tip.style.left = `${flip ? left - tip.offsetWidth - 12 : left + 12}px`;
        tip.style.top = `${Math.max(0, u.cursor.top - 10)}px`;
      },
    },
  };
}

function escapeHTML(s) {
  return String(s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
}

// tickDigits picks enough decimals that neighbouring axis ticks differ
// (e.g. 0.02%, 0.04% instead of 0.0%, 0.0% on a nearly idle CPU).
function tickDigits(splits) {
  const step = splits.length > 1 ? Math.abs(splits[1] - splits[0]) : 1;
  return step >= 1 ? 0 : step >= 0.1 ? 1 : step >= 0.01 ? 2 : 3;
}
