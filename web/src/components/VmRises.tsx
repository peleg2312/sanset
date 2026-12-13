// VmRises: "What changed" on the VM page. When the VM's latency rose, and what
// rose with it: its own load, VMs on its host or datastore, ports on its path.
// Numbers only (GET /api/vms/{vc}/{vm}/rises); each with its normal before.
import "uplot/dist/uPlot.min.css";
import { useEffect, useRef } from "react";
import uPlot from "uplot";
import { UPlot24, gridStroke } from "../uplot24";
import { hoverTip } from "./hoverTip";
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { api, enc, num, qs } from "../api";
import { hhmm } from "./ChangeChart";
import { HOURS_WINDOWS, panelWindow, windowText } from "../panelwin";
import { fitAxis } from "../axis";

type Change = { What: string; Kind: string; VC?: string; VM?: string; Host?: string; Now: number; Normal: number; Since: number; Sample?: string; Usual?: number; IsUsual?: boolean; Object?: string; Before?: string; After?: string };
export type Band = { Lo: [number, number][]; Hi: [number, number][] };
type Resp = { VC: string; VM: string; Host: string; Began?: number; Changes: Change[]; Timeline?: { Start: number; End: number; Step: number; Latency: [number, number][]; Load?: [number, number][]; LoadName?: string; Since?: number; LatencyUsual?: Band; LoadUsual?: Band }; UsualLoadNewHurt?: boolean };

const f = (v: number) => (v >= 100 ? num(Math.round(v)) : v >= 10 ? v.toFixed(0) : v.toFixed(1));
const LAT = "#cf3f1c", LOAD = "#4b3a9c";
const cap = (t: string) => t.charAt(0).toUpperCase() + t.slice(1);

/** "mds-a-01 fc4/46 busy %" -> a link to the port, then "busy". */
function portLabel(what: string) {
  const [sw, port, ...rest] = what.split(" ");
  return <>Port <Link to={`/fabric/${enc(sw)}?port=${enc(port)}`}>{sw} {port}</Link> {rest.join(" ").replace(/ %$/, "")}</>;
}

function Line({ c, vc }: { c: Change; vc: string }) {
  const x = c.Normal > 0 ? c.Now / c.Normal : 0;
  const times = x >= 2 ? `, ${x >= 10 ? num(Math.round(x)) : x.toFixed(1)}×` : "";
  const unit = c.Kind === "latency" || c.What.endsWith(" ms") ? " ms" : c.What === "MB/s" ? " MB/s" : c.What === "IOPS" ? " IOPS" : c.What.endsWith("%") ? "%" : "";
  if (c.Kind === "config") return <li className="vr-cfg"><b>Setting changed at {hhmm(c.Since)}</b>: {c.What}{c.Object ? <> on <b>{c.Object}</b></> : null}{c.Before || c.After ? <>: {c.Before ? <><span className="muted">{c.Before}</span> → </> : null}<b className="crit">{c.After}</b></> : null}</li>;
  if (c.Kind === "log") return <li><b>ESXi log on <Link to={`/events?host=${enc(c.Host!)}`}>{c.Host}</Link></b>: {f(c.Now)} storage lines per 15 min since <b>{hhmm(c.Since)}</b>, normal {f(c.Normal)}{c.Sample ? <> · <span className="mono muted">{c.Sample}</span></> : null}</li>;
  const label = c.Kind === "latency" ? "Its latency" : c.Kind === "host" ? `In ESXi: ${c.What.replace(/ %$/, "")}` : c.Kind === "hba" ? `HBA ${c.What.replace(/ ms$/, "")} on ${c.Host}` : c.Kind === "array" ? `Array ${c.Host}: ${c.What.replace(/ ms$/, "")}` : c.Kind === "load" ? "Its own load" : c.Kind === "neighbour"
    ? (c.VM ? <>Neighbour <Link to={`/vms/${enc(vc)}/${enc(c.VM)}`}>{c.VM}</Link></> : cap(c.Object || "a neighbour VM")) : portLabel(c.What);
  if (c.IsUsual) return <li className="usual"><b>{label}</b>: {f(c.Now)}{unit} since {hhmm(c.Since)}: <b>usual at this hour</b> (earlier days up to {f(c.Usual ?? 0)}{unit})</li>;
  if (c.Now < c.Normal) return <li><b>{label}</b>: {f(c.Now)}{unit} since <b>{hhmm(c.Since)}</b>, normal {f(c.Normal)}{unit} <span className="crit">(fell −{f(c.Normal - c.Now)}{unit}{c.Now > 0 ? `, ${(c.Now / c.Normal).toFixed(2)}×` : ""})</span></li>;
  return <li><b>{label}</b>: {f(c.Now)}{unit} since <b>{hhmm(c.Since)}</b>, normal {f(c.Normal)}{unit} <span className="crit">(+{f(c.Now - c.Normal)}{unit}{times})</span>{c.Usual != null ? <span className="muted"> · not usual: earlier days at this hour up to {f(c.Usual)}{unit}</span> : null}</li>;
}

