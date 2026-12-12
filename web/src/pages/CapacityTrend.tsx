import "uplot/dist/uPlot.min.css";
import { useEffect, useMemo, useRef } from "react";
import uPlot from "uplot";
import { UPlot24 } from "../uplot24";
import { hoverTip } from "../components/hoverTip";
import { bytes, type Pool } from "../api";
import { fmtDayMonth } from "../format";
import { estateDaily } from "../data/estatetrend";
import { fitAxis } from "../axis";

// The estate's used space over the trend window (audit F120): every pool's daily high summed per day,
// a line per platform and the estate together, the pools' size dashed, and the estate's trend ahead.
// From the same /api/capacity answer the Overview already reads (no extra call).

const PLAT: [string, string, string][] = [["powermax", "PowerMax", "#4b3a9c"], ["ontap", "NetApp", "#e8902a"], ["powerflex", "PowerFlex", "#2f6b3a"], ["vast", "VAST", "#1f6f99"]];

export function EstateTrend({ pools, win }: { pools: Pool[]; win: string }) {
  const ref = useRef<HTMLDivElement>(null);
  const d = useMemo(() => estateDaily(pools), [pools]);
  const size = useMemo(() => pools.reduce((a, p) => a + (p.Total || 0), 0), [pools]);
  const perDay = useMemo(() => pools.reduce((a, p) => a + (p.New || p.Stale ? 0 : p.GrowthPerDay || 0), 0), [pools]);
  const plats = PLAT.filter(([k]) => d.by[k]);
  useEffect(() => {
    if (!ref.current || d.days.length < 2) return;
    const el = ref.current;
    const ts = [...d.days];
    const total: (number | null)[] = [...d.total];
    const lines: (number | null)[][] = plats.map(([k]) => [...d.by[k]]);
    const ahead: (number | null)[] = ts.map(() => null);
    if (perDay > 0) {
      const t0 = ts[ts.length - 1], u0 = d.total[d.total.length - 1];
      ahead[ahead.length - 1] = u0;
      for (let k = 7; k <= 90; k += 7) { ts.push(t0 + k * 86400); total.push(null); lines.forEach((l) => l.push(null)); ahead.push(Math.min(size, u0 + perDay * k)); }
    }
    const u = new UPlot24({
      width: el.clientWidth || 600, height: 180,
      series: [{}, { label: "Estate used", stroke: "#1e1b2e", width: 2, fill: "#1e1b2e10", value: (_u, v) => (v == null ? "–" : bytes(v)) },
        ...plats.map(([, l, c]) => ({ label: l, stroke: c, width: 1.5, value: (_u: uPlot, v: number | null) => (v == null ? "–" : bytes(v)) })),
        { label: "Trend ahead", stroke: "#1e1b2e", dash: [4, 4], width: 1.25, value: (_u, v) => (v == null ? "–" : bytes(v)) },
        { label: "Size of the pools", stroke: "#b4350f", dash: [6, 4], width: 1, value: (_u, v) => (v == null ? "–" : bytes(v)) }],
      axes: [{ space: 60, values: (_u, vs) => vs.map((t) => fmtDayMonth(t * 1000)) }, { size: fitAxis(56), values: (_u, vs) => vs.map((v) => bytes(v)) }],
      legend: { live: false }, cursor: { drag: { x: false, y: false } },
      // Values read out in a box inside the plot (hoverTip), so the legend never changes width under the cursor.
      plugins: [hoverTip({ fmt: (v) => bytes(v), skip: (l) => !l || l === "Size of the pools", time: (t) => fmtDayMonth(t * 1000) })],
      scales: { y: { range: (): uPlot.Range.MinMax => [0, size * 1.05] } },
    }, [ts, total, ...lines, ahead, ts.map(() => size)] as uPlot.AlignedData, el);
    const ro = new ResizeObserver(() => u.setSize({ width: el.clientWidth, height: 180 }));
    ro.observe(el);
    return () => { ro.disconnect(); u.destroy(); };
  }, [d, size, perDay, plats.length]);
  if (d.days.length < 2) return null;
  return (
    <section className="pn" aria-labelledby="h-estate-trend">
      <div className="ph">
        <h2 id="h-estate-trend">Used space over time<span className="count">{win.replace("d", " days")}</span></h2>
        <span className="note">Every pool's daily high, added up; dashed: the estate's trend ahead ({perDay > 0 ? `+${bytes(perDay)} a day` : "not growing"}) and the pools' size.</span>
      </div>
      <div className="pb ob-chart"><div ref={ref} /></div>
    </section>
  );
}
