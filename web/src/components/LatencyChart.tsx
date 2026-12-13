import { CHART_RANGES } from "./RangePicker";
import "uplot/dist/uPlot.min.css";
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import uPlot from "uplot";
import { UPlot24, gridStroke } from "../uplot24";
import { useQuery } from "@tanstack/react-query";
import { ApiError, fmtDateTime, fmtDayMonth, iopsShort, ms, type Change, type Latency } from "../api";
import { latencyQ } from "../queries";
import { DefMarkNote, defMarkPlugin, type DefMark } from "./DefMarks";
import { fitAxis } from "../axis";

/** Metric, legend label, colour, width, dash. */
export type ChartLine = [string, string, string, number, number[] | undefined];
/** A line from another answer (the array view), on its own time grid. */
export type ChartExtra = { key: string; label: string; stroke: string; dash?: number[]; points: [number, number][] };
/** A shaded band between two lines: upper metric, lower metric, fill. */
export type ChartBand = [string, string, string];
export type ChartUnit = "ms" | "IO/s" | "KB/s" | "%";

// The VM's. Aria gives 5-minute averages; where this Aria keeps them, the worst
// 20 s sample of each 5 minutes too (docs/sources.md, "Peaks"): a thin dashed line
// above the average with the space between shaded, so a short burst stays visible.
const AVG = "average of 5 min";
const PEAK = "worst 20 s in each 5 min (Aria)";
export const vmLines: ChartLine[] = [
  ["sanset_vm_write_latency_ms", `Write, ${AVG}`, "#cf3f1c", 1.5, undefined],
  ["sanset_vm_read_latency_ms", `Read, ${AVG}`, "#4b3a9c", 1.5, undefined],
  ["sanset_vm_write_latency_peak_ms", `Write, ${PEAK}`, "rgba(207,63,28,.7)", 1, [4, 3]],
  ["sanset_vm_read_latency_peak_ms", `Read, ${PEAK}`, "rgba(75,58,156,.7)", 1, [4, 3]],
  ["sanset_vm_latency_peak_ms", `Read and write, ${PEAK}`, "rgba(232,144,42,.9)", 1, [4, 3]],
];
export const vmIopsLines: ChartLine[] = [
  ["sanset_vm_write_iops", `Write, ${AVG}`, "#cf3f1c", 1.5, undefined],
  ["sanset_vm_read_iops", `Read, ${AVG}`, "#4b3a9c", 1.5, undefined],
  ["sanset_vm_write_iops_peak", `Write, ${PEAK}`, "rgba(207,63,28,.7)", 1, [4, 3]],
  ["sanset_vm_read_iops_peak", `Read, ${PEAK}`, "rgba(75,58,156,.7)", 1, [4, 3]],
];
export const vmKbpsLines: ChartLine[] = [
  ["sanset_vm_write_kbps", `Write, ${AVG}`, "#cf3f1c", 1.5, undefined],
  ["sanset_vm_read_kbps", `Read, ${AVG}`, "#4b3a9c", 1.5, undefined],
  ["sanset_vm_write_kbps_peak", `Write, ${PEAK}`, "rgba(207,63,28,.7)", 1, [4, 3]],
  ["sanset_vm_read_kbps_peak", `Read, ${PEAK}`, "rgba(75,58,156,.7)", 1, [4, 3]],
];
// Where this Aria keeps no IOPS or throughput peak: the highest 5-min average in each step (the API sends it when a
// step holds several 5-min samples). Dotted, and never called a peak: it is an average, not the worst moment.
const MAX5 = "highest 5-min average in each step";
export const vmIopsMax5Lines: ChartLine[] = [
  ["sanset_vm_write_iops_max5", `Write, ${MAX5}`, "rgba(207,63,28,.6)", 1, [1, 3]],
  ["sanset_vm_read_iops_max5", `Read, ${MAX5}`, "rgba(75,58,156,.6)", 1, [1, 3]],
];
export const vmKbpsMax5Lines: ChartLine[] = [
  ["sanset_vm_write_kbps_max5", `Write, ${MAX5}`, "rgba(207,63,28,.6)", 1, [1, 3]],
  ["sanset_vm_read_kbps_max5", `Read, ${MAX5}`, "rgba(75,58,156,.6)", 1, [1, 3]],
];
// The CPU view: how busy the VM's vCPUs are and how long they waited for a physical CPU (ready), from Aria or
// the vcenter source, whichever feeds this VM (never both).
export const vmCpuLines: ChartLine[] = [
  ["sanset_vm_cpu_usage_pct", `CPU used, ${AVG}`, "#4b3a9c", 1.5, undefined],
  ["sanset_vm_cpu_ready_pct", `CPU ready (waiting for a physical CPU), ${AVG}`, "#cf3f1c", 1.5, undefined],
];
// The CPU view's worst 5 min per step (a longer range): the highest 5-min average of used and ready.
export const vmCpuMax5Lines: ChartLine[] = [
  ["sanset_vm_cpu_usage_pct_max5", `CPU used, ${MAX5}`, "rgba(75,58,156,.6)", 1, [1, 3]],
  ["sanset_vm_cpu_ready_pct_max5", `CPU ready, ${MAX5}`, "rgba(207,63,28,.6)", 1, [1, 3]],
];
export const vmBands: ChartBand[] = [
  ["sanset_vm_write_latency_peak_ms", "sanset_vm_write_latency_ms", "rgba(207,63,28,.06)"],
  ["sanset_vm_read_latency_peak_ms", "sanset_vm_read_latency_ms", "rgba(75,58,156,.035)"],
  ["sanset_vm_write_iops_peak", "sanset_vm_write_iops", "rgba(207,63,28,.06)"],
  ["sanset_vm_read_iops_peak", "sanset_vm_read_iops", "rgba(75,58,156,.035)"],
  ["sanset_vm_write_kbps_peak", "sanset_vm_write_kbps", "rgba(207,63,28,.06)"],
  ["sanset_vm_read_kbps_peak", "sanset_vm_read_kbps", "rgba(75,58,156,.035)"],
  ["sanset_vm_write_iops_max5", "sanset_vm_write_iops", "rgba(207,63,28,.04)"],
  ["sanset_vm_read_iops_max5", "sanset_vm_read_iops", "rgba(75,58,156,.03)"],
  ["sanset_vm_write_kbps_max5", "sanset_vm_write_kbps", "rgba(207,63,28,.04)"],
  ["sanset_vm_read_kbps_max5", "sanset_vm_read_kbps", "rgba(75,58,156,.03)"],
];
const fmtUnit: Record<ChartUnit, (v: number) => string> = {
  ms: (v) => ms(v),
  "IO/s": (v) => `${iopsShort(v)} IO/s`,
  "KB/s": (v) => (v >= 1024 ? `${(v / 1024).toFixed(1)} MB/s` : `${Math.round(v)} KB/s`),
  "%": (v) => `${v < 10 ? v.toFixed(1) : Math.round(v)} %`,
};
const HEIGHT = 190;
const NORMAL_STROKE = "rgba(30,27,46,.55)";
const BAND_FILL = "rgba(75,58,156,.08)";