function Chart({ t, win }: { t: NonNullable<Resp["Timeline"]>; win: string }) {
  const el = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!el.current) return;
    const ts = new Set<number>();
    for (const l of [t.Latency, t.Load ?? []]) for (const [x] of l) ts.add(x);
    const lu = t.LatencyUsual, du = t.Load?.length ? t.LoadUsual : undefined;
    const x = [...ts].sort((a, b) => a - b);
    if (x.length < 2) return;
    const align = (pts: [number, number][]) => { const m = new Map(pts); return x.map((k) => m.get(k) ?? null); };
    const since = t.Since;
    const plot = new UPlot24({
      width: el.current.clientWidth, height: 130, legend: { show: false }, cursor: { points: { size: 5 } },
      plugins: [hoverTip({ fmt: (v, i) => (i === 1 ? `${v.toFixed(v < 10 ? 1 : 0)} ms` : v >= 1000 ? `${(v / 1000).toFixed(1)}k` : `${Math.round(v)}`), time: hhmm })],
      series: [{}, { label: "Latency", stroke: LAT, width: 2, points: { show: false } }, { label: t.LoadName || "Load", stroke: LOAD, width: 1.5, scale: "load", points: { show: false } },
        // the usual band: the same hours on earlier days, lowest to highest
        { label: "usual ms hi", stroke: "rgba(207,63,28,.35)", width: 0.5, dash: [2, 3], points: { show: false } },
        { label: "usual ms lo", stroke: "rgba(207,63,28,.35)", width: 0.5, dash: [2, 3], points: { show: false } },
        { label: "usual load hi", stroke: "rgba(75,58,156,.35)", width: 0.5, dash: [2, 3], scale: "load", points: { show: false } },
        { label: "usual load lo", stroke: "rgba(75,58,156,.35)", width: 0.5, dash: [2, 3], scale: "load", points: { show: false } }],
      bands: [{ series: [3, 4], fill: "rgba(207,63,28,.10)" }, { series: [5, 6], fill: "rgba(75,58,156,.12)" }],
      axes: [
        { stroke: "#6a6175", font: "11px Inter, sans-serif", grid: { stroke: gridStroke(), width: 1 }, ticks: { show: false }, size: 26, values: (_u: uPlot, s: number[]) => s.map(hhmm) },
        { stroke: "#6a6175", font: "11px Inter, sans-serif", grid: { stroke: gridStroke(), width: 1 }, ticks: { show: false }, size: fitAxis(46), values: (_u: uPlot, s: number[]) => s.map((v) => `${v} ms`) },
        ...(t.Load?.length ? [{ scale: "load", side: 1 as const, stroke: "#6a6175", font: "11px Inter, sans-serif", grid: { show: false }, ticks: { show: false }, size: fitAxis(52), values: (_u: uPlot, s: number[]) => s.map((v) => (v >= 1000 ? `${(v / 1000).toFixed(1)}k` : `${Math.round(v)}`)) }] : []),
      ],
      hooks: since ? { draw: [(u: uPlot) => {
        const cx = Math.round(u.valToPos(since, "x", true)), ctx = u.ctx, txt = `began ${hhmm(since)}`;
        ctx.save(); ctx.strokeStyle = LAT; ctx.setLineDash([3, 3]); ctx.lineWidth = 1.5;
        ctx.beginPath(); ctx.moveTo(cx, u.bbox.top); ctx.lineTo(cx, u.bbox.top + u.bbox.height); ctx.stroke();
        ctx.fillStyle = LAT; ctx.font = `600 ${Math.round(11 * (window.devicePixelRatio || 1))}px Inter, sans-serif`; ctx.fillText(txt, cx - ctx.measureText(txt).width - 6, u.bbox.top + u.bbox.height / 2);
        ctx.restore();
      }] } : {},
    }, [x, align(t.Latency), align(t.Load ?? []), align(lu?.Hi ?? []), align(lu?.Lo ?? []), align(du?.Hi ?? []), align(du?.Lo ?? [])] as uPlot.AlignedData, el.current);
    const ro = new ResizeObserver(() => el.current && plot.setSize({ width: el.current.clientWidth, height: 130 }));
    ro.observe(el.current);
    return () => { ro.disconnect(); plot.destroy(); };
  }, [t]);
  return (
    <div>
      <ul className="lat-legend" aria-label="Legend">
        <li><span className="lat-sw" style={{ borderTop: `2px solid ${LAT}` }} aria-hidden="true" />Its latency (ms)</li>
        {t.LoadName && <li><span className="lat-sw" style={{ borderTop: `2px solid ${LOAD}` }} aria-hidden="true" />{t.LoadName} (right axis)</li>}
        {(t.LatencyUsual || t.LoadUsual) && <li title="The same hours yesterday, 2 and 3 days ago and a week ago: lowest to highest"><span className="lat-sw vr-band" aria-hidden="true" />Shaded: usual at this hour</li>}
      </ul>
      <div ref={el} className="lat-plot" role="img" aria-label={`What changed around this VM, ${win}`} />
    </div>
  );
}

