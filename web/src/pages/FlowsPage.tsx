import { Fragment, memo, useEffect, useRef, useState, type CSSProperties } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { api, enc, num, qs } from "../api";
import { useDebounced } from "../components/SearchBox";
import { Spark } from "../components/Stats";
import { Failed, Loading } from "../components/Status";

type FlowEnd = { FCID: string; WWPN: string; Switch: string; Port: string; VC: string; Host: string; Cluster: string; VMs: number };
type FlowRow = {
  Switch: string; Fabric: string; Side: string; Port: string; VSAN: number; Initiator: FlowEnd; Target: FlowEnd;
  ECTMs: number | null; DALMs: number | null; ReadMs: number | null; WriteMs: number | null; NormalMs: number | null; IOPS: number;
  Verdict: string; Trend: [number, number][] | null;
};
type FlowSwitch = { Name: string; Fabric: string; Available: boolean; AnalyticsPorts: number; Note: string; Flows: number };
type FlowsResp = { Window: string; Switches: FlowSwitch[] | null; Rows: FlowRow[] | null; Total: number; Off: number; OffArray: number; Scatter: [number, number][] | null; Errors: string[] | null };
type ITLRow = { Target: string; LUN: string; ReadIOs: number; WriteIOs: number; ReadAvgMs: number; WriteAvgMs: number; DALMs: number; ReadMaxMs: number; WriteMaxMs: number; TargetEnd: FlowEnd };

const ms = (v: number | null | undefined) => (v == null ? "–" : `${v < 10 ? v.toFixed(1) : v.toFixed(0)} ms`);
const verdictText: Record<string, [string, string]> = {
  array: ["Array", "crit"],
  fabric: ["Fabric or host", "warn"],
  normal: ["Normal", "info"],
  idle: ["No I/O", "info"],
};

function End({ e, initiator }: { e: FlowEnd; initiator?: boolean }) {
  if (initiator && e.Host) {
    return (
      <>
        <Link to={`/hosts/${enc(e.VC)}/${enc(e.Host)}`}>{e.Host.split(".")[0]}</Link>
        <div className="note mono">{e.WWPN}</div>
      </>
    );
  }
  return (
    <>
      <span className="mono">{e.WWPN || e.FCID}</span>
      {e.Switch && <div className="note">{e.Switch} {e.Port}</div>}
    </>
  );
}