/** The stored hour-of-week normal and band top over the chart's range, or null while the VM is learning. */
function seasonal(d: Latency): [[number, number][], [number, number][]] | null {
  const n = d.Series.normal?.[0]?.Points;
  const hi = d.Series.band_high?.[0]?.Points;
  return n?.length && hi?.length ? [n, hi] : null;
}
const GRID = { stroke: gridStroke, width: 1 };
const AXIS_FONT = "11px Inter, sans-serif";
const pad = (n: number) => String(n).padStart(2, "0");
const hhmm = (t: number) => { const d = new Date(t * 1000); return `${pad(d.getHours())}:${pad(d.getMinutes())}`; };
const dayMon = (t: number) => fmtDayMonth(t * 1000);

// changeMarks draws a dashed line at each change on the VM's path, so a
// latency step can be read against what changed just before it.
function changeMarks(marks: Change[]): uPlot.Plugin {
  return {
    hooks: {
      draw: (u) => {
        const ctx = u.ctx;
        const [x0, x1] = [u.scales.x.min ?? 0, u.scales.x.max ?? 0];
        ctx.save();
        ctx.strokeStyle = "#8a5a00";
        ctx.fillStyle = "#8a5a00";
        ctx.lineWidth = 1.5 * devicePixelRatio;
        ctx.setLineDash([5 * devicePixelRatio, 4 * devicePixelRatio]);
        ctx.font = `600 ${11 * devicePixelRatio}px Inter, sans-serif`;
        const seen = new Set<number>();
        for (const m of marks) {
          const t = Date.parse(m.At) / 1000;
          if (t < x0 || t > x1 || seen.has(t)) continue;
          seen.add(t);
          const x = Math.round(u.valToPos(t, "x", true));
          ctx.beginPath();
          ctx.moveTo(x, u.bbox.top);
          ctx.lineTo(x, u.bbox.top + u.bbox.height);
          ctx.stroke();
          ctx.fillText("change", x + 4 * devicePixelRatio, u.bbox.top + 12 * devicePixelRatio);
        }
        ctx.restore();
      },
    },
  };
}