/** The VM's rises over window (1h to 12h; shared cache: the VM page's check list reads the setting changes
 * from the 6-hour answer, which is also the picker's default, so the page asks once by default). */
export function useVmRises(vc: string, name: string, window = "6h") {
  return useQuery({
    queryKey: ["vm-rises", vc, name, window],
    queryFn: ({ signal }) => api<Resp>(`/api/vms/${enc(vc)}/${enc(name)}/rises${window === "6h" ? "" : qs({ window })}`, signal),
    staleTime: 60_000,
  });
}

/** Settings someone changed on the VM's path (QoS policy, host I/O limit, queue depth, path policy), in the answer's window. */
export function settingChanges(d?: Resp): Change[] {
  return (d?.Changes ?? []).filter((c) => c.Kind === "config");
}

/** What changed around the VM, over the page's range (the chart's picker) up to 12 hours. */
export function VmRises({ vc, name, range = "6h" }: { vc: string; name: string; range?: string }) {
  const win = panelWindow(range, HOURS_WINDOWS).win;
  const q = useVmRises(vc, name, win);
  const d = q.data;
  if (!d || (!d.Changes.length && !d.Began)) return null;
  const wt = windowText(range, HOURS_WINDOWS);
  return (
    <section className="pn vmp vr" id="vm-rises" aria-labelledby="vr-h">
      <div className="ph"><h2 id="vr-h">What changed</h2><span className="note">{wt}{d.Began ? <> · its latency rose at {hhmm(d.Began)}</> : null}</span></div>
      <div className="pb">
        {d.UsualLoadNewHurt && <p className="vr-flag">The load is usual at this hour, but the latency is not: the same work hurts more than on other days. Look for what else changed (path, port, array).</p>}
        <ul className="vr-l">{d.Changes.map((c, i) => <Line key={i} c={c} vc={vc} />)}</ul>
        <p className="note" style={{ margin: "0 0 6px" }}>What rose at the same time as the latency is where to look first. Normal = the median before it rose; usual at this hour = the same hours yesterday, 2 and 3 days ago and a week ago.</p>
        {d.Timeline && <Chart t={d.Timeline} win={wt} />}
      </div>
    </section>
  );
}
