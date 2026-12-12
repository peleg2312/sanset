import { Fragment, memo, useEffect, useRef, useState, type CSSProperties } from "react";
import { ErrText } from "../components/ErrText";
import { flowsIn } from "../coldstart";
import { Link, useSearchParams } from "react-router-dom";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { api, enc, num, qs, ratio } from "../api";
import { FilterInput } from "../components/FilterInput";
import { Select } from "../components/Select";
import { Chips } from "../components/Chips";
import { Spark } from "../components/Stats";
import { Failed, Loading } from "../components/Status";
import "./fabric.css";
import { Purpose } from "../components/Purpose";
import { setFilters } from "../components/urlState";
import { ArrayLink } from "../components/ArrayLink";

// Array and FEPort (as on the LUN page's Target) name an array front-end port when the API knows it.
type FlowEnd = { FCID: string; WWPN: string; Switch: string; Port: string; VC: string; Host: string; Cluster: string; VMs: number; Array?: string; FEPort?: string };
export type FlowRow = {
  Switch: string; Fabric: string; Side: string; Port: string; VSAN: number; Initiator: FlowEnd; Target: FlowEnd;
  ECTMs: number | null; DALMs: number | null; ReadMs: number | null; WriteMs: number | null; NormalMs: number | null; IOPS: number;
  Verdict: string; Trend: [number, number][] | null;
};
type FlowSwitch = { Name: string; Fabric: string; Available: boolean; AnalyticsPorts: number; Note: string; Flows: number };
export type FlowsResp = { Window: string; Switches: FlowSwitch[] | null; Rows: FlowRow[] | null; Total: number; Off: number; OffArray: number; OffUnsplit?: number; Scatter: [number, number][] | null; Errors: string[] | null };
export type ITLRow = { Target: string; LUN: string; ReadIOs: number; WriteIOs: number; ReadAvgMs: number | null; WriteAvgMs: number | null; DALMs: number | null; ReadMaxMs: number; WriteMaxMs: number; TargetEnd: FlowEnd };

export const ms = (v: number | null | undefined) => (v == null ? "–" : `${v < 9.95 ? v.toFixed(1) : v.toFixed(0)} ms`);
export const verdictText: Record<string, [string, string]> = {
  array: ["Array", "crit"],
  fabric: ["Fabric/host", "warn"],
  unsplit: ["Slow, no DAL", "warn"],
  normal: ["Normal", "info"],
  idle: ["No I/O", "info"],
};

// The initiator cell carries the switch port the flow is seen on (the host's edge port), so the table
// needs no separate "Seen on" column and fits a 1180 px laptop. The WWPN shows on hover.
export function Initiator({ f }: { f: FlowRow }) {
  const e = f.Initiator;
  return (
    <>
      {e.Host
        ? <Link to={`/hosts/${enc(e.VC)}/${enc(e.Host)}`} title={e.WWPN}>{e.Host.split(".")[0]}</Link>
        : <span className="mono" title="Not an ESXi HBA SANset knows">{e.WWPN || e.FCID}</span>}
      <div className="note" title={`Seen on ${f.Switch} ${f.Port}, fabric ${f.Fabric}, VSAN ${f.VSAN}`}>
        <Link className="fz-quiet" to={`/fabric/${enc(f.Switch)}?port=${enc(f.Port)}`}>{f.Switch} {f.Port}</Link> · VSAN {f.VSAN}
      </div>
    </>
  );
}

// The array and its port when known ("PowerMax 000120000412 FA-1D:4"); otherwise the maker from the WWPN's OUI and
// its last bytes ("PowerMax …02:04"). The full WWPN is on hover; the switch port is a quiet link below.
function vendorOf(w: string): string {
  const x = w.toLowerCase();
  return x.startsWith("50:00:09:7") ? "PowerMax" : x.includes(":00:a0:98:") ? "NetApp" : "";
}
export function Target({ e }: { e: FlowEnd }) {
  const v = vendorOf(e.WWPN ?? "");
  const main = v ? `${v} …${e.WWPN.split(":").slice(-2).join(":")}` : "";
  return (
    <>
      {e.Array ? <span title={e.WWPN}><ArrayLink name={e.Array} />{e.FEPort ? ` ${e.FEPort}` : ""}</span>
        : main ? <span title={e.WWPN}>{main}</span> : <span className="mono">{e.WWPN || e.FCID}</span>}
      {e.Switch && <div className="note"><Link className="fz-quiet" to={`/fabric/${enc(e.Switch)}?port=${enc(e.Port)}`}>{e.Switch} {e.Port}</Link></div>}
    </>
  );
}