/** The past view's chosen time: one plain dashed line, "you are here". Not a change, so not counted as one. */
function atMarkPlugin(at: string | undefined): uPlot.Plugin {
  return {
    hooks: {
      draw: (u) => {
        const t = at ? Date.parse(at) / 1000 : NaN;
        if (!(t >= (u.scales.x.min ?? Infinity) && t <= (u.scales.x.max ?? -Infinity))) return;
        const ctx = u.ctx;
        const x = Math.round(u.valToPos(t, "x", true));
        ctx.save();
        ctx.strokeStyle = "#1e1b2e";
        ctx.fillStyle = "#1e1b2e";
        ctx.lineWidth = 1.5 * devicePixelRatio;
        ctx.setLineDash([5 * devicePixelRatio, 4 * devicePixelRatio]);
        ctx.font = `600 ${11 * devicePixelRatio}px Inter, sans-serif`;
        ctx.beginPath();
        ctx.moveTo(x, u.bbox.top);
        ctx.lineTo(x, u.bbox.top + u.bbox.height);
        ctx.stroke();
        ctx.fillText("you are here", x + 4 * devicePixelRatio, u.bbox.top + 12 * devicePixelRatio);
        ctx.restore();
      },
    },
  };
}

/** The write latency's 4-week normal as a thin dotted line, so the step above it reads at a glance. */
function normalLine(normal: number | null | undefined): uPlot.Plugin {
  return {
    hooks: {
      draw: (u) => {
        if (normal == null || !(normal > 0)) return;
        const max = u.scales.y.max ?? 0;
        if (normal > max) return;
        const ctx = u.ctx;
        const y = Math.round(u.valToPos(normal, "y", true));
        ctx.save();
        ctx.strokeStyle = "rgba(30,27,46,.45)";
        ctx.lineWidth = 1 * devicePixelRatio;
        ctx.setLineDash([2 * devicePixelRatio, 3 * devicePixelRatio]);
        ctx.beginPath();
        ctx.moveTo(u.bbox.left, y);
        ctx.lineTo(u.bbox.left + u.bbox.width, y);
        ctx.stroke();
        ctx.restore();
      },
    },
  };
}

