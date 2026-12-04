// Bar chart of log counts over time, drawn as plain SVG: one series, so no
// legend; the card title names it. Hover a bar for its time and count.
import { useState } from 'preact/hooks';
import { fmtTime } from '../format.js';

export function Histogram({ data, height = 90 }) {
  const [hover, setHover] = useState(null);
  if (!data) return <div class="hist-empty muted">Loading…</div>;
  const { counts, start, step } = data;
  const max = Math.max(1, ...counts);
  const W = 1000; // viewBox width; the SVG scales to the card
  const gap = 2; // 2px surface gap between bars
  const bw = W / counts.length;
  const total = counts.reduce((a, b) => a + b, 0);
  return (
    <div class="hist" onMouseLeave={() => setHover(null)}>
      <svg viewBox={`0 0 ${W} ${height}`} preserveAspectRatio="none" role="img"
        aria-label={`Matching log lines over time, ${total} in total`}>
        <line x1="0" x2={W} y1={height - 0.5} y2={height - 0.5} class="hist-base" />
        {counts.map((c, i) => {
          const h = c === 0 ? 0 : Math.max(2, (c / max) * (height - 4));
          return (
            <g key={i} onMouseEnter={() => setHover(i)}>
              {/* Hit target: the full column, bigger than the bar itself. */}
              <rect x={i * bw} y="0" width={bw} height={height} fill="transparent" />
              {h > 0 && <rect x={i * bw + gap / 2} y={height - h} width={Math.max(1, bw - gap)} height={h} rx="2" class={`hist-bar${hover === i ? ' on' : ''}`} />}
            </g>
          );
        })}
      </svg>
      {hover != null && (
        <div class="hist-tip" style={{ left: `${((hover + 0.5) / counts.length) * 100}%` }}>
          <div class="muted">{fmtTime(start + hover * step, true)}</div>
          <b class="num">{counts[hover].toLocaleString()}</b> lines
        </div>
      )}
      <div class="hist-axis muted num">
        <span>{fmtTime(start, true)}</span>
        <span>{fmtTime(start + counts.length * step, true)}</span>
      </div>
    </div>
  );
}