const showTitle: Record<string, string> = { "": "All flows, slow first", slow: "Slow flows", array: "Slow in the array", fabric: "Slow in fabric or host", unsplit: "Slow, switch gives no DAL" };

function LUNs({ f }: { f: FlowRow }) {
  const q = useQuery({
    queryKey: ["itl", f.Switch, f.Side, f.Port, f.VSAN, f.Initiator.FCID],
    queryFn: ({ signal }) => api<{ Rows: ITLRow[] | null; Note: string }>(`/api/flows/luns${qs({ switch: f.Switch, fabric: f.Fabric, side: f.Side, port: f.Port, vsan: f.VSAN, initiator: f.Initiator.FCID })}`, signal),
  });
  if (q.isPending) return <Loading what="LUNs from the switch" />;
  if (q.isError) return <Failed error={q.error} onRetry={() => q.refetch()} />;
  const rows = (q.data.Rows ?? []).filter((r) => r.Target === f.Target.FCID);
  return (
    <div className="fz-luns">
      {q.data.Note && <p className="note" style={{ margin: "0 0 6px" }}>{q.data.Note}</p>}
      <table>
        <thead><tr><th>LUN</th><th className="n">Read ECT</th><th className="n">Write ECT</th><th className="n">DAL</th><th className="n">Worst read</th><th className="n">Worst write</th></tr></thead>
        <tbody>
          {rows.map((r) => (
            <tr key={r.LUN}><td className="mono">{r.LUN}</td><td className="n">{ms(r.ReadAvgMs)}</td><td className="n">{ms(r.WriteAvgMs)}</td><td className="n">{ms(r.DALMs)}</td><td className="n">{ms(r.ReadMaxMs)}</td><td className="n">{ms(r.WriteMaxMs)}</td></tr>
          ))}
          {rows.length === 0 && <tr><td colSpan={6} className="note">The switch reports no LUN rows for this flow.</td></tr>}
        </tbody>
      </table>
    </div>
  );
}

// Square-root scale, 0 to 20 ms; DAL across, ECT up. In the 560 x 330 viewBox units.
const sx = (v: number) => 50 + Math.sqrt(Math.min(v, 20) / 20) * 490;
const sy = (v: number) => 290 - Math.sqrt(Math.min(v, 20) / 20) * 270;
const overlay: CSSProperties = { position: "absolute", inset: 0, width: "100%", height: "100%", pointerEvents: "none" };

// Up to 5,000 dots: drawn on a canvas (one element) between the axes and the labels, not as SVG circles.
const Scatter = memo(function Scatter({ pts }: { pts: [number, number][] }) {
  const cv = useRef<HTMLCanvasElement>(null);
  useEffect(() => {
    const c = cv.current;
    if (!c) return;
    const draw = () => {
      const w = c.clientWidth, h = c.clientHeight;
      if (!w || !h) return;
      const dpr = window.devicePixelRatio || 1;
      c.width = Math.round(w * dpr);
      c.height = Math.round(h * dpr);
      const g = c.getContext("2d");
      if (!g) return;
      g.setTransform((w * dpr) / 560, 0, 0, (h * dpr) / 330, 0, 0);
      g.clearRect(0, 0, 560, 330);
      // Normal flows first, faint; slow ones on top.
      const dot = (d: number, e: number, r: number) => { g.beginPath(); g.arc(sx(d), sy(e), r, 0, 2 * Math.PI); g.fill(); };
      g.fillStyle = "#1e1b2e";
      g.globalAlpha = 0.25;
      for (const [d, e] of pts) if (e < 5) dot(d, e, 3);
      g.globalAlpha = 0.9;
      for (const [d, e] of pts) {
        if (e < 5) continue;
        g.fillStyle = d < 0.6 * e ? "#8a5a00" : "#cf3f1c";
        dot(d, e, 5);
      }
    };
    // Drawn from the observer only: its first call comes after layout, so clientWidth forces none.
    const ro = new ResizeObserver(draw);
    ro.observe(c);
    return () => ro.disconnect();
  }, [pts]);
  const ticks = [0, 1, 5, 10, 20];
  return (
    <div style={{ position: "relative" }} role="img"
      aria-label={`Exchange completion time against data access latency for ${num(pts.length)} flows. Dots on the diagonal spend their time in the array; dots above it lose time in the fabric or host.`}>
      <svg viewBox="0 0 560 330" style={{ width: "100%", height: "auto", display: "block" }} aria-hidden="true">
        <line x1="50" y1="290" x2="540" y2="290" stroke="#1e1b2e" strokeWidth="1.5" />
        <line x1="50" y1="290" x2="50" y2="20" stroke="#1e1b2e" strokeWidth="1.5" />
        <line x1="50" y1="290" x2="540" y2="20" stroke="#c9bcae" strokeWidth="1.5" strokeDasharray="6 5" />
        {ticks.map((v) => (
          <Fragment key={v}>
            <text x={sx(v)} y="310" fontSize="12" fill="#6a6175" textAnchor="middle">{v}</text>
            <text x="40" y={sy(v) + 4} fontSize="12" fill="#6a6175" textAnchor="end">{v}</text>
          </Fragment>
        ))}
        <text x="295" y="328" fontSize="12" fill="#463c55" textAnchor="middle">DAL, time in the array (ms)</text>
        <text x="14" y="160" fontSize="12" fill="#463c55" textAnchor="middle" transform="rotate(-90 14 160)">ECT, total (ms)</text>
      </svg>
      <canvas ref={cv} style={overlay} aria-hidden="true" />
      <svg viewBox="0 0 560 330" style={overlay} aria-hidden="true">
        <text x="300" y="230" fontSize="12" fill="#6a6175">On the line: time is spent in the array</text>
        <text x="70" y="40" fontSize="12" fill="#6a6175">Above the line: time lost in fabric or host</text>
      </svg>
    </div>
  );
});