function LUNs({ f }: { f: FlowRow }) {
  const q = useQuery({
    queryKey: ["itl", f.Switch, f.Side, f.Port, f.VSAN, f.Initiator.FCID],
    queryFn: ({ signal }) => api<{ Rows: ITLRow[] | null; Note: string }>(`/api/flows/luns${qs({ switch: f.Switch, fabric: f.Fabric, side: f.Side, port: f.Port, vsan: f.VSAN, initiator: f.Initiator.FCID })}`, signal),
  });
  if (q.isPending) return <Loading what="LUNs from the switch" />;
  if (q.isError) return <Failed error={q.error} />;
  const rows = (q.data.Rows ?? []).filter((r) => r.Target === f.Target.FCID);
  return (
    <div style={{ padding: "8px 0 12px" }}>
      <p className="note" style={{ margin: "0 0 6px" }}>{q.data.Note}</p>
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
    draw();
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
  const show = sp.get("show") ?? "";
  const fabric = sp.get("fabric") ?? "";
  const sw = sp.get("switch") ?? "";
  const range = sp.get("range") ?? "6h";
  const [q, setQ] = useState(sp.get("q") ?? "");
  const dq = useDebounced(q, 250);
  const [open, setOpen] = useState<string | null>(null);
  const offset = Math.max(0, Number(sp.get("offset")) || 0);
  // Any filter change starts again at the first page.
  const set = (k: string, v: string) => {
    const n = new URLSearchParams(sp);
    if (v) n.set(k, v);
    else n.delete(k);
    n.delete("offset");
    setSp(n, { replace: true });
  };
  const setOffset = (o: number) => {
    const n = new URLSearchParams(sp);
    if (o > 0) n.set("offset", String(o));
    else n.delete("offset");
    setSp(n, { replace: true });
  };
  const limit = 50;
  const r = useQuery({
    queryKey: ["flows", show, fabric, sw, range, dq, offset],
    queryFn: ({ signal }) => api<FlowsResp>(`/api/flows${qs({ show, fabric, switch: sw, range, q: dq, offset, limit })}`, signal),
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
  let title = "SAN flows";
  if (r.data && !show) {
    title = r.data.Off === 0 ? "No flow is off its normal" : `${num(r.data.Off)} slow flows: ${num(r.data.OffArray)} lose their time in the array, ${num(r.data.Off - r.data.OffArray)} in the fabric or host`;
  }
  return (
    <>
      <nav className="crumbs" aria-label="Breadcrumb"><b>SAN flows</b></nav>
      <div className="pagehead"><h1>{title}</h1></div>

      <div className="callout">
        <div>
          <h2 style={{ fontSize: 16 }}>Needs MDS SAN Analytics</h2>
          <p>
            32G or 64G ports with analytics turned on. {switches.length > 0 && `${withA.length} of ${switches.length} switches have it; flows through the others are not shown. `}
            Without it, the per-port TxWait and CRC counters on <Link to="/fabric" style={{ color: "#fff" }}>Fabrics and zones</Link> still work.
          </p>
          {without.length > 0 && (
            <details style={{ marginTop: 8, fontSize: 13 }}>
              <summary style={{ cursor: "pointer" }}>Not available on {without.length} {without.length === 1 ? "switch" : "switches"}</summary>
              <ul style={{ margin: "6px 0 0", paddingLeft: 18 }}>
                {without.map((s) => <li key={s.Name}><b>{s.Name}</b> (fabric {s.Fabric}): {s.Note}</li>)}
              </ul>
            </details>
          )}
        </div>
      </div>

      <section className="pn filters" aria-label="Filters">
        <label className="fl">Show
          <select className="sel" value={show} onChange={(e) => set("show", e.target.value)}>
            <option value="">Off their normal{r.data ? ` (${num(r.data.Off)})` : ""}</option>
            <option value="all">All flows</option>
          </select>
        </label>
        <label className="fl">Fabric
          <select className="sel" value={fabric} onChange={(e) => set("fabric", e.target.value)}>
            <option value="">A and B</option><option value="A">A</option><option value="B">B</option>
          </select>
        </label>
        <label className="fl">Switch
          <select className="sel" value={sw} onChange={(e) => set("switch", e.target.value)}>
            <option value="">Any switch with analytics</option>
            {withA.map((s) => <option key={s.Name} value={s.Name}>{s.Name} ({num(s.Flows)} flows)</option>)}
          </select>
        </label>
        <label className="fl" style={{ flex: "1 1 240px" }}>Filter
          <input className="inp" type="search" value={q} placeholder="Host, cluster, WWPN or switch port" onChange={(e) => { setQ(e.target.value); set("q", e.target.value); }} />
        </label>
        <label className="fl">Time range
          <select className="sel" value={range} onChange={(e) => set("range", e.target.value)}>
            <option value="1h">Last 1 hour</option><option value="6h">Last 6 hours</option><option value="24h">Last 24 hours</option>
          </select>
        </label>
      </section>

      {r.isPending && <Loading what="flows" />}
      {r.isError && <Failed error={r.error} />}
      {r.data?.Errors?.length ? <p className="note">Some numbers are missing: {r.data.Errors.join("; ")}</p> : null}

      {r.data && (
        <section className="pn" aria-labelledby="fl-h">
          <div className="ph">
            <h2 id="fl-h">Initiator and target flows{show ? "" : " off their normal"}</h2>
            <span className="note">ECT: total time the switch sees. DAL: time spent in the array. Now = last {r.data.Window}; normal = last 7 days.</span>
          </div>
          <div className="scroll">
            <table style={{ minWidth: 1080 }}>
              <thead><tr><th>Initiator</th><th>Target port</th><th>Seen on</th><th>Last {range}</th><th className="n">ECT now</th><th className="n">Normal</th><th className="n">DAL now</th><th className="n">IOPS</th><th>Time lost in</th><th><span className="sr">LUNs</span></th></tr></thead>
              <tbody>
                {rows.map((f) => {
                  const key = `${f.Switch}|${f.Initiator.FCID}|${f.Target.FCID}`;
                  const [vt, tone] = verdictText[f.Verdict] ?? [f.Verdict, "info"];
                  return (
                    <Fragment key={key}>
                      <tr>
                        <td><End e={f.Initiator} initiator /></td>
                        <td><End e={f.Target} /></td>
                        <td style={{ whiteSpace: "nowrap" }}><Link to={`/fabric/${enc(f.Switch)}`}>{f.Switch}</Link> {f.Port}<div className="note">fabric {f.Fabric}, VSAN {f.VSAN}</div></td>
                        <td><Spark points={(f.Trend ?? []).map((p) => p[1])} state={tone} w={120} h={28} /></td>
                        <td className="n"><b>{ms(f.ECTMs)}</b><div className="note">R {ms(f.ReadMs)} / W {ms(f.WriteMs)}</div></td>
                        <td className="n">{ms(f.NormalMs)}</td>
                        <td className="n">{ms(f.DALMs)}</td>
                        <td className="n">{num(Math.round(f.IOPS))}</td>
                        <td><span className={`tag ${tone}`} title={f.Verdict === "array" ? "Most of the time is before the first data comes back from the array (DAL)" : f.Verdict === "fabric" ? "The array answers fast, the time is lost between switch and host" : undefined}>{vt}</span></td>
                        <td><button type="button" className="linkish" aria-expanded={open === key} onClick={() => setOpen(open === key ? null : key)}>{open === key ? "Hide LUNs" : "LUNs"}</button></td>
                      </tr>
                      {open === key && <tr><td colSpan={10}><LUNs f={f} /></td></tr>}
                    </Fragment>
                  );
                })}
                {rows.length === 0 && <tr><td colSpan={10} className="note">{withA.length === 0 ? "No switch has SAN Analytics, so there are no flows to show." : "No flow matches."}</td></tr>}
              </tbody>
            </table>
          </div>
          {r.data.Total > limit && (
            <div className="ph" style={{ borderTop: "1px solid #efe5d9", borderBottom: 0 }}>
              <span className="note">{num(offset + 1)} to {num(Math.min(offset + limit, r.data.Total))} of {num(r.data.Total)}</span>
              <span style={{ display: "flex", gap: 8 }}>
                <button type="button" className="btn" disabled={offset === 0} onClick={() => setOffset(Math.max(0, offset - limit))}>Previous</button>
                <button type="button" className="btn" disabled={offset + limit >= r.data.Total} onClick={() => setOffset(offset + limit)}>Next</button>
              </span>
            </div>
          )}
        </section>
      )}

      {r.data && (
        <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(min(100%, 460px), 1fr))", gap: 20 }}>
          <section className="pn" aria-labelledby="sc-h">
            <div className="ph"><h2 id="sc-h">ECT against DAL, every flow</h2><span className="note">Square-root scale, {num(scatter.length)} flows</span></div>
            <div style={{ padding: "10px 14px 14px" }}><Scatter pts={scatter} /></div>
          </section>
          <section className="pn" aria-labelledby="rd-h">
            <div className="ph"><h2 id="rd-h">ECT and DAL, explained</h2></div>
            <ul style={{ margin: 0, padding: "12px 18px 16px 34px", display: "flex", flexDirection: "column", gap: 10, fontSize: 14 }}>
              <li>When ECT and DAL rise together, the array is the bottleneck. Open the device from the LUN list or the VM page.</li>
              <li>When ECT rises and DAL stays low, the time is lost between host and array: a bad link, slow drain or congestion. Check the ports on the path in <Link to="/fabric">Fabrics and zones</Link>.</li>
              <li>A flow is off its normal at 5 ms or more and at least twice its own last 7 days, so a busy flow is not flagged just for being busy.</li>
              <li>LUN rows are read live from the switch when you open them; they are averages since the switch started counting that flow.</li>
            </ul>
          </section>
        </div>
      )}
    </>
  );
}