/** The slow limit as a dashed red line with a small label, so anyone can read when the line is in trouble. */
function slowZone(at: number | null | undefined): uPlot.Plugin {
  return {
    hooks: {
      draw: (u) => {
        if (at == null || !(at > 0)) return;
        const max = u.scales.y.max ?? 0;
        if (at >= max) return;
        const ctx = u.ctx;
        const y = Math.round(u.valToPos(at, "y", true));
        ctx.save();
        ctx.strokeStyle = "rgba(207,63,28,.45)";
        ctx.lineWidth = 1 * devicePixelRatio;
        ctx.setLineDash([6 * devicePixelRatio, 4 * devicePixelRatio]);
        ctx.beginPath();
        ctx.moveTo(u.bbox.left, y);
        ctx.lineTo(u.bbox.left + u.bbox.width, y);
        ctx.stroke();
        ctx.fillStyle = "#b4350f";
        ctx.font = `600 ${11 * devicePixelRatio}px Inter, sans-serif`;
        // The label on a white chip just above the line at the left, so a data line never runs through it.
        const label = `slow above ${at < 10 ? at.toFixed(1) : Math.round(at)} ms`;
        const pad = 4 * devicePixelRatio;
        const w = ctx.measureText(label).width + 2 * pad;
        const h = 16 * devicePixelRatio;
        const lx = u.bbox.left + 6 * devicePixelRatio;
        const ly = Math.max(u.bbox.top, y - h - 2 * devicePixelRatio);
        ctx.setLineDash([]);
        ctx.fillStyle = "rgba(255,255,255,.92)";
        ctx.fillRect(lx, ly, w, h);
        ctx.fillStyle = "#b4350f";
        ctx.textAlign = "left";
        ctx.textBaseline = "middle";
        ctx.fillText(label, lx + pad, ly + h / 2);
        ctx.restore();
      },
    },
  };
}

const noMarks: Change[] = [];
const noDefMarks: DefMark[] = [];
const rangeText: Record<string, string> = Object.fromEntries(CHART_RANGES.map(([k, , w]) => [k, w]));

/** "3 path changes at Dec 7 16:23", or "4 path changes: Dec 7 16:23 (3), Dec 3 21:23": one entry per dashed line. */
function markText(shown: Change[]): string {
  const at = new Map<string, number>();
  for (const m of shown) { const k = fmtDateTime(m.At); at.set(k, (at.get(k) ?? 0) + 1); }
  const n = shown.length;
  const head = `${n} path change${n > 1 ? "s" : ""}`;
  if (at.size === 1) return `${head} at ${[...at.keys()][0]}`;
  const list = [...at].slice(0, 3).map(([t, c]) => (c > 1 ? `${t} (${c})` : t)).join(", ");
  return `${head}: ${list}${at.size > 3 ? ` and ${at.size - 3} more times` : ""}`;
}

/**
 * A latency chart with the hour-of-week normal band when there is one. The VM's by default; a storage
 * object (device page) passes its own query, lines and empty text.
 */
