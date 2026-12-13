import { RangePicker, chartWindow, rangeWords, useChartRange } from "../components/RangePicker";
import "uplot/dist/uPlot.min.css";
import "./objects.css";
import { Fragment, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { Link, useLocation, useParams } from "react-router-dom";
import { useUrlState } from "../components/urlState";
import { useQuery } from "@tanstack/react-query";
import uPlot from "uplot";
import { UPlot24 } from "../uplot24";
import { hoverTip } from "../components/hoverTip";
import { api, num, serialsShort, type DefMarker, type ObjCapacity, type ObjCell, type ObjMetric, type ObjPageResp, type ObjSeriesSet, type ObjTable } from "../api";
import { Failed, Loading } from "../components/Status";
import { fmtDateTime, rateBytes, ratio, windowLabel } from "../format";
import { DefMarkNote, defMarkPlugin, defPlatform, useDefMarks } from "../components/DefMarks";
import { StaleNote } from "../components/Stale";
import { axisMBs, fitAxis, xAxis24 } from "../axis";

// One page for every object SANset knows that has no page of its own (NetApp volume,
// aggregate, node, SVM; PowerMax SRP, director, port; PowerFlex pool, SDS, SDC;
// datastore, vCenter, cluster...). The API decides what to show (internal/api/obj.go);
// this draws it the same way for every kind: what it sits in, the verdict in plain
// words, its numbers (now, average, peak, normal, limit), history, problems and the
// objects below it, busiest first.


/** A value with its unit, short. */
export function fmtObj(v: number | null | undefined, unit?: string): string {
  if (v == null || !isFinite(v)) return "–";
  switch (unit) {
    case "ms": return v < 10 ? `${v.toFixed(v < 1 ? 2 : 1)} ms` : `${Math.round(v)} ms`;
    case "us": return fmtObj(v / 1000, "ms");
    case "%": return `${v < 10 ? v.toFixed(1) : Math.round(v)}%`;
    case "ratio": return `${(v * 100).toFixed(v < 0.1 ? 1 : 0)}%`;
    case "iops": return `${short(v)} IOPS`;
    case "MB/s": return v >= 1000 ? rateBytes(v * 1e6) : `${v < 10 ? v.toFixed(1) : num(Math.round(v))} MB/s`; // 176 GB/s, not 176,161 MB/s
    case "bytes": return bytes(v);
    case "x": return `×${v < 10 ? v.toFixed(1) : Math.round(v)}`;
    case "/s": return `${short(v)}/s`;
    case "count": return num(Math.round(v));
    case "/min": return `${short(v)}/min`;
    case "KB": return `${v < 10 ? v.toFixed(1) : Math.round(v)} KB`;
    case "dBm": return `${v.toFixed(1)} dBm`;
    case "days": return `${Math.round(v)} days`;
    case undefined: case "": return short(v);
  }
  return `${short(v)} ${unit}`;
}

/** A y-axis tick: big rates in k/M units so the label stays short (120 GB/s). */
function axisVal(v: number, unit?: string): string {
  if (unit === "%" && v > 0 && v < 0.1) return `${+v.toPrecision(1)}%`; // a tiny TxWait axis read "0.0%, 0.0%, 0.0%"
  return unit === "MB/s" ? axisMBs(v) : fmtObj(v, unit);
}

/** A count axis steps by whole numbers, so small counts never read "1, 1, 0" (UX audit F76). */
function countAxis(unit: string | undefined): Partial<uPlot.Axis> {
  return unit === "count" || unit === "/min" ? { incrs: [1, 2, 5, 10, 20, 50, 100, 200, 500, 1000, 2000, 5000, 10000, 1e5, 1e6] } : {};
}

function short(v: number): string {
  const a = Math.abs(v);
  if (a >= 1e6) return `${(v / 1e6).toFixed(1)}M`;
  if (a >= 1e4) return `${Math.round(v / 1e3)}k`;
  if (a >= 1e3) return `${(v / 1e3).toFixed(1)}k`;
  if (a >= 10 || Number.isInteger(v)) return `${Math.round(v)}`;
  return v.toFixed(1);
}

function bytes(v: number): string {
  const u = ["B", "KB", "MB", "GB", "TB", "PB"];
  let i = 0;
  while (Math.abs(v) >= 1024 && i < u.length - 1) { v /= 1024; i++; }
  return `${v >= 100 || i === 0 ? Math.round(v) : v.toFixed(1)} ${u[i]}`;
}

const toneIcon: Record<string, string> = { crit: "✕", warn: "!", ok: "✓", unknown: "?", info: "i" };

function Tone({ t }: { t?: string }) {
  return <span className={`ob-ico ${t || "info"}`} aria-hidden="true">{toneIcon[t || "info"] ?? "i"}</span>;
}

/** One number: now big, then average, peak, normal, and a bar to its limit. */
function Tile({ m }: { m: ObjMetric }) {
  const lim = m.Limit && m.Now != null ? Math.min(1, m.Now / m.Limit) : null;
  return (
    <div className={`ob-tile ${m.Tone ?? ""}`} title={m.Note || undefined}>
      <small>{m.Label}{/headroom/i.test(m.Label) ? <span className="muted"> · {windowLabel("now")}</span> : null}</small>
      <b className={m.Tone === "crit" ? "crit" : m.Tone === "warn" ? "warn" : undefined}>{fmtObj(m.Now, m.Unit)}</b>
      <span className="ob-sub">
        avg {fmtObj(m.Avg, m.Unit)} · {m.Lower ? "low" : "peak"} {fmtObj(m.Peak, m.Unit)}{m.PeakAt ? <span className="muted" title={fmtDateTime(m.PeakAt * 1000)}> @{new Date(m.PeakAt * 1000).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", hour12: false })}</span> : null}
      </span>
      {m.Normal != null && <span className="ob-sub">normal {fmtObj(m.Normal, m.Unit)}{m.Now != null && m.Normal > 0 && m.Now / m.Normal >= 1.5 ? <b className="ob-x"> ×{(m.Now / m.Normal).toFixed(1)}</b> : null}</span>}
      {lim != null && (
        <span className="ob-lim" title={`${m.LimitLabel ?? "Limit"} ${fmtObj(m.Limit, m.Unit)}`}>
          <i style={{ width: `${Math.round(lim * 100)}%` }} className={lim >= 0.95 ? "crit" : lim >= 0.8 ? "warn" : ""} />
          <em>{Math.round(lim * 100)}% of {m.LimitLabel ?? "limit"} {fmtObj(m.Limit, m.Unit)}</em>
        </span>
      )}
      {m.Note && m.Tone && m.Tone !== "ok" && <span className="ob-note">{m.Note}</span>}
    </div>
  );
}

const COLORS = ["#cf3f1c", "#4b3a9c", "#e8902a", "#2f6b3a", "#7a5c99", "#a35a0c"];

/** The history of the metrics of one group (same unit) on one chart, with limits dashed. */
function Chart({ ms, title, defs = [], win }: { ms: ObjMetric[]; title: string; defs?: DefMarker[]; win?: [number, number] }) {
  const ref = useRef<HTMLDivElement>(null);
  const unit = ms[0]?.Unit;
  // A new definition at an upgrade (docs/definition-changes.md): on latency and space charts.
  const fam = unit === "ms" || unit === "us" ? "latency" : unit === "bytes" ? "capacity" : "workload";
  const marks = defs.filter((m) => m.Family === fam);
  const markKey = marks.map((m) => m.ID).join("|");
  const data = useMemo(() => {
    const ts = [...new Set(ms.flatMap((m) => (m.Points ?? []).map((p) => p[0])))].sort((a, b) => a - b);
    const idx = new Map(ts.map((t, i) => [t, i]));
    const cols: (number | null)[][] = ms.map((m) => {
      const c: (number | null)[] = new Array(ts.length).fill(null);
      for (const [t, v] of m.Points ?? []) c[idx.get(t)!] = v;
      return c;
    });
    const lims = ms.filter((m) => m.Limit).map((m) => ts.map(() => m.Limit!));
    return { ts, cols, lims };
  }, [ms]);
  useEffect(() => {
    if (!ref.current || data.ts.length < 2) return;
    const el = ref.current;
    const series: uPlot.Series[] = [{}];
    ms.forEach((m, i) => series.push({ label: m.Label, stroke: COLORS[i % COLORS.length], width: 1.5, value: (_u, v) => fmtObj(v, unit) }));
    ms.filter((m) => m.Limit).forEach((m) => series.push({ label: `${m.LimitLabel ?? "limit"}`, stroke: "#b4350f", dash: [6, 4], width: 1, value: (_u, v) => fmtObj(v, unit) }));
    const u = new UPlot24({
      width: el.clientWidth || 600, height: 170, series,
      axes: [xAxis24, { size: fitAxis(56), values: (_u, vs) => vs.map((v) => axisVal(v, unit)), ...countAxis(unit) }],
      legend: { live: true }, cursor: { drag: { x: false, y: false } }, plugins: [defMarkPlugin(marks)],
      // Every chart on the page spans the page's range, whatever its own samples cover.
      scales: { ...(win ? { x: { time: true, range: (): uPlot.Range.MinMax => [win[0], win[1]] } } : {}), y: { range: (_u, lo, hi) => [Math.min(0, lo), hi > 0 ? hi * 1.1 : 1] } },
    }, [data.ts, ...data.cols, ...data.lims] as uPlot.AlignedData, el);
    const ro = new ResizeObserver(() => u.setSize({ width: el.clientWidth, height: 170 }));
    ro.observe(el);
    return () => { ro.disconnect(); u.destroy(); };
  }, [data, ms, unit, markKey, win?.[0], win?.[1]]);
  if (data.ts.length < 2) return null;
  const inRange = marks.filter((m) => { const t = Date.parse(m.At) / 1000; return t >= data.ts[0] && t <= data.ts[data.ts.length - 1]; });
  return (
    <div className="ob-chart">
      <h3>{title}</h3>
      <div ref={ref} />
      <DefMarkNote marks={inRange} />
    </div>
  );
}

// ---- The Totals row (audit 2026-12-11 WP3): the object's own load, and a pool's space. ----
// Lines from metrics marked Total (internal/api/obj.go): IOPS, MB/s and rate-weighted latency of the
// object itself, each with its usual range (10th-90th percentile of the 7 days before) as a band and
// its limit dashed. Drawn above the tabs on every object page, and on the array, host and incident
// pages through ObjTotals.

/** A vertical mark on a chart: an incident's start, a signal's start or end. */
export type ChartMark = { t: number; label: string; color?: string; dash?: boolean };

function markPlugin(marks: ChartMark[]): uPlot.Plugin {
  return {
    hooks: {
      draw: (u) => {
        if (!marks.length) return;
        const ctx = u.ctx, r = devicePixelRatio;
        const [x0, x1] = [u.scales.x.min ?? 0, u.scales.x.max ?? 0];
        ctx.save();
        ctx.font = `600 ${11 * r}px Inter, sans-serif`;
        ctx.textBaseline = "top";
        ctx.textAlign = "left";
        for (const m of marks) {
          if (!(m.t >= x0 && m.t <= x1)) continue;
          const x = Math.round(u.valToPos(m.t, "x", true));
          ctx.strokeStyle = m.color ?? "#1e1b2e";
          ctx.lineWidth = (m.dash ? 1 : 1.5) * r;
          ctx.setLineDash(m.dash ? [3 * r, 3 * r] : []);
          ctx.beginPath();
          ctx.moveTo(x, u.bbox.top);
          ctx.lineTo(x, u.bbox.top + u.bbox.height);
          ctx.stroke();
          if (m.label) {
            const w = ctx.measureText(m.label).width + 8 * r;
            const right = x + w + 4 * r <= u.bbox.left + u.bbox.width;
            const lx = right ? x + 3 * r : x - w - 3 * r;
            ctx.fillStyle = "rgba(255,255,255,.9)";
            ctx.fillRect(lx, u.bbox.top + 2 * r, w, 15 * r);
            ctx.fillStyle = m.color ?? "#1e1b2e";
            ctx.fillText(m.label, lx + 4 * r, u.bbox.top + 4 * r);
          }
        }
        ctx.restore();
      },
    },
  };
}

const TOTAL_COLORS = ["#4b3a9c", "#e8902a", "#2f6b3a", "#cf3f1c"];
const TOTAL_ORDER = ["iops", "mbps", "latency"];
const totalTitle: Record<string, string> = { iops: "IOPS", mbps: "Throughput", latency: "Latency", Cache: "Cache write pending", busy: "How busy" };

/** One Totals chart: a line per metric of one group, its usual range as a band, its limit dashed, marks. */
function TotalChart({ ms, title, win, marks = [] }: { ms: ObjMetric[]; title: string; win?: [number, number]; marks?: ChartMark[] }) {
  const ref = useRef<HTMLDivElement>(null);
  const [at, setAt] = useState<number | null>(null);
  const unit = ms[0]?.Unit;
  const data = useMemo(() => {
    const ts = [...new Set(ms.flatMap((m) => (m.Points ?? []).map((p) => p[0])))].sort((a, b) => a - b);
    const idx = new Map(ts.map((t, i) => [t, i]));
    const cols: (number | null)[][] = ms.map((m) => {
      const c: (number | null)[] = new Array(ts.length).fill(null);
      for (const [t, v] of m.Points ?? []) c[idx.get(t)!] = v;
      return c;
    });
    const banded = ms.map((m, i) => ({ m, i })).filter(({ m }) => m.NormalLo != null && m.NormalHi != null);
    const bands = banded.flatMap(({ m }) => [ts.map(() => m.NormalHi!), ts.map(() => m.NormalLo!)]);
    const lims = ms.filter((m) => m.Limit).map((m) => ts.map(() => m.Limit!));
    return { ts, cols, banded, bands, lims };
  }, [ms]);
  const markKey = marks.map((m) => `${m.t}${m.label}`).join("|");
  useEffect(() => {
    if (!ref.current || data.ts.length < 2) return;
    const el = ref.current;
    const series: uPlot.Series[] = [{}];
    ms.forEach((m, i) => series.push({ label: m.Label, stroke: TOTAL_COLORS[i % TOTAL_COLORS.length], width: 1.75 }));
    data.banded.forEach(({ i }) => {
      const c = TOTAL_COLORS[i % TOTAL_COLORS.length];
      series.push({ label: "usual high", stroke: c + "55", width: 0.5 }, { label: "usual low", stroke: c + "55", width: 0.5 });
    });
    ms.filter((m) => m.Limit).forEach((m) => series.push({ label: m.LimitLabel ?? "limit", stroke: "#b4350f", dash: [6, 4], width: 1 }));
    const bandBase = 1 + ms.length;
    const bands: uPlot.Band[] = data.banded.map(({ i }, k) => ({ series: [bandBase + 2 * k, bandBase + 2 * k + 1], fill: TOTAL_COLORS[i % TOTAL_COLORS.length] + "1f" }));
    const lo = Math.min(0, ...ms.map((m) => m.NormalLo ?? 0));
    const hiData = Math.max(...ms.map((m) => Math.max(m.NormalHi ?? 0, m.Limit && m.Limit < 3 * (m.Peak ?? 0) ? m.Limit : 0, m.Peak ?? 0)));
    const u = new UPlot24({
      width: el.clientWidth || 400, height: 150, series, bands, legend: { show: false },
      axes: [xAxis24, { size: fitAxis(56), values: (_u, vs) => vs.map((v) => axisVal(v, unit)), ...countAxis(unit) }],
      cursor: { drag: { x: false, y: false } }, plugins: [markPlugin(marks)],
      hooks: { setCursor: [(uu) => setAt(uu.cursor.idx ?? null)] },
      scales: { ...(win ? { x: { time: true, range: (): uPlot.Range.MinMax => [win[0], win[1]] } } : {}), y: { range: (_u, _lo, hi) => [lo, Math.max(hi, hiData) > 0 ? Math.max(hi, hiData) * 1.08 : 1] } },
    }, [data.ts, ...data.cols, ...data.bands, ...data.lims] as uPlot.AlignedData, el);
    const ro = new ResizeObserver(() => u.setSize({ width: el.clientWidth, height: 150 }));
    ro.observe(el);
    return () => { ro.disconnect(); u.destroy(); };
  }, [data, ms, unit, markKey, win?.[0], win?.[1]]);
  if (data.ts.length < 2) return null;
  const when = at != null && data.ts[at] != null ? data.ts[at] : null;
  return (
    <div className="ob-chart ob-tchart">
      <h3>{title} <span className="muted ob-at">{when != null ? new Date(when * 1000).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", hour12: false }) : "now"}</span></h3>
      <ul className={`ob-tleg${when != null ? " hov" : ""}`}>
        {ms.map((m, i) => {
          const v = when != null ? data.cols[i][at!] : m.Now;
          return (
            <li key={m.Key} title={m.Note || undefined}>
              <i style={{ background: TOTAL_COLORS[i % TOTAL_COLORS.length] }} />
              <span>{m.Label}</span>
              <b className={m.Tone === "crit" || m.Tone === "warn" ? m.Tone : undefined}>{fmtObj(v, m.Unit)}</b>
              {m.NormalLo != null && m.NormalHi != null && <em>usual {fmtSpan(m.NormalLo, m.NormalHi, m.Unit)}</em>}
              {m.Limit != null && <em>{m.LimitLabel ?? "limit"} {fmtObj(m.Limit, m.Unit)}</em>}
            </li>
          );
        })}
      </ul>
      <div ref={ref} />
    </div>
  );
}

/** "175k–182k IOPS": a range with its unit once when both ends share it. */
export function fmtSpan(lo: number, hi: number, unit?: string): string {
  const a = fmtObj(lo, unit), b = fmtObj(hi, unit);
  const i = a.indexOf(" "), j = b.indexOf(" ");
  return i > 0 && j > 0 && a.slice(i) === b.slice(j) ? `${a.slice(0, i)}–${b}` : `${a}–${b}`;
}

/** A pool's space: used of size, free, growth a day, days to full; its daily used with the size dashed and the trend ahead. */
export function CapacityPanel({ c }: { c: ObjCapacity }) {
  const ref = useRef<HTMLDivElement>(null);
  const pts = c.Points ?? [];
  useEffect(() => {
    if (!ref.current || pts.length < 2) return;
    const el = ref.current;
    const ts = pts.map((p) => p[0]);
    const used: (number | null)[] = pts.map((p) => p[1]);
    const ahead: (number | null)[] = pts.map(() => null);
    // The trend ahead: from the last day, at its growth a day, for up to 90 days or until full.
    if (c.PerDay && c.PerDay > 0) {
      const last = pts[pts.length - 1];
      ahead[ahead.length - 1] = last[1];
      const days = Math.min(90, Math.ceil(c.DaysLeft ?? 90));
      for (let d = 7; d <= days; d += 7) { ts.push(last[0] + d * 86400); used.push(null); ahead.push(Math.min(c.Size, last[1] + c.PerDay * d)); }
    }
    const size = ts.map(() => c.Size);
    const u = new UPlot24({
      width: el.clientWidth || 400, height: 150, legend: { show: false },
      series: [{}, { label: "used", stroke: "#4b3a9c", width: 1.75, fill: "#4b3a9c18" }, { label: "trend", stroke: "#4b3a9c", dash: [4, 4], width: 1.25 }, { label: "size", stroke: "#b4350f", dash: [6, 4], width: 1 }],
      axes: [xAxis24, { size: fitAxis(56), values: (_u, vs) => vs.map((v) => fmtObj(v, "bytes")) }],
      cursor: { drag: { x: false, y: false } }, plugins: [hoverTip({ fmt: (v) => fmtObj(v, "bytes"), skip: () => false, time: (t) => new Date(t * 1000).toLocaleDateString("en-GB", { day: "numeric", month: "short" }) })],
      scales: { y: { range: (): uPlot.Range.MinMax => [0, c.Size * 1.05] } },
    }, [ts, used, ahead, size] as uPlot.AlignedData, el);
    const ro = new ResizeObserver(() => u.setSize({ width: el.clientWidth, height: 150 }));
    ro.observe(el);
    return () => { ro.disconnect(); u.destroy(); };
  }, [c, pts]);
  const tone = c.Tone === "crit" ? "crit" : c.Tone === "warn" ? "warn" : undefined;
  const grow = c.PerDay == null ? null : Math.abs(c.PerDay) < 2 ** 30 ? "flat" : `${c.PerDay > 0 ? "+" : "−"}${fmtObj(Math.abs(c.PerDay), "bytes")} a day`;
  return (
    <div className="ob-cap">
      <div className={`ob-captile ${tone ?? ""}`}>
        <small>Space</small>
        <b className={tone}>{Math.round(c.Pct)}% used</b>
        <span className="ob-capbar" role="img" aria-label={`${Math.round(c.Pct)}% of its size used`}><i className={tone} style={{ width: `${Math.min(100, c.Pct)}%` }} /></span>
        <span>{fmtObj(c.Used, "bytes")} of {fmtObj(c.Size, "bytes")} · <b>{fmtObj(c.Free, "bytes")} free</b></span>
        <span>{grow == null ? (c.New ? "No trend yet (under 7 days of history)" : "No trend") : <>Growth {grow} <span className="muted">({c.Window})</span></>}</span>
        <span>{c.DaysLeft != null ? <>Full in <b className={tone}>{num(Math.round(c.DaysLeft))} days</b></> : grow ? "Not filling" : null}</span>
        {(c.Subscribed ?? 0) > 0 && <span title="Thin devices' full size against the pool's size">Subscribed {fmtObj(c.Subscribed, "bytes")} ({Math.round(((c.Subscribed ?? 0) / c.Size) * 100)}%)</span>}
        {c.Note && <span className="warn">{c.Note}</span>}
        {c.Href && <Link to={c.Href}>Forecast and what fills it</Link>}
      </div>
      {pts.length >= 2 && (
        <div className="ob-chart ob-tchart">
          <h3>Used space, daily high <span className="muted">· {c.Window}{c.PerDay && c.PerDay > 0 ? ", trend ahead dashed" : ""}; size dashed red</span></h3>
          <div ref={ref} />
        </div>
      )}
    </div>
  );
}

/** The Totals row: the object's own charts by group (IOPS, MB/s, latency, then others), and its space for a pool. */
export function TotalsRow({ ms, cap, win, marks, title = "Totals", note, tools, pick = (m) => !!m.Total }: { ms: ObjMetric[]; cap?: ObjCapacity; win?: [number, number]; marks?: ChartMark[]; title?: string; note?: string; tools?: ReactNode; pick?: (m: ObjMetric) => boolean }) {
  const groups = new Map<string, ObjMetric[]>();
  for (const m of ms) {
    if (!pick(m) || !(m.Points?.length)) continue;
    const g = `${m.Group}|${m.Unit}`;
    groups.set(g, [...(groups.get(g) ?? []), m]);
  }
  const rank = (g: string) => { const i = TOTAL_ORDER.indexOf(g.split("|")[0]); return i < 0 ? 9 : i; };
  const list = [...groups.entries()].sort((a, b) => rank(a[0]) - rank(b[0]));
  if (!list.length && !cap) return null;
  return (
    <section className="pn ob-totals" aria-labelledby="ob-h-tot">
      <div className="ph">
        <h2 id="ob-h-tot">{title}</h2>
        <span className="note">{note ?? "The object itself: summed over its members, latency weighted by their I/O. Shaded: its usual range (10th to 90th percentile of the 7 days before)."}</span>
        {tools && <div className="tools">{tools}</div>}
      </div>
      {list.length > 0 && <div className="ob-charts ob-tcharts">{list.map(([g, l]) => <TotalChart key={g} ms={l} title={totalTitle[l[0].Group] ?? groupTitle[l[0].Group] ?? l[0].Group} win={win} marks={marks} />)}</div>}
      {cap && <CapacityPanel c={cap} />}
    </section>
  );
}

/** The Totals row of an object with a page of its own (array, ESXi host) or of an incident's main object:
 *  GET /api/obj/{kind}. With at (unix seconds) the range ends then, not now. */
export function ObjTotals({ kind, params, range, at, marks, title, note, tools, pick, noCapacity }: { kind: string; params: Record<string, string>; range: string; at?: number; marks?: ChartMark[]; title?: string; note?: string; tools?: ReactNode; pick?: (m: ObjMetric) => boolean; noCapacity?: boolean }) {
  const p = new URLSearchParams(params);
  p.set("range", range);
  if (at) p.set("at", String(at));
  const key = p.toString();
  const q = useQuery({
    queryKey: ["objtotals", kind, key],
    queryFn: ({ signal }) => api<ObjPageResp>(`/api/obj/${encodeURIComponent(kind)}?${key}`, signal),
    refetchInterval: at ? false : 120_000, retry: false, staleTime: 60_000,
  });
  if (q.isPending) return <section className="pn ob-totals"><div className="ph"><h2>{title ?? "Totals"}</h2><span className="note">Loading…</span>{tools && <div className="tools">{tools}</div>}</div></section>;
  if (q.isError) return null; // the page around it still answers; its own numbers are below
  const secs = rangeSecsOf(range);
  const end = at ?? Math.floor(Date.now() / 60000) * 60;
  return <TotalsRow ms={q.data.Metrics ?? []} cap={noCapacity ? undefined : q.data.Capacity} win={secs ? [end - secs, end] : undefined} marks={marks} title={title} note={note} tools={tools} pick={pick} />;
}

/** Seconds in a range the API reads: "6h", "7d" or Go's "5400s". */
function rangeSecsOf(r: string): number {
  const m = /^(\d+)([smhd])$/.exec(r);
  return m ? Number(m[1]) * ({ s: 1, m: 60, h: 3600, d: 86400 } as Record<string, number>)[m[2]] : 0;
}

function Cell({ c, unit }: { c: ObjCell; unit?: string }) {
  const body = c.Num != null ? fmtObj(c.Num, unit) : c.Text ?? "";
  const cls = c.Tone === "crit" ? "crit" : c.Tone === "warn" ? "warn" : c.Tone === "ok" ? "ok" : undefined;
  const inner = c.Href ? (c.Href.startsWith("/") ? <Link to={c.Href}>{body}</Link> : <a href={c.Href}>{body}</a>) : body;
  return <td className={unit ? "n" : undefined} title={c.Hint}><span className={cls}>{inner || <span className="muted">–</span>}</span></td>;
}

export function ObjTableView(props: { t: ObjTable; folded?: boolean }) { return <Table {...props} />; }

function Table({ t, folded }: { t: ObjTable; folded?: boolean }) {
  const [open, setOpen] = useState(folded ? t.Open : true);
  const [filter, setFilter] = useState("");
  const [more, setMore] = useState(10);
  const [sort, setSort] = useState<{ i: number; desc: boolean } | null>(null);
  const rows = useMemo(() => {
    let r = t.Rows ?? [];
    if (filter) {
      const f = filter.toLowerCase();
      r = r.filter((x) => [x, ...(x.Sub ?? [])].some((y) => y.Cells.some((c) => (c.Text ?? "").toLowerCase().includes(f))));
    }
    if (sort) {
      const { i, desc } = sort;
      r = [...r].sort((a, b) => {
        const x = a.Cells[i], y = b.Cells[i];
        const d = x?.Num != null || y?.Num != null ? (x?.Num ?? -Infinity) - (y?.Num ?? -Infinity) : (x?.Text ?? "").localeCompare(y?.Text ?? "");
        return desc ? -d : d;
      });
    }
    return r;
  }, [t.Rows, filter, sort]);
  const id = `ob-t-${t.Key}`;
  return (
    <section className="pn ob-tbl" aria-labelledby={id}>
      <div className="ph">
        <h2 id={id}>{folded ? <button type="button" className="linkish ob-fold" aria-expanded={open} onClick={() => setOpen(!open)}>{open ? "▾" : "▸"} {t.Title}</button> : t.Title}<span className="count">{num(t.Total)}</span>{t.Note && <span className="ob-i" title={t.Note} aria-label={t.Note}>i</span>}</h2>
        <div className="tools">
          {open && (t.Rows?.length ?? 0) > 10 && <input className="inp" placeholder="Filter" value={filter} onChange={(e) => setFilter(e.target.value)} aria-label={`Filter ${t.Title}`} />}
          {t.More && <Link className="btn xs" to={t.More}>Open the full list</Link>}
        </div>
      </div>
      {open && (
        <>
          <div className="scroll">
            <table>
              <thead><tr>{t.Cols.map((c, i) => (
                <th key={c.Key} className={c.Unit ? "n" : undefined} title={c.Title}>
                  <button type="button" className="linkish" onClick={() => setSort({ i, desc: sort?.i === i ? !sort.desc : !!c.Unit })}>{c.Label}{sort?.i === i ? (sort.desc ? " ▾" : " ▴") : ""}</button>
                </th>))}</tr></thead>
              <tbody>
                {rows.slice(0, more).map((r, j) => (
                  <Fragment key={j}>
                    <tr className={r.Tone === "crit" ? "hot" : undefined}>{r.Cells.map((c, i) => <Cell key={i} c={c} unit={t.Cols[i]?.Unit} />)}</tr>
                    {/* Nested rows (a port's LIFs): indented under their row, moved with it by sort and filter. */}
                    {(r.Sub ?? []).map((x, k) => <tr key={`${j}.${k}`} className="ob-sub-row">{x.Cells.map((c, i) => <Cell key={i} c={c} unit={t.Cols[i]?.Unit} />)}</tr>)}
                  </Fragment>
                ))}
                {!rows.length && <tr><td colSpan={t.Cols.length} className="muted">None.</td></tr>}
              </tbody>
              {t.Totals && rows.length > 0 && <TableTotalsRow t={t} />}
            </table>
          </div>
          <TableCount t={t} filtered={filter ? rows.length : null} shown={Math.min(more, rows.length)} onMore={rows.length > more ? (all) => setMore(all ? rows.length : more + 50) : undefined} />
        </>
      )}
    </section>
  );
}

/** The totals row: over ALL the table's rows (internal/api/obj_totals.go), not only the ones shown.
 *  A latency or percent column shows its highest row, marked "max". */
function TableTotalsRow({ t }: { t: ObjTable }) {
  return (
    <tfoot>
      <tr className="ob-total">{t.Cols.map((c, i) => {
        const x = t.Totals?.[i] ?? {};
        if (x.Num == null) return <td key={c.Key} className={c.Unit ? "n" : undefined} title={x.Hint}>{x.Text ? <b>{x.Text}</b> : null}</td>;
        return <td key={c.Key} className="n" title={x.Hint}>{c.Agg === "max" && <small className="muted">max </small>}<b>{fmtObj(x.Num, c.Unit)}</b></td>;
      })}</tr>
    </tfoot>
  );
}

/** One count line under a table: "1,891 rows; top 10 shown", with a way to see more. */
function TableCount({ t, filtered, shown, onMore }: { t: ObjTable; filtered: number | null; shown: number; onMore?: (all: boolean) => void }) {
  const sent = t.Rows?.length ?? 0;
  const total = Math.max(t.Total, sent);
  if (total <= shown && filtered == null) return null;
  const left = (filtered ?? sent) - shown;
  // A totals row that names another count ("Total, 456 ports" of 864 rows: the array-ports page adds ports, not directors) is not "all".
  const ownCount = (t.Totals ?? []).some((c) => { const m = /(\d[\d,]*)/.exec(c.Text ?? ""); return m != null && Number(m[1].replace(/,/g, "")) !== total; });
  return (
    <div className="st-foot ob-count">
      <span>
        {num(total)} rows{filtered != null ? `, ${num(filtered)} match the filter` : ""}; {shown < total ? `top ${num(shown)} shown` : "all shown"}
        {sent < total && <span className="muted"> (the busiest {num(sent)} are listed here{t.Totals ? (ownCount ? "; the totals row is over every row, not only these" : "; the totals row counts all " + num(total)) : ""})</span>}
      </span>
      {onMore && left > 0 && <button type="button" className="more" onClick={() => onMore(false)}>Show {num(Math.min(50, left))} more</button>}
      {onMore && left > 50 && <button type="button" className="more" onClick={() => onMore(true)}>Show all {num(filtered ?? sent)}</button>}
    </div>
  );
}

const groupTitle: Record<string, string> = { latency: "Latency", load: "Load", iops: "IOPS", mbps: "Throughput", busy: "How busy", space: "Space", errors: "Errors", qos: "QoS", cp: "Consistency points", cpu: "CPU" };
Object.assign(groupTitle, { domains: "CPU domains", fcp: "FC ports", b2b: "Back-to-back consistency points" }); // NetApp node and aggregate (obj_netapp.go)

/** A tiny history line for a first-look tile. */
export function Spark({ pts, tone, w = 120, h = 28 }: { pts?: [number, number][]; tone?: string; w?: number; h?: number }) {
  if (!pts || pts.length < 2) return null;
  const xs = pts.map((p) => p[0]), ys = pts.map((p) => p[1]);
  const x0 = xs[0], x1 = xs[xs.length - 1] || x0 + 1;
  let lo = Math.min(...ys), hi = Math.max(...ys);
  if (hi - lo < Math.abs(hi) * 0.05) { lo -= Math.abs(hi) * 0.05 || 1; hi += Math.abs(hi) * 0.05 || 1; }
  const d = pts.map(([x, y], i) => `${i ? "L" : "M"}${(((x - x0) / (x1 - x0 || 1)) * w).toFixed(1)},${(h - 2 - ((y - lo) / (hi - lo || 1)) * (h - 4)).toFixed(1)}`).join("");
  return <svg className={`ob-spark ${tone ?? ""}`} width="100%" height={h} viewBox={`0 0 ${w} ${h}`} preserveAspectRatio="none" aria-hidden="true"><path d={d} /></svg>;
}

/** A first-look number: now, a sparkline, and one short line (normal, or the limit). */
function FirstTile({ m, onOpen }: { m: ObjMetric; onOpen: () => void }) {
  const lim = m.Limit && m.Now != null ? m.Now / m.Limit : null;
  // A latency's ratio as the array page writes it (the normal floored at 0.5 ms, "×14" from 10): the same
  // group reads the same "× normal" on both pages (UX audit F90).
  const x = m.Normal && m.Now != null && m.Normal > 0 ? m.Now / (m.Unit === "ms" ? Math.max(m.Normal, 0.5) : m.Normal) : null;
  const tip = [m.Note, `average ${fmtObj(m.Avg, m.Unit)}, ${m.Lower ? "low" : "peak"} ${fmtObj(m.Peak, m.Unit)}${m.PeakAt ? ` at ${fmtDateTime(m.PeakAt * 1000)}` : ""}`].filter(Boolean).join(". ");
  return (
    <button type="button" className={`ob-first ${m.Tone ?? ""}`} title={tip} onClick={onOpen}>
      <small>{m.Label}{/headroom/i.test(m.Label) ? <span className="muted"> · {windowLabel("now")}</span> : null}</small>
      <b className={m.Tone === "crit" ? "crit" : m.Tone === "warn" ? "warn" : undefined}>{fmtObj(m.Now, m.Unit)}</b>
      <Spark pts={m.Points} tone={m.Tone} />
      <span className="ob-sub">
        {lim != null ? <span className={lim >= 0.95 ? "crit" : lim >= 0.8 ? "warn" : undefined}>{Math.round(lim * 100)}% of {m.LimitLabel ?? "limit"} {fmtObj(m.Limit, m.Unit)}</span>
          : m.Normal != null ? <>normal {fmtObj(m.Normal, m.Unit)}{x != null && x >= 1.5 && !m.Lower ? <b className="ob-x"> {ratio(x)}</b> : null}</>
          : <>peak {fmtObj(m.Peak, m.Unit)}</>}
      </span>
      {m.Note && m.Tone && m.Tone !== "ok" && !/normal/i.test(m.Note) && !(lim != null && /limit|max/i.test(m.Note)) && <span className="ob-note">{m.Note}</span>}
    </button>
  );
}

const LINE_COLORS = ["#cf3f1c", "#4b3a9c", "#e8902a", "#2f6b3a", "#1f6f99", "#a35a0c", "#7a5c99", "#b0306a"];

/** One member chart: a line per member (LUN, volume, device, port, VM), the busiest drawn strong,
 *  with a legend that names each one, its now and average, and opens its page. */
export function MemberChart({ set, win }: { set: ObjSeriesSet; win?: [number, number] }) {
  const ref = useRef<HTMLDivElement>(null);
  const plot = useRef<uPlot | null>(null);
  const [hi, setHi] = useState<number | null>(null);
  const [allLeg, setAllLeg] = useState(false);
  const lines = set.Lines ?? [];
  const data = useMemo(() => {
    const ts = [...new Set(lines.flatMap((l) => l.Points.map((p) => p[0])))].sort((a, b) => a - b);
    const idx = new Map(ts.map((t, i) => [t, i]));
    const cols = lines.map((l) => {
      const c: (number | null)[] = new Array(ts.length).fill(null);
      for (const [t, v] of l.Points) c[idx.get(t)!] = v;
      return c;
    });
    return { ts, cols };
  }, [lines]);
  const color = (i: number) => (i < LINE_COLORS.length ? LINE_COLORS[i] : "#a59fb0");
  useEffect(() => {
    if (!ref.current || data.ts.length < 2) return;
    const el = ref.current;
    const series: uPlot.Series[] = [{}];
    lines.forEach((l, i) => series.push({ label: l.Name, stroke: color(i), width: i < 5 ? 2 : 1, value: (_u, v) => fmtObj(v, set.Unit) }));
    const u = new UPlot24({
      width: el.clientWidth || 600, height: 160, series, legend: { show: false },
      axes: [xAxis24, { size: fitAxis(56), values: (_u, vs) => vs.map((v) => axisVal(v, set.Unit)) }],
      cursor: { drag: { x: false, y: false }, focus: { prox: 16 } }, focus: { alpha: 0.25 },
      plugins: [hoverTip({ fmt: (v) => fmtObj(v, set.Unit), skip: () => false })],
      scales: { ...(win ? { x: { time: true, range: (): uPlot.Range.MinMax => [win[0], win[1]] } } : {}), y: { range: (_u, lo, h) => [Math.min(0, lo), h > 0 ? h * 1.1 : 1] } },
      hooks: { setSeries: [(_u, i) => setHi(i == null ? null : i - 1)] },
    }, [data.ts, ...data.cols] as uPlot.AlignedData, el);
    plot.current = u;
    const ro = new ResizeObserver(() => u.setSize({ width: el.clientWidth, height: 160 }));
    ro.observe(el);
    return () => { ro.disconnect(); u.destroy(); plot.current = null; };
  }, [data, lines, set.Unit, win?.[0], win?.[1]]);
  if (data.ts.length < 2) return null;
  const focus = (i: number | null) => plot.current?.setSeries(i == null ? null : i + 1, { focus: true });
  return (
    <div className="ob-chart ob-mchart">
      <h3>{set.Title}{set.Note && <span className="ob-i" title={set.Note}>i</span>}</h3>
      <div ref={ref} />
      <ol className="ob-legend" onMouseLeave={() => focus(null)}>
        {lines.slice(0, allLeg ? undefined : 5).map((l, i) => (
          <li key={l.Name} className={hi === i ? "on" : undefined} onMouseEnter={() => focus(i)}>
            <i style={{ background: color(i) }} />
            {l.Href ? <Link to={l.Href}>{l.Name}</Link> : <span>{l.Name}</span>}
            <em title={`average ${fmtObj(l.Avg, set.Unit)}, peak ${fmtObj(l.Peak, set.Unit)}`}>{fmtObj(l.Now, set.Unit)}</em>
          </li>
        ))}
        {!allLeg && lines.length > 5 && <li><button type="button" className="linkish" onClick={() => setAllLeg(true)}>{num(lines.length - 5)} more</button></li>}
        {(set.Others ?? 0) > 0 && <li className="muted">and {num(set.Others!)} quieter not drawn</li>}
      </ol>
    </div>
  );
}

/** Member charts in a grid; a "heat" set is drawn as a heatmap (rows = members, columns = hours). */
export function MemberCharts({ sets, win }: { sets: ObjSeriesSet[]; win?: [number, number] }) {
  if (!sets.length) return null;
  const heat = sets.filter((x) => x.Key === "heat"), lines = sets.filter((x) => x.Key !== "heat");
  return (
    <>
      {heat.map((x) => <Heatmap key={x.Key} set={x} />)}
      {lines.length > 0 && <div className="ob-charts">{lines.map((x) => <MemberChart key={x.Key} set={x} win={win} />)}</div>}
    </>
  );
}

/** The step of a % busy cell (class ob-hs hN in objects.css, own dark steps): sand when quiet, amber as it fills, red past 90%. */
function heatStep(v: number | undefined): string {
  if (v == null) return "ob-hs nd";
  if (v >= 90) return "ob-hs h4";
  if (v >= 70) return "ob-hs h3";
  if (v >= 50) return "ob-hs h2";
  if (v >= 30) return "ob-hs h1";
  return "ob-hs h0";
}

/** Rows = ports, columns = hours, colour = % busy. A row with an hour at 70% or more is flagged. */
export function Heatmap({ set }: { set: ObjSeriesSet }) {
  const lines = set.Lines ?? [];
  const hours = [...new Set(lines.flatMap((l) => l.Points.map((p) => p[0])))].sort((a, b) => a - b).slice(-25);
  if (!lines.length || !hours.length) return null;
  const hh = (t: number) => `${String(new Date(t * 1000).getHours()).padStart(2, "0")}:00`; // 24 h ("21:00"), never "09 PM"
  return (
    <div className="ob-heat">
      <h3>{set.Title}{set.Note && <span className="ob-i" title={set.Note}>i</span>}</h3>
      <div className="ob-heat-grid" style={{ gridTemplateColumns: `minmax(150px, 230px) repeat(${hours.length}, minmax(14px, 1fr)) 64px` }} role="table" aria-label={set.Title}>
        <span className="ob-heat-h" role="columnheader">Port</span>
        {hours.map((t, i) => <span key={t} className="ob-heat-h c" role="columnheader">{i % 3 === 0 ? hh(t) : ""}</span>)}
        <span className="ob-heat-h c" role="columnheader">Peak</span>
        {lines.map((l) => {
          const by = new Map(l.Points.map((p) => [p[0], p[1]]));
          return [
            <span key={`${l.Name}-n`} className="ob-heat-n" role="rowheader">{l.Href ? <Link to={l.Href}>{l.Name}</Link> : l.Name}{l.Peak >= 70 && <span className={`ob-hot ${l.Peak >= 90 ? "b-crit" : "b-warn"}`}>hot</span>}</span>,
            ...hours.map((t) => { const v = by.get(t); return <span key={`${l.Name}-${t}`} className={`ob-heat-c ${heatStep(v)}`} title={`${l.Name} ${hh(t)}: ${v == null ? "no data" : `${Math.round(v)}% busy`}`} role="cell" />; }),
            <span key={`${l.Name}-p`} className={`ob-heat-p ${l.Peak >= 90 ? "crit" : l.Peak >= 70 ? "warn" : ""}`} role="cell">{Math.round(l.Peak)}%</span>,
          ];
        })}
      </div>
      <p className="ob-heat-key">
        {[["under 30%", 10], ["30-50%", 40], ["50-70%", 60], ["70-90%", 80], ["90% and over", 95]].map(([l, v]) => <span key={l as string}><i className={heatStep(v as number)} />{l}</span>)}
        {(set.Others ?? 0) > 0 && <span className="muted">{num(set.Others!)} quieter ports not drawn</span>}
      </p>
    </div>
  );
}

// Which tab a table goes on when the API does not say (by its Key).
const TAB_OF: Record<string, string> = {
  vms: "vms", slow: "vms", pods: "vms", claims: "vms",
  ports: "ports", fcp: "ports", lifs: "ports", siblings: "ports", hosts: "ports", igroups: "ports", masking: "ports", sdcs: "ports", zones: "ports", shared: "ports",
  luns: "members", volumes: "members", devices: "members", members: "members", aggrs: "members", pools: "members", nodes: "members",
  pds: "members", sds: "members", views: "members", datastores: "members", clusters: "members", arrays: "members",
  groups: "members", bysize: "members", topdevs: "members",
};
const MEMBER_WORD: Record<string, string> = {
  luns: "LUNs", volumes: "Volumes", devices: "Devices", members: "Members", aggrs: "Aggregates", pools: "Pools", nodes: "Nodes",
  pds: "Protection domains", sds: "Storage servers", views: "Views", datastores: "Datastores", clusters: "Clusters", arrays: "Arrays",
  groups: "Storage groups", bysize: "Storage groups",
};
const tabOf = (t: ObjTable) => t.Tab || TAB_OF[t.Key] || "about";

/**
 * A tab: its label, how many rows it holds (count; members, VMs and ports) and how many of them are off normal
 * (crit, warn). The count is the real number ("Volumes 36"); flagged rows are a dot with a tooltip
 * ("1 in trouble"), never a number next to the label, which a SAN admin reads as the count (review O6).
 */
type TabDef = { key: string; label: string; count?: number; crit: number; warn: number; what: string };

/** Rows flagged with tone: the most in one table (a tab's tables often list the same rows twice: busiest, biggest). */
const toneCount = (tables: ObjTable[], tone: string) => tables.reduce((n, t) => Math.max(n, (t.Rows ?? []).filter((r) => r.Tone === tone || r.Cells.some((c) => c.Tone === tone)).length), 0);
/** How many rows a table holds: the server's total (rows are capped), else the rows sent. */
const rowCount = (t?: ObjTable) => (t ? t.Total || (t.Rows?.length ?? 0) : undefined);

/** A tab's dot: red (in trouble) or amber (to watch), with the number in its tooltip. */
function TabDot({ crit, warn, what }: { crit: number; warn: number; what: string }) {
  if (crit <= 0 && warn <= 0) return null;
  const tone = crit > 0 ? "crit" : "warn";
  const n = (k: number) => `${k} ${what}${k === 1 ? "" : "s"}`;
  const text = crit > 0 ? `${n(crit)} in trouble${warn > 0 ? `, ${warn} to watch` : ""}` : `${n(warn)} to watch`;
  return <span className={`ob-dot b-${tone}`} title={text} aria-label={text} role="img" />;
}

/** Performance hub tab "Array ports" (/array-ports): the array-load page under the hub's tabs. */
export function ArrayPortsPage() {
  return <ObjectPage kindOf="array-load" />;
}

export function ObjectPage({ kindOf }: { kindOf?: string } = {}) {
  const { kind: kindParam = "" } = useParams();
  const kind = kindOf ?? kindParam;
  const loc = useLocation();
  const params = new URLSearchParams(loc.search);
  const [{ tab }, set] = useUrlState({ tab: "" });
  const [rng, setRng] = useChartRange();
  const win = chartWindow(rng);
  params.delete("range");
  params.delete("tab");
  const key = params.toString();
  const q = useQuery({
    queryKey: ["obj", kind, key, rng],
    queryFn: ({ signal }) => api<ObjPageResp>(`/api/obj/${encodeURIComponent(kind)}?${key}&range=${rng}`, signal),
    refetchInterval: 120_000, retry: false,
  });
  const defs = useDefMarks(defPlatform(kind), params.get("array") ?? params.get("cluster") ?? params.get("system") ?? undefined);
  if (q.isPending) return <Loading what={kind} />;
  if (q.isError) return <Failed error={q.error} onRetry={() => q.refetch()} />;
  const d = q.data;
  const ms = d.Metrics ?? [];
  const tables = d.Tables ?? [];
  const series = d.Series ?? [];
  // One chart per group and unit.
  const groups = new Map<string, ObjMetric[]>();
  for (const m of ms) {
    if (!(m.Points?.length) || m.Total) continue; // totals are drawn in the Totals row
    const g = `${m.Group}|${m.Unit}`;
    groups.set(g, [...(groups.get(g) ?? []), m]);
  }
  // First look: the numbers in trouble first, then the page's own order, at most 6.
  const rank = (m: ObjMetric) => (m.Tone === "crit" ? 0 : m.Tone === "warn" ? 1 : 2);
  const first = ms.map((m, i) => ({ m, i })).sort((a, b) => rank(a.m) - rank(b.m) || a.i - b.i).slice(0, 6).sort((a, b) => a.i - b.i).map((x) => x.m);

  const byTab = (k: string) => {
    const all = tables.filter((t) => tabOf(t) === k);
    const full = all.filter((t) => t.Total > 0 || (t.Rows?.length ?? 0) > 0);
    return full.length ? full : all.slice(0, 1);
  };
  const tabs: TabDef[] = [];
  const memberTables = byTab("members");
  const add = (k: string, label: string, ts: ObjTable[], extraCrit = 0, extraWarn = 0, count?: number, what = "row") =>
    tabs.push({ key: k, label, count, what, crit: toneCount(ts, "crit") + extraCrit, warn: toneCount(ts, "warn") + extraWarn });
  const seriesOn = (k: string) => series.filter((x) => (x.Tab || "graphs") === k);
  // The tab is named and counted by its first table that lists the members themselves ("Busiest devices behind it" is a top 15, not the count).
  const memberHead = memberTables.find((t) => MEMBER_WORD[t.Key]) ?? memberTables[0];
  if (memberHead) add("members", MEMBER_WORD[memberHead.Key] ?? memberHead.Title, memberTables, 0, 0, MEMBER_WORD[memberHead.Key] ? rowCount(memberHead) : undefined, "row");
  const vmTables = byTab("vms");
  if (vmTables.length || seriesOn("vms").length) add("vms", "VMs", vmTables, 0, 0, rowCount(vmTables.find((t) => t.Key === "vms")), "row");
  const portTables = byTab("ports");
  const onlyPorts = portTables.every((t) => ["ports", "fcp", "lifs", "siblings"].includes(t.Key));
  if (portTables.length || seriesOn("ports").length) add("ports", onlyPorts ? "Ports" : "Hosts and ports", portTables, 0, 0, onlyPorts ? rowCount(portTables[0]) : undefined, "row");
  if (groups.size || seriesOn("graphs").length) add("graphs", "Graphs", [], ms.filter((m) => m.Tone === "crit").length, ms.filter((m) => m.Tone === "warn").length, undefined, "number");
  const about = byTab("about");
  if ((d.Facts?.length ?? 0) || about.length || (d.Notes?.length ?? 0))
    add("about", "About", about, (d.Facts ?? []).filter((f) => f.Tone === "crit").length, (d.Facts ?? []).filter((f) => f.Tone === "warn").length, undefined, "fact");
  const keys = tabs.map((t) => t.key);
  // Series for a tab that is not shown go on Graphs.
  const seriesFor = (k: string) => series.filter((x) => { const t = keys.includes(x.Tab || "graphs") ? x.Tab || "graphs" : "graphs"; return t === k; });
  const cur = keys.includes(tab) ? tab : (keys[0] ?? "");
  const go = (k: string) => set({ tab: k });
  const v = d.Verdict;
  const said = [v.Title, ...(v.Lines ?? []).map((l) => l.Text)].join("\n").toLowerCase();
  const notSaid = (d.Problems ?? []).filter((p) => !said.includes(p.Text.toLowerCase()));
  const problems = notSaid.filter((p) => p.Tone === "crit" || p.Tone === "warn");
  const infos = notSaid.filter((p) => !(p.Tone === "crit" || p.Tone === "warn"));
  const inTitle = (l: { Text: string }) => v.Title.toLowerCase().includes(l.Text.toLowerCase());
  const vlines = [...(v.Lines ?? []).filter((l) => !inTitle(l)), ...infos];
  // The line the title says keeps its link (the slow volume or group it names), beside the title.
  const titleLink = (v.Lines ?? []).find((l) => l.Href && inTitle(l));
  const fixedRange = d.Range === "fixed";
  const rangeW = rangeWords(rng);

  return (
    <div className="ob">
      <nav className="ob-up" aria-label="Where it sits">
        {(d.Up ?? []).map((u, i) => (
          <span key={i}>{i ? <span className="ob-sep">›</span> : null}<small>{u.Kind}</small> {u.Href ? <Link to={u.Href}>{u.Name}</Link> : <b>{u.Name}</b>}</span>
        ))}
      </nav>
      <div className="pagehead">
        <div>
          <div className="ttl">{d.Concept && d.Concept !== d.KindLabel ? <span className="tag ob-concept" title={d.ConceptOf}>{d.Concept}</span> : null}{kindOf ? null : <span className="tag info" title={d.ConceptOf}>{d.KindLabel}</span>}<h1>{d.Name}</h1></div>
          {d.Sub && <p className="note" style={{ margin: 0 }}>{d.Sub}</p>}
        </div>
        <div className="ob-acts">
          {(d.Actions ?? []).map((a) => a.Href && <Link key={a.Href} className="btn xs" to={a.Href}>{a.Name}</Link>)}
        </div>
      </div>

      {/* Old numbers (its array's Unisphere or its PowerFlex gateway past the stale limit): the same line as the array page. */}
      {kind.startsWith("pmax-") && params.get("array") ? <StaleNote types={["unisphere"]} arrays={[params.get("array")!]} />
        : kind.startsWith("pflex-") && params.get("system") ? <StaleNote types={["powerflex"]} systems={[params.get("system")!]} /> : null}
      <section className={`pn ob-verdict ${v.Tone}`} aria-label="Is it normal">
        <div className="ob-vrow">
          <h2><Tone t={v.Tone} /> {v.Title}{titleLink && <> <Link className="ob-title-link" to={titleLink.Href!}>{titleLink.LinkText || "Open"}</Link></>}</h2>
          {fixedRange ? <span className="note" title="This page reads fixed windows whatever the range">Fixed windows: 15-min average, peak of 24 h</span> : <RangePicker value={rng} onChange={setRng} />}
        </div>
        {vlines.length > 0 && (
          <ul>
            {vlines.map((l, i) => (
              <li key={i}><Tone t={l.Tone} /> <span>{serialsShort(l.Text)}{l.Href && <> <Link to={l.Href}>{l.LinkText || "Open"}</Link></>}</span></li>
            ))}
          </ul>
        )}
        {first.length > 0 && (
          <div className="ob-firsts" aria-label="First look">
            {first.map((m) => <FirstTile key={m.Key} m={m} onOpen={() => go("graphs")} />)}
          </div>
        )}
      </section>

      {problems.length > 0 && (
        <section className="pn ob-probs" aria-labelledby="ob-h-prob">
          <div className="ph"><h2 id="ob-h-prob">{problems.length === (d.Problems?.length ?? 0) ? "Problems" : "Other problems"}</h2><span className="count">{problems.length}</span></div>
          <ul className="ob-lines">
            {problems.map((p, i) => <li key={i}><Tone t={p.Tone} /> <span>{serialsShort(p.Text)}{p.Href && <> <Link to={p.Href}>{p.LinkText || "Open"}</Link></>}</span></li>)}
          </ul>
        </section>
      )}

      <TotalsRow ms={ms} cap={d.Capacity} win={win} />

      {tabs.length > 0 && (
        <section className="pn ob-tabs">
          <div className="ph tabbed">
            <div className="tabs" role="tablist" aria-label={`About ${d.Name}`}>
              {tabs.map((t) => (
                <button key={t.key} id={`ob-tab-${t.key}`} role="tab" type="button" aria-selected={cur === t.key} aria-controls="ob-panel" tabIndex={cur === t.key ? 0 : -1} onClick={() => go(t.key)}>
                  {t.label}
                  {t.count != null && t.count > 0 ? <span className="ob-count">{num(t.count)}</span> : null}
                  <TabDot crit={t.crit} warn={t.warn} what={t.what} />
                </button>
              ))}
            </div>
          </div>
          <div id="ob-panel" role="tabpanel" aria-labelledby={`ob-tab-${cur}`} className="ob-panel fadein" key={cur}>
            {cur === "graphs" && (
              <>
                <MemberCharts sets={seriesFor("graphs")} win={win} />
                {groups.size > 0 && <div className="ob-charts">{[...groups.entries()].map(([g, list]) => <Chart key={g} ms={list} title={groupTitle[list[0].Group] ?? list[0].Group} defs={defs} win={win} />)}</div>}
                {ms.length > 0 && (
                  <details className="ob-all">
                    <summary>Every number in detail ({ms.length})</summary>
                    <div className="ob-tiles">{ms.map((m) => <Tile key={m.Key} m={m} />)}</div>
                    <p className="note ob-tnote">Now is the last sample; average and peak over the last {rangeW}; normal is the median of the 7 days before, except a storage group's or volume's write latency, whose normal is the one the array page and Health use (its usual for this hour of the week, else its 4-week median).</p>
                  </details>
                )}
              </>
            )}
            {(cur === "members" || cur === "vms" || cur === "ports") && (
              <>
                <MemberCharts sets={seriesFor(cur)} win={win} />
                {byTab(cur).map((t, i) => <Table key={t.Key + t.Title} t={i > 0 ? { ...t, Open: false } : t} folded={i > 0} />)}
              </>
            )}
            {cur === "about" && (
              <>
                {(d.Facts?.length ?? 0) > 0 && (
                  <dl className="ob-facts">
                    {d.Facts!.map((f, i) => (
                      <div key={i} title={f.Title}><dt>{f.Label}</dt><dd className={f.Tone === "crit" ? "crit" : f.Tone === "warn" ? "warn" : undefined}>{f.Href ? <Link to={f.Href}>{f.Value}</Link> : f.Value || <span className="muted">–</span>}</dd></div>
                    ))}
                  </dl>
                )}
                {d.ConceptOf && <p className="note ob-tnote"><b>{d.Concept}:</b> {d.ConceptOf}</p>}
                {about.map((t) => <Table key={t.Key + t.Title} t={t} folded />)}
                {(d.Notes?.length ?? 0) > 0 && (
                  <details className="ob-notes"><summary>What SANset cannot see here</summary><ul>{d.Notes!.map((n, i) => <li key={i}>{n}</li>)}</ul></details>
                )}
              </>
            )}
          </div>
        </section>
      )}
    </div>
  );
}
