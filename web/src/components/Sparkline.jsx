// A tiny trend line for table cells: no axes, one series, its shape only.
// The accessible label carries the numbers.
export function Sparkline({ values, width = 90, height = 22, label }) {
  if (!values || values.length < 2) return <span class="muted">–</span>;
  const max = Math.max(...values);
  const min = Math.min(0, ...values);
  const span = max - min || 1;
  const pts = values.map((v, i) => {
    const x = (i / (values.length - 1)) * (width - 2) + 1;
    const y = height - 2 - ((v - min) / span) * (height - 4);
    return `${x.toFixed(1)},${y.toFixed(1)}`;
  });
  return (
    <svg class="spark" width={width} height={height} viewBox={`0 0 ${width} ${height}`} role="img"
      aria-label={label || `trend from ${values[0].toFixed(1)} to ${values[values.length - 1].toFixed(1)}, peak ${max.toFixed(1)}`}>
      <polyline points={pts.join(' ')} fill="none" stroke="var(--series-1)" stroke-width="1.5" stroke-linejoin="round" stroke-linecap="round" />
    </svg>
  );
}