export function LatencyChart({ vc, name, range, marks = noMarks, normal, query, lines: allLines = vmLines, empty: emptyText, slowAt, unit = "ms", bands: bandDefs, extra, below, defMarks = noDefMarks, win, chosenAt }: {
  vc: string; name: string; range: string; marks?: Change[]; normal?: number | null; slowAt?: number | null;
  query?: ReturnType<typeof latencyQ>; lines?: ChartLine[]; empty?: string;
  /** The y axis: latency (the default) with its slow limit and normal band, or IOPS or throughput without them. */
  unit?: ChartUnit;
  /** Shaded between two of the lines (a peak above its average), when both have data. */
  bands?: ChartBand[];
  /** Lines from another answer on their own time grid (the array view, every minute). */
  extra?: ChartExtra[];
  /** Under the legend: a note or the overlay's controls. */
  below?: ReactNode;
  /** "Definition changed" markers: a source upgrade changed how the number is computed (docs/definition-changes.md). */
  defMarks?: DefMark[];
  /** The x axis: [from, to] in seconds (chartWindow), so the chart draws the chosen range, not just its data. */
  win?: [number, number];
  /** The past view's chosen time (ISO): drawn as a plain "you are here" line, not as a change. */
  chosenAt?: string;
}) {
  const q = useQuery(query ?? latencyQ(vc, name, range));
  const isMs = unit === "ms";
  const fmt = fmtUnit[unit];
  // Only the lines this answer has (a peak this Aria does not keep is not in the legend); all when none has data.
  const lines = useMemo(() => {
    const has = allLines.filter(([m]) => q.data?.Series[m]?.length);
    return has.length ? has : allLines;
  }, [allLines, q.data]);
  const extras = extra ?? noExtra;
  const el = useRef<HTMLDivElement>(null);
  const data = useRef<uPlot.AlignedData | null>(null);
  // What data.current was built from. A switch of lines (Latency -> IOPS -> Latency) renders once before the
  // effect rebuilds it: the legend must not read the old view's columns then (site crash 2026-12-10).
  const built = useRef<{ lines: ChartLine[]; extras: ChartExtra[]; band: boolean } | null>(null);
  const [hover, setHover] = useState<number | null>(null);
  // Bumped when new data is merged, so the legend's "now" values render without waiting for a hover.
  const [, setDrawn] = useState(0);
  // The marks only matter by their times: a refetch with the same changes does not redraw the chart.
  const markKey = marks.map((m) => m.At).join("|");
  const plugin = useMemo(() => changeMarks(marks), [markKey]);
  const hasBand = isMs && !!(q.data && seasonal(q.data));
  const norm = useMemo(() => normalLine(hasBand || !isMs ? null : normal), [normal, hasBand, isMs]);
  const zone = useMemo(() => slowZone(isMs ? slowAt : null), [slowAt, isMs]);
  const defKey = defMarks.map((m) => m.At + m.Text).join("|");
  const defPlug = useMemo(() => defMarkPlugin(defMarks), [defKey]);
  const atPlug = useMemo(() => atMarkPlugin(chosenAt), [chosenAt]);

  useEffect(() => {
    if (!q.data || !el.current) return;
    // Merge every series onto one time axis. The 5-minute lines leave the array view's minutes in between
    // undefined (drawn across), and a missing 5-minute point null (a gap).
    const ts = new Set<number>();
    const pick = lines.map(([m]) => q.data.Series[m]?.[0]?.Points ?? []);
    pick.forEach((pts) => pts.forEach(([t]) => ts.add(t)));
    const own = new Set(ts);
    extras.forEach((e) => e.points.forEach(([t]) => ts.add(t)));
    const x = [...ts].sort((a, b) => a - b);
    const align = (pts: [number, number][]) => {
      const m = new Map(pts.map(([t, v]) => [t, v]));
      return x.map((t) => m.get(t) ?? (own.has(t) ? null : undefined));
    };
    const alignExtra = (pts: [number, number][]) => {
      const m = new Map(pts.map(([t, v]) => [t, v]));
      return x.map((t) => m.get(t));
    };
    const ys: (number | null | undefined)[][] = pick.map(align);
    // The normal for this hour of the week (same hour, last 5 weeks) and the top of its band, when the VM has one.
    const band = isMs ? seasonal(q.data) : null;
    if (band) ys.push(align(band[0]), align(band[1]));
    extras.forEach((e) => ys.push(alignExtra(e.points)));
    const idxOf = (m: string) => lines.findIndex(([k]) => k === m) + 1;
    const peakBands = (bandDefs ?? []).filter(([hi, lo]) => idxOf(hi) > 0 && idxOf(lo) > 0)
      .map(([hi, lo, fill]) => ({ series: [idxOf(hi), idxOf(lo)] as [number, number], fill }));
    const multiDay = win ? win[1] - win[0] > 2 * 86400 : x.length > 1 && x[x.length - 1] - x[0] > 2 * 86400;
    data.current = [x, ...ys] as uPlot.AlignedData;
    built.current = { lines, extras, band: !!band };
    setHover(null);
    setDrawn((n) => n + 1);
    const plot = new UPlot24(
      {
        width: el.current.clientWidth,
        height: HEIGHT,
        legend: { show: false },
        // Latency always from 0, so a line's height reads as its size; the slow limit stays in view when it is near.
        scales: { ...(win ? { x: { time: true, range: (): uPlot.Range.MinMax => [win[0], win[1]] } } : {}), y: { range: (_u: uPlot, _min: number, max: number) => [0, Math.max(max, isMs && slowAt != null && slowAt > 0 && slowAt < max * 3 ? slowAt * 1.15 : 0, isMs ? 1 : 0, 1e-6) * 1.08] } },
        cursor: { points: { size: 6 } },
        series: [{}, ...lines.map(([, label, stroke, width, dash]) => ({ label, stroke, width, dash, spanGaps: false, points: { show: false } })),
          ...(band ? [{ label: "Normal", stroke: NORMAL_STROKE, width: 1, dash: [2, 3], spanGaps: true, points: { show: false } },
            { label: "Band", stroke: "transparent", width: 0, spanGaps: true, points: { show: false } }] : []),
          ...extras.map((e) => ({ label: e.label, stroke: e.stroke, width: 1.25, dash: e.dash, spanGaps: true, points: { show: false } }))],
        bands: [...(band ? [{ series: [lines.length + 2, lines.length + 1] as [number, number], fill: BAND_FILL }] : []), ...peakBands],
        axes: [
          { stroke: "#6a6175", font: AXIS_FONT, grid: GRID, ticks: { show: false }, size: 30,
            values: (_u: uPlot, splits: number[]) => splits.map((t) => (multiDay ? (new Date(t * 1000).getHours() === 0 ? dayMon(t) : hhmm(t)) : hhmm(t))).map((l, i, a) => (i > 0 && l === a[i - 1] ? "" : l)) }, // a few minutes of data: no repeated "23:15"
          { stroke: "#6a6175", font: AXIS_FONT, grid: GRID, ticks: { show: false }, size: fitAxis(unit === "ms" ? 40 : 48), label: unit === "KB/s" ? "KB/s" : unit, labelSize: 14, labelFont: AXIS_FONT,
            values: unit === "ms" ? undefined : (_u: uPlot, splits: number[]) => splits.map((v) => (unit === "%" ? `${Math.round(v * 10) / 10}` : iopsShort(v))) },
        ],
        hooks: { setCursor: [(u) => setHover(u.cursor.idx ?? null)] },
        plugins: [zone, plugin, norm, defPlug, atPlug],
      },
      data.current,
      el.current,
    );
    const ro = new ResizeObserver(() => el.current && plot.setSize({ width: el.current.clientWidth, height: HEIGHT }));
    ro.observe(el.current);
    return () => {
      ro.disconnect();
      plot.destroy();
    };
  }, [q.data, plugin, norm, zone, lines, slowAt, extras, unit, bandDefs, defPlug, atPlug, win?.[0], win?.[1]]);

  if (q.isError) {
    const e = q.error;
    return <div className="note">{e instanceof ApiError && e.status === 503 ? "Latency needs the metrics store (vmauth_url); not configured on this API." : `Latency not available: ${e.message}`}</div>;
  }
  if (q.isPending) return <div className="lat-wrap" role="status" aria-label="Loading latency"><div className="skel" style={{ height: HEIGHT }} /></div>;
  const empty = lines.every(([m]) => !(q.data.Series[m]?.length)) && extras.length === 0;
  if (empty) return <div className="lat-wrap lat-empty note">{emptyText ?? "No samples from Aria for this VM"} in the last {rangeText[range] ?? range}.</div>;
  const shown = visibleMarks(marks, q.data);
  const b = built.current;
  const d = b && b.lines === lines && b.extras === extras && b.band === hasBand ? data.current : null;
  // At rest the legend reads the latest sample ("now"); under the cursor, the hovered one.
  const last = d ? d[0].length - 1 : -1;
  const idx = hover ?? (last >= 0 ? last : null);
  const at = idx != null && d ? (d[0][idx] as number | undefined) : undefined;
  return (
    <div className={`lat-wrap${q.isPlaceholderData ? " stale" : ""}`} aria-busy={q.isPlaceholderData}>
      <ul className="lat-legend" aria-label="Legend">
        {lines.map(([m, label, stroke, , dash], i) => {
          const v = idx != null && d ? (hover == null ? lastVal(d[i + 1] as (number | null)[]) : valAt(d, i + 1, idx)) : undefined;
          return (
            <li key={m}>
              <span className="lat-sw" style={{ borderTop: `2px ${dash ? "dashed" : "solid"} ${stroke}` }} aria-hidden="true" />
              {label}
              {at != null && <b>{v != null ? fmt(v) : "–"}</b>}
            </li>
          );
        })}
        {extras.map((e, j) => {
          const col = lines.length + (hasBand ? 2 : 0) + j + 1;
          const v = idx != null && d && d.length > col ? (hover == null ? lastVal(d[col] as (number | null)[]) : valAt(d, col, idx)) : undefined;
          return (
            <li key={e.key}>
              <span className="lat-sw" style={{ borderTop: `2px dotted ${e.stroke}` }} aria-hidden="true" />
              {e.label}
              {at != null && <b>{v != null ? fmt(v) : "–"}</b>}
            </li>
          );
        })}
        {hasBand && (
          <li title="Mean of the same hour over the last 5 weeks. Shaded: the normal band; above it and over the slow limit is off normal.">
            <span className="lat-sw" style={{ borderTop: `1px dashed ${NORMAL_STROKE}`, background: BAND_FILL }} aria-hidden="true" />
            Normal this hour{at != null && d && d.length > lines.length + 1 && <b>{(() => { const v = hover == null ? lastVal(d[lines.length + 1] as (number | null)[]) : (d[lines.length + 1][idx!] as number | null); return v != null ? ms(v) : "–"; })()}</b>}
          </li>
        )}
        {!hasBand && normal != null && normal > 0 && (
          <li>
            <span className="lat-sw" style={{ borderTop: "1px dotted rgba(30,27,46,.6)" }} aria-hidden="true" />
            Write normal<b>{ms(normal)}</b>
          </li>
        )}
        {at != null && <li className="lat-at">{hover == null ? "now" : multiDayLabel(at, d)}</li>}
        {slowAt != null && slowAt > 0 && <li className="lat-key">Lower is better.{hasBand ? " Grey band: its usual range for this hour." : ""} Over the red dashed line counts as slow.</li>}
      </ul>
      {below}
      {q.data.NormalError && <p className="note muted" title={q.data.NormalError}>Normal band not readable just now; the lines are drawn without it.</p>}
      <div ref={el} className="lat-plot" role="img" aria-label={`${unit === "%" ? "CPU" : unit === "ms" ? "Latency" : unit === "IO/s" ? "IOPS" : "Throughput"} of ${name}, ${chosenAt ? `around ${fmtDateTime(chosenAt)}` : `last ${rangeText[range] ?? range}`}`} onMouseLeave={() => setHover(null)} />
      <DefMarkNote marks={defMarks.filter((m) => { const t = Date.parse(m.At) / 1000; return d != null && d[0].length > 0 && t >= (d[0][0] as number) && t <= (d[0][d[0].length - 1] as number); })} />
      {shown.length > 0 && (
        <p className="note chg-marks">
          <span className="chg-dash" aria-hidden="true" />
          <span>
            {markText(shown)}. <a href="#h-chg">See What changed</a>.
          </span>
        </p>
      )}
    </div>
  );
}

