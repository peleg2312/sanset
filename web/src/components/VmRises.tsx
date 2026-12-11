// VmRises: "What changed" on the VM page. When the VM's latency rose, and what
// rose with it: its own load, VMs on its host or datastore, ports on its path.
// Numbers only (GET /api/vms/{vc}/{vm}/rises); each with its normal before.
import "uplot/dist/uPlot.min.css";
import { useEffect, useRef } from "react";
import uPlot from "uplot";
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { api, enc, num } from "../api";
import { hhmm } from "./ChangeChart";

type Change = { What: string; Kind: string; VC?: string; VM?: string; Host?: string; Now: number; Normal: number; Since: number; Sample?: string };
type Resp = { VC: string; VM: string; Host: string; Began?: number; Changes: Change[]; Timeline?: { Start: number; End: number; Step: number; Latency: [number, number][]; Load?: [number, number][]; LoadName?: string; Since?: number } };

const f = (v: number) => (v >= 100 ? num(Math.round(v)) : v >= 10 ? v.toFixed(0) : v.toFixed(1));
const LAT = "#cf3f1c", LOAD = "#4b3a9c";

/** "mds-a-01 fc4/46 busy %" -> a link to the port, then "busy". */
function portLabel(what: string) {
  const [sw, port, ...rest] = what.split(" ");
  return <>Port <Link to={`/fabric/${enc(sw)}?port=${enc(port)}`}>{sw} {port}</Link> {rest.join(" ").replace(/ %$/, "")}</>;
}

function Line({ c, vc }: { c: Change; vc: string }) {
  const x = c.Normal > 0 ? c.Now / c.Normal : 0;
  const times = x >= 2 ? `, ${x >= 10 ? num(Math.round(x)) : x.toFixed(1)}×` : "";
  const unit = c.Kind === "latency" || c.What.endsWith(" ms") ? " ms" : c.What === "MB/s" ? " MB/s" : c.What === "IOPS" ? " IOPS" : c.What.endsWith("%") ? "%" : "";
  if (c.Kind === "log") return <li><b>ESXi log on <Link to={`/events?host=${enc(c.Host!)}`}>{c.Host}</Link></b>: {f(c.Now)} storage lines per 15 min since <b>{hhmm(c.Since)}</b>, normal {f(c.Normal)}{c.Sample ? <> · <span className="mono muted">{c.Sample}</span></> : null}</li>;
  const label = c.Kind === "latency" ? "Its latency" : c.Kind === "host" ? `In ESXi: ${c.What.replace(/ %$/, "")}` : c.Kind === "hba" ? `HBA ${c.What.replace(/ ms$/, "")} on ${c.Host}` : c.Kind === "array" ? `Array ${c.Host}: ${c.What.replace(/ ms$/, "")}` : c.Kind === "load" ? "Its own load" : c.Kind === "neighbour"
    ? <>Neighbour <Link to={`/vms/${enc(vc)}/${enc(c.VM!)}`}>{c.VM}</Link></> : portLabel(c.What);
  return <li><b>{label}</b>: {f(c.Now)}{unit} since <b>{hhmm(c.Since)}</b>, normal {f(c.Normal)}{unit} <span className="crit">(+{f(c.Now - c.Normal)}{unit}{times})</span></li>;
}

