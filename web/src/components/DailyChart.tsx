import { useEffect, useRef, useState } from "react";

interface Day {
  day: string; // YYYY-MM-DD
  total: number;
  blocked: number;
}

const H = 180;
const PAD = { top: 12, right: 8, bottom: 26, left: 44 };
const GAP = 2; // surface gap between stacked segments
const R = 4; // rounded data-end radius

function niceMax(v: number): number {
  if (v <= 0) return 10;
  const p = Math.pow(10, Math.floor(Math.log10(v)));
  for (const m of [1, 2, 2.5, 5, 10]) if (m * p >= v) return m * p;
  return 10 * p;
}

// Path for a bar whose top corners are rounded and whose base sits square on the baseline.
function topRounded(x: number, y: number, w: number, h: number, r: number): string {
  const rr = Math.min(r, w / 2, h);
  return `M${x},${y + h} V${y + rr} Q${x},${y} ${x + rr},${y} H${x + w - rr} Q${x + w},${y} ${x + w},${y + rr} V${y + h} Z`;
}

function label(day: string): string {
  const d = new Date(day + "T12:00:00");
  return d.toLocaleDateString(undefined, { month: "short", day: "numeric" });
}

const fmt = (n: number) => n.toLocaleString();

/** Stacked daily bars: allowed (bottom) and blocked (top). */
export default function DailyChart({ days }: { days: Day[] }) {
  const [hover, setHover] = useState<number | null>(null);
  const [asTable, setAsTable] = useState(false);
  const scrollRef = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(600);
  useEffect(() => {
    const el = scrollRef.current;
    if (!el) return;
    const ro = new ResizeObserver(() => setWidth(el.clientWidth));
    ro.observe(el);
    return () => ro.disconnect();
  }, [asTable]);
  // Fill the card; scroll horizontally only when there are too many days to fit.
  const W = Math.max(width, days.length * 18 + PAD.left + PAD.right);
  const max = niceMax(Math.max(0, ...days.map((d) => d.total)));
  const plotH = H - PAD.top - PAD.bottom;
  const plotW = W - PAD.left - PAD.right;
  const slot = plotW / Math.max(1, days.length);
  const barW = Math.min(28, slot * 0.6);
  const y = (v: number) => PAD.top + plotH - (v / max) * plotH;
  const ticks = [0, max / 2, max];
  const labelEvery = Math.ceil(days.length / 10);

  return (
    <figure className="viz-root chart">
      <div className="chart-head">
        <ul className="legend" aria-label="Legend">
          <li><span className="swatch" style={{ background: "var(--series-1)" }} />Allowed</li>
          <li><span className="swatch" style={{ background: "var(--series-2)" }} />Blocked</li>
        </ul>
        <button className="link" onClick={() => setAsTable((t) => !t)}>{asTable ? "Show chart" : "Show table"}</button>
      </div>
      {asTable ? (
        <div className="table-wrap">
          <table>
            <thead><tr><th>Day</th><th className="num">Allowed</th><th className="num">Blocked</th><th className="num">Total</th></tr></thead>
            <tbody>
              {days.map((d) => (
                <tr key={d.day}><td>{label(d.day)}</td><td className="num">{fmt(d.total - d.blocked)}</td><td className="num">{fmt(d.blocked)}</td><td className="num">{fmt(d.total)}</td></tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        <div className="chart-scroll" ref={scrollRef}>
          <div className="chart-box" style={{ width: W }}>
            <svg width={W} height={H} role="img" aria-label="Queries per day, allowed and blocked">
              {ticks.map((t) => (
                <g key={t}>
                  <line x1={PAD.left} x2={W - PAD.right} y1={y(t)} y2={y(t)} className="grid" />
                  <text x={PAD.left - 6} y={y(t)} className="tick" textAnchor="end" dominantBaseline="middle">{fmt(t)}</text>
                </g>
              ))}
              {days.map((d, i) => {
                const cx = PAD.left + slot * i + slot / 2;
                const x = cx - barW / 2;
                const allowed = d.total - d.blocked;
                const allowedTop = y(allowed);
                const allowedH = PAD.top + plotH - allowedTop;
                const blockedH = (d.blocked / max) * plotH;
                const hasBlocked = d.blocked > 0;
                const segGap = hasBlocked && allowed > 0 ? GAP : 0;
                return (
                  <g key={d.day} opacity={hover === null || hover === i ? 1 : 0.55}>
                    {allowed > 0 && (
                      hasBlocked
                        ? <rect x={x} y={allowedTop} width={barW} height={Math.max(0, allowedH)} fill="var(--series-1)" />
                        : <path d={topRounded(x, allowedTop, barW, Math.max(0, allowedH), R)} fill="var(--series-1)" />
                    )}
                    {hasBlocked && (
                      <path d={topRounded(x, allowedTop - segGap - blockedH, barW, Math.max(1, blockedH), R)} fill="var(--series-2)" />
                    )}
                    {i % labelEvery === 0 && (
                      <text x={cx} y={H - 8} className="tick" textAnchor="middle">{label(d.day)}</text>
                    )}
                    {/* Hit target: the full column, wider than the bar. */}
                    <rect
                      x={PAD.left + slot * i}
                      y={PAD.top}
                      width={slot}
                      height={plotH}
                      fill="transparent"
                      onMouseEnter={() => setHover(i)}
                      onMouseLeave={() => setHover(null)}
                    />
                  </g>
                );
              })}
            </svg>
            {hover !== null && days[hover] && (
              <div
                className="tooltip"
                style={{ left: PAD.left + slot * hover + slot / 2, top: Math.max(0, y(days[hover].total) - 8) }}
                role="status"
              >
                <strong>{label(days[hover].day)}</strong>
                <div><span className="swatch" style={{ background: "var(--series-1)" }} />Allowed {fmt(days[hover].total - days[hover].blocked)}</div>
                <div><span className="swatch" style={{ background: "var(--series-2)" }} />Blocked {fmt(days[hover].blocked)}</div>
              </div>
            )}
          </div>
        </div>
      )}
    </figure>
  );
}