export function FlowsPage() {
  const [sp, setSp] = useSearchParams();
  // Every flow by default (slow ones first), as the switch's own SAN flows tab: an empty
  // "slow only" list read as "no flows". The API's default is the slow ones; "all" lists every one.
  const show = sp.get("show") === "all" ? "" : sp.get("show") ?? "";
  const apiShow = show === "" ? "all" : show === "slow" ? "" : show;
  const fabric = sp.get("fabric") ?? "";
  const sw = sp.get("switch") ?? "";
  const range = sp.get("range") ?? "6h";
  const dq = sp.get("q") ?? "";
  const [open, setOpen] = useState<string | null>(null);
  const offset = Math.max(0, Number(sp.get("offset")) || 0);
  // Any filter change starts again at the first page.
  const set = (k: string, v: string) => {
    const n = new URLSearchParams(sp);
    if (v) n.set(k, v);
    else n.delete(k);
    n.delete("offset");
    setFilters(setSp, sp, n);
  };
  const setOffset = (o: number) => {
    const n = new URLSearchParams(sp);
    if (o > 0) n.set("offset", String(o));
    else n.delete("offset");
    setFilters(setSp, sp, n);
  };
  const limit = 25;
  const r = useQuery({
    queryKey: ["flows", show, fabric, sw, range, dq, offset],
    queryFn: ({ signal }) => api<FlowsResp>(`/api/flows${qs({ show: apiShow, fabric, switch: sw, range, q: dq, offset, limit })}`, signal),
    refetchInterval: 60_000,
    placeholderData: keepPreviousData,
  });
  // The scatter covers every flow of the fabric, switch and filter, not the page: hold it while
  // paging so Next and Previous do not redraw it. A refetch of the same page (every minute) updates it.
  const held = useRef<{ key: string; offset: number; seen: number; pts: [number, number][] }>(null);
  const scatterKey = [fabric, sw, dq].join("|");
  if (r.data && !r.isPlaceholderData && held.current?.seen !== r.dataUpdatedAt) {
    const h = held.current;
    const paged = h && h.key === scatterKey && h.offset !== offset;
    held.current = { key: scatterKey, offset, seen: r.dataUpdatedAt, pts: paged ? h.pts : r.data.Scatter ?? [] };
  }
  const scatter = held.current?.pts ?? r.data?.Scatter ?? [];
  const switches = r.data?.Switches ?? [];
  const withA = switches.filter((s) => s.Available);
  const without = switches.filter((s) => !s.Available);
  const rows = r.data?.Rows ?? [];
  const off = r.data?.Off ?? 0;
  const offArr = r.data?.OffArray ?? 0;
  const offUns = r.data?.OffUnsplit ?? 0;
  const fin = flowsIn(switches);
  return (
    <div className="fz">
      <div className="fz-head">
        <div><h1>SAN flows{r.data && <small>{fin.none ? "no flows collected" : off === 0 ? "none slow" : `${num(off)} slow`}</small>}</h1><Purpose /></div>
        {off - offArr > 0 && <div className="fz-acts"><Link className="btn sm" to="/congestion" title="Slow drain and busy links, port by port">See congestion</Link></div>}
      </div>
      <p className="note fz-lead">Each row is one host HBA talking to one array port, as the switch measures it (SAN Analytics). <b>Time per I/O</b> is how long each read or write took; <b>array part</b> is how much of that the array took. Open <b>LUNs</b> to see which disks the row carries.</p>
      <details className="fz-how">
        <summary>How to read it</summary>
        <ul className="fz-expl">
          <li><b>Total (ECT)</b> is the time the switch sees; <b>Array (DAL)</b> is the part spent in the array.</li>
          <li>Both high: the array is slow. ECT high, DAL low: time lost between host and array (link, slow drain), see <Link to="/fabric">Fabrics</Link>.</li>
          <li>Slow = 5 ms or more and ×2 its 7-day normal. LUN rows are read live from the switch.</li>
        </ul>
      </details>
      {r.data && (
        <div className="st-kpis">
          <button type="button" className={`kpi${off ? " crit" : ""}`} aria-pressed={show === "slow"} onClick={() => set("show", show === "slow" ? "" : "slow")}><b>{num(off)}</b><div><span title="Over the slow limit and off their 7-day normal; a flow with no normal yet (new estate, new flow) counts on the limit alone">slow now</span></div></button>
          <button type="button" className={`kpi${offArr ? " crit" : ""}`} aria-pressed={show === "array"} disabled={!offArr && show !== "array"} onClick={() => set("show", show === "array" ? "slow" : "array")}><b>{num(offArr)}</b><div><span>time lost in the array</span></div></button>
          <button type="button" className={`kpi${off - offArr - offUns ? " warn" : ""}`} aria-pressed={show === "fabric"} disabled={off - offArr - offUns <= 0 && show !== "fabric"} onClick={() => set("show", show === "fabric" ? "slow" : "fabric")}><b>{num(Math.max(0, off - offArr - offUns))}</b><div><span>in the fabric or host</span></div></button>
          <div className={`kpi${without.length || fin.none ? " warn" : ""}`} title={[...without.map((x) => `${x.Name}: ${x.Note}`), ...(fin.none ? ["SAN Analytics is on, but no flow numbers are stored yet"] : [])].join("\n") || "Every switch has SAN Analytics"}>
            <b>{fin.reporting} / {switches.length}</b><div><span>switches report flows</span></div>
          </div>
        </div>
      )}

      {r.data && scatter.length > 0 && (
        <details className="fz-fold fz-scfold">
          <summary><span className="fz-chev" />Where the time goes<span className="note">total (ECT) against array (DAL), {num(scatter.length)} flows</span></summary>
          <div className="fz-scatter"><Scatter pts={scatter} /></div>
        </details>
      )}

      <section className="pn fz-bar" aria-label="Filters">
        <Select size="sm" label="Show" prefix="Show" value={show} onChange={(v) => set("show", v)}
          options={[{ value: "", label: "All flows" }, { value: "slow", label: "Slow" }, { value: "array", label: "Slow: array" }, { value: "fabric", label: "Slow: fabric/host" }, { value: "unsplit", label: "Slow: no DAL" }]} />
        <Chips label="Fabric" value={fabric} onChange={(v) => set("fabric", v)} options={[{ value: "A", label: "Fabric A" }, { value: "B", label: "Fabric B" }]} />
        <Select size="sm" label="Switch" prefix="Switch" value={sw} onChange={(v) => set("switch", v)}
          options={[{ value: "", label: "Any" }, ...withA.map((x) => ({ value: x.Name, label: x.Name, count: x.Flows })), ...(sw && !withA.some((x) => x.Name === sw) ? [{ value: sw, label: sw }] : [])]} />
        <Select size="sm" label="Range" prefix="Range" value={range} onChange={(v) => set("range", v)}
          options={[{ value: "1h", label: "1 hour" }, { value: "6h", label: "6 hours" }, { value: "24h", label: "24 hours" }]} />
        <label className="fz-f grow"><span className="sr-only">Filter</span>
          <FilterInput className="inp search" value={dq} aria-label="Filter" placeholder="Host, cluster or WWPN" onCommit={(v) => set("q", v)} />
        </label>
      </section>

      {r.isPending && <Loading what="flows" />}
      {r.isError && <Failed error={r.error} />}
      {r.data?.Errors?.length ? <p className="note">Some numbers are missing: <ErrText list={r.data.Errors} /></p> : null}
      {fin.none && <p className="note warn">Not collected: {fin.analytics} switch{fin.analytics === 1 ? " has" : "es have"} SAN Analytics, but no flow numbers are stored for this window: the first flow pull lands within minutes of a start; later, the MDS sources fail or VictoriaMetrics is empty (<Link to="/sources?open=mds">Sources</Link>). &quot;No flow&quot; below does not mean none is slow.</p>}

      {r.data && (
        <section className="pn" aria-labelledby="fl-h">
          <div className="ph">
            <h2 id="fl-h">{showTitle[show] ?? "Slow flows"}</h2>
            <span className="note">Now = last {r.data.Window}, normal = last 7 days</span>
          </div>
          <div className="scroll">
            <table className="fz-flows">
              <thead><tr><th title="Host, and the switch port the flow is seen on">Host (HBA)</th><th title="Array port the flow goes to, and the switch port it logs in on">To array port</th><th>Time per I/O, last {range}</th><th className="n" title="Exchange completion time (ECT): total time per I/O the switch sees, now, against its last 7 days">Time per I/O</th><th className="n" title="Data access latency (DAL): the part of it spent in the array, now; and I/O per second">Array part, IOPS</th><th>Time lost in</th><th><span className="sr-only">LUNs</span></th></tr></thead>
              <tbody>
                {rows.map((f) => {
                  const key = `${f.Switch}|${f.Initiator.FCID}|${f.Target.FCID}`;
                  const [vt, tone] = verdictText[f.Verdict] ?? [f.Verdict, "info"];
                  return (
                    <Fragment key={key}>
                      <tr>
                        <td><Initiator f={f} /></td>
                        <td><Target e={f.Target} /></td>
                        <td><Spark points={(f.Trend ?? []).map((p) => p[1])} state={tone} w={80} h={26} /></td>
                        <td className="n" title={`Read ${ms(f.ReadMs)}, write ${ms(f.WriteMs)}, normal ${ms(f.NormalMs)}`}><b>{ms(f.ECTMs)}</b><div className="note">{f.ECTMs != null && f.NormalMs ? `${ratio(f.ECTMs / f.NormalMs)} normal` : `normal ${ms(f.NormalMs)}`}</div></td>
                        <td className="n">{ms(f.DALMs)}<div className="note">{num(Math.round(f.IOPS))} IOPS</div></td>
                        <td><span className={`tag ${tone}`} title={f.Verdict === "array" ? "Most of the time is before the first data comes back from the array (DAL)" : f.Verdict === "fabric" ? "The array answers fast, the time is lost between switch and host" : f.Verdict === "unsplit" ? "Slow, but this switch exports no DAL (needs a recent NX-OS), so the time cannot be split between array and fabric" : undefined}>{vt}</span></td>
                        <td><button type="button" className="more" aria-expanded={open === key} onClick={() => setOpen(open === key ? null : key)}>LUNs<span className="fz-chev" /></button></td>
                      </tr>
                      {open === key && <tr><td colSpan={7}><LUNs f={f} /></td></tr>}
                    </Fragment>
                  );
                })}
                {rows.length === 0 && <tr><td colSpan={7} className="note">{withA.length === 0 ? "No switch has SAN Analytics, so there are no flows to show." : show ? "No flow is slow now." : "No flow matches."}</td></tr>}
              </tbody>
            </table>
          </div>
          {r.data.Total > limit && (
            <div className="fz-pager">
              <span>{num(offset + 1)} to {num(Math.min(offset + limit, r.data.Total))} of {num(r.data.Total)}</span>
              <span>
                <button type="button" className="btn xs" disabled={offset === 0} onClick={() => setOffset(Math.max(0, offset - limit))}>Previous</button>
                <button type="button" className="btn xs" disabled={offset + limit >= r.data.Total} onClick={() => setOffset(offset + limit)}>Next</button>
              </span>
            </div>
          )}
        </section>
      )}
      {without.length > 0 && (
        <div className="fz-info fl-without">
          <span>No flows from {without.map((x, i) => <Fragment key={x.Name}>{i ? ", " : ""}<Link to={`/fabric/${enc(x.Name)}`} title={x.Note}>{x.Name}</Link></Fragment>)} (no SAN Analytics); their port errors are on <Link to="/fabric">Fabrics</Link>.</span>
        </div>
      )}
    </div>
  );
}
