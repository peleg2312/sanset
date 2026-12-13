// ChangeChart: "What changed" under a port: the port's busy % and TxWait and the
// VM that rose most, over the last hours, with a marker where it began.
import "uplot/dist/uPlot.min.css";
import { useEffect, useRef } from "react";
import uPlot from "uplot";
import { UPlot24, gridStroke } from "../uplot24";
import { fitAxis } from "../axis";
import { hoverTip } from "./hoverTip";

const HEIGHT = 140;
const GRID = { stroke: gridStroke, width: 1 };
const AXIS_FONT = "11px Inter, sans-serif";
const VMC = "#4b3a9c";
const UTIL = "rgba(30,27,46,.55)";
const WAIT = "#cf3f1c";
const pad = (n: number) => String(n).padStart(2, "0");
export const hhmm = (t: number) => { const d = new Date(t * 1000); return `${pad(d.getHours())}:${pad(d.getMinutes())}`; };

type Band = { Lo: [number, number][]; Hi: [number, number][] };
export type Timeline = { Start: number; End: number; Step: number; Busy: [number, number][]; TxWait: [number, number][]; VM?: string; VMMBps?: [number, number][]; Since?: number; BusyUsual?: Band; VMUsual?: Band };

export function ChangeChart({ t }: { t: Timeline }) {
  const el = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!el.current) return;
    const ts = new Set<number>();
    for (const l of [t.Busy, t.TxWait, t.VMMBps ?? []]) for (const [x] of l) ts.add(x);
    const x = [...ts].sort((a, b) => a - b);
    if (x.length < 2) return;
    const align = (pts: [number, number][]) => { const m = new Map(pts); return x.map((k) => m.get(k) ?? null); };
    const since = t.Since;
    const plot = new UPlot24({
      width: el.current.clientWidth, height: HEIGHT, legend: { show: false }, cursor: { points: { size: 5 } },
      plugins: [hoverTip({ fmt: (v, i) => (i === 1 ? (v >= 1000 ? `${(v / 1000).toFixed(1)} GB/s` : `${Math.round(v)} MB/s`) : `${Math.round(v)}%`), time: hhmm })],
      scales: { pct: { range: (_u, _lo, hi) => [0, Math.max(10, Math.min(100, Math.ceil((hi || 0) / 10) * 10))] } },
      series: [
        {},
        { label: "VM MB/s", stroke: VMC, width: 2, fill: "rgba(75,58,156,.08)", points: { show: false } },
        { label: "Busy", stroke: UTIL, width: 1, dash: [4, 3], scale: "pct", points: { show: false } },
        { label: "TxWait", stroke: WAIT, width: 1.5, scale: "pct", points: { show: false } },
        // the usual band: the same hours on earlier days, lowest to highest
        { label: "busy usual hi", stroke: "rgba(30,27,46,.25)", width: 0.5, scale: "pct", points: { show: false } },
        { label: "busy usual lo", stroke: "rgba(30,27,46,.25)", width: 0.5, scale: "pct", points: { show: false } },
        { label: "vm usual hi", stroke: "rgba(75,58,156,.3)", width: 0.5, points: { show: false } },
        { label: "vm usual lo", stroke: "rgba(75,58,156,.3)", width: 0.5, points: { show: false } },
      ],
      bands: [{ series: [4, 5], fill: "rgba(30,27,46,.07)" }, { series: [6, 7], fill: "rgba(75,58,156,.12)" }],
      axes: [
        { stroke: "#6a6175", font: AXIS_FONT, grid: GRID, ticks: { show: false }, size: 26, values: (_u: uPlot, s: number[]) => s.map(hhmm) },
        { stroke: "#6a6175", font: AXIS_FONT, grid: GRID, ticks: { show: false }, size: fitAxis(64), values: (_u: uPlot, s: number[]) => s.map((v) => (v >= 1000 ? `${(v / 1000).toFixed(1)} GB/s` : `${Math.round(v)} MB/s`)) },
        { scale: "pct", side: 1, stroke: "#6a6175", font: AXIS_FONT, grid: { show: false }, ticks: { show: false }, size: fitAxis(36), values: (_u: uPlot, s: number[]) => s.map((v) => `${v}%`) },
      ],
      hooks: since ? { draw: [(u: uPlot) => {
        const cx = Math.round(u.valToPos(since, "x", true));
        const ctx = u.ctx;
        ctx.save();
        ctx.strokeStyle = WAIT; ctx.setLineDash([3, 3]); ctx.lineWidth = 1.5;
        ctx.beginPath(); ctx.moveTo(cx, u.bbox.top); ctx.lineTo(cx, u.bbox.top + u.bbox.height); ctx.stroke();
        ctx.setLineDash([]); ctx.fillStyle = WAIT; ctx.font = `600 ${Math.round(11 * (window.devicePixelRatio || 1))}px Inter, sans-serif`;
        ctx.fillText(`began ${hhmm(since)}`, cx - ctx.measureText(`began ${hhmm(since)}`).width - 6, u.bbox.top + u.bbox.height / 2);
        ctx.restore();
      }] } : {},
    }, [x, align(t.VMMBps ?? []), align(t.Busy), align(t.TxWait), align(t.BusyUsual?.Hi ?? []), align(t.BusyUsual?.Lo ?? []), align(t.VMUsual?.Hi ?? []), align(t.VMUsual?.Lo ?? [])] as uPlot.AlignedData, el.current);
    const ro = new ResizeObserver(() => el.current && plot.setSize({ width: el.current.clientWidth, height: HEIGHT }));
    ro.observe(el.current);
    return () => { ro.disconnect(); plot.destroy(); };
  }, [t]);
  return (
    <div>
      <ul className="lat-legend" aria-label="Legend">
        {t.VM && <li><span className="lat-sw" style={{ borderTop: `2px solid ${VMC}` }} aria-hidden="true" />{t.VM} MB/s</li>}
        <li><span className="lat-sw" style={{ borderTop: `1px dashed ${UTIL}` }} aria-hidden="true" />Port busy</li>
        <li><span className="lat-sw" style={{ borderTop: `2px solid ${WAIT}` }} aria-hidden="true" />TxWait</li>
        {(t.BusyUsual || t.VMUsual) && <li title="The same hours yesterday, 2 and 3 days ago and a week ago: lowest to highest"><span className="lat-sw vr-band" aria-hidden="true" />Shaded: usual at this hour</li>}
      </ul>
      <div ref={el} className="lat-plot" role="img" aria-label="What changed on this port, last hours" />
    </div>
  );
}