const noExtra: ChartExtra[] = [];

/** A line's value at the hovered time; on a minute another line adds, its own point of the last 5 minutes. */
function valAt(d: uPlot.AlignedData, col: number, idx: number): number | null {
  const ys = d[col] as (number | null | undefined)[] | undefined;
  const x = d[0] as number[];
  if (!ys) return null;
  for (let j = idx; j >= 0 && x[idx] - x[j] < 300; j--) if (ys[j] !== undefined) return ys[j] ?? null;
  return null;
}

/** A series' newest sample that is not a gap. */
function lastVal(ys: (number | null)[] | undefined): number | null {
  if (!ys) return null;
  for (let i = ys.length - 1; i >= 0; i--) if (ys[i] != null) return ys[i];
  return null;
}

/** The hovered time: HH:MM, with the day when the chart spans several days. */
function multiDayLabel(t: number, d: uPlot.AlignedData | null): string {
  const x = d?.[0] ?? [];
  const multi = x.length > 1 && (x[x.length - 1] as number) - (x[0] as number) > 86400;
  return multi ? `${dayMon(t)} ${hhmm(t)}` : hhmm(t);
}

function visibleMarks(marks: Change[], d: Latency): Change[] {
  let lo = Infinity;
  let hi = -Infinity;
  for (const ss of Object.values(d.Series)) for (const s of ss) for (const [t] of s.Points) { lo = Math.min(lo, t); hi = Math.max(hi, t); }
  return marks.filter((m) => { const t = Date.parse(m.At) / 1000; return t >= lo && t <= hi; });
}