function Chart({ t }: { t: NonNullable<Resp["Timeline"]> }) {
  const el = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!el.current) return;
    const ts = new Set<number>();
    for (const l of [t.Latency, t.Load ?? []]) for (const [x] of l) ts.add(x);
    const x = [...ts].sort((a, b) => a - b);
    if (x.length < 2) return;
    const align = (pts: [number, number][]) => { const m = new Map(pts); return x.map((k) => m.get(k) ?? null); };
    const since = t.Since;
    const plot = new uPlot({
      width: el.current.clientWidth, height: 130, legend: { show: false }, cursor: { points: { size: 5 } },
      series: [{}, { label: "ms", stroke: LAT, width: 2, points: { show: false } }, { label: "load", stroke: LOAD, width: 1.5, fill: "rgba(75,58,156,.07)", scale: "load", points: { show: false } }],
      axes: [
        { stroke: "#6a6175", font: "11px Inter, sans-serif", grid: { stroke: "#efe5d9", width: 1 }, ticks: { show: false }, size: 26, values: (_u: uPlot, s: number[]) => s.map(hhmm) },
        { stroke: "#6a6175", font: "11px Inter, sans-serif", grid: { stroke: "#efe5d9", width: 1 }, ticks: { show: false }, size: 46, values: (_u: uPlot, s: number[]) => s.map((v) => `${v} ms`) },
        ...(t.Load?.length ? [{ scale: "load", side: 1 as const, stroke: "#6a6175", font: "11px Inter, sans-serif", grid: { show: false }, ticks: { show: false }, size: 52, values: (_u: uPlot, s: number[]) => s.map((v) => (v >= 1000 ? `${(v / 1000).toFixed(1)}k` : `${Math.round(v)}`)) }] : []),
      ],
      hooks: since ? { draw: [(u: uPlot) => {
        const cx = Math.round(u.valToPos(since, "x", true)), ctx = u.ctx, txt = `began ${hhmm(since)}`;
        ctx.save(); ctx.strokeStyle = LAT; ctx.setLineDash([3, 3]); ctx.lineWidth = 1.5;
        ctx.beginPath(); ctx.moveTo(cx, u.bbox.top); ctx.lineTo(cx, u.bbox.top + u.bbox.height); ctx.stroke();
        ctx.fillStyle = LAT; ctx.font = `600 ${Math.round(11 * (window.devicePixelRatio || 1))}px Inter, sans-serif`; ctx.fillText(txt, cx - ctx.measureText(txt).width - 6, u.bbox.top + u.bbox.height / 2);
        ctx.restore();
      }] } : {},
    }, [x, align(t.Latency), align(t.Load ?? [])] as uPlot.AlignedData, el.current);
    const ro = new ResizeObserver(() => el.current && plot.setSize({ width: el.current.clientWidth, height: 130 }));
    ro.observe(el.current);
    return () => { ro.disconnect(); plot.destroy(); };
  }, [t]);
  return (
    <div>
      <ul className="lat-legend" aria-label="Legend">
        <li><span className="lat-sw" style={{ borderTop: `2px solid ${LAT}` }} aria-hidden="true" />Its latency (ms)</li>
        {t.LoadName && <li><span className="lat-sw" style={{ borderTop: `2px solid ${LOAD}` }} aria-hidden="true" />{t.LoadName} (right axis)</li>}
      </ul>
      <div ref={el} className="lat-plot" role="img" aria-label="What changed around this VM, last 6 hours" />
    </div>
  );
}

export function VmRises({ vc, name }: { vc: string; name: string }) {
  const q = useQuery({
    queryKey: ["vm-rises", vc, name],
    queryFn: ({ signal }) => api<Resp>(`/api/vms/${enc(vc)}/${enc(name)}/rises`, signal),
    staleTime: 60_000,
  });
  const d = q.data;
  if (!d || (!d.Changes.length && !d.Began)) return null;
  return (
    <section className="pn vmp vr" aria-labelledby="vr-h">
      <div className="ph"><h2 id="vr-h">What changed, last 6 hours</h2>{d.Began ? <span className="note">its latency rose at {hhmm(d.Began)}</span> : null}</div>
      <div className="pb">
        <ul className="vr-l">{d.Changes.map((c, i) => <Line key={i} c={c} vc={vc} />)}</ul>
        <p className="note" style={{ margin: "0 0 6px" }}>What rose at the same time as the latency is where to look first. Normal = the median before it rose.</p>
        {d.Timeline && <Chart t={d.Timeline} />}
      </div>
    </section>
  );
}
