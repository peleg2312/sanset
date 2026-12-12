// NetApp headroom and consistency points (docs/netapp-pressure.md): how far each node's CPU and each
// aggregate is along its own latency curve (100% = ONTAP's optimal point, past which latency climbs
// fast), and each node's consistency points. Self-contained: give it a cluster (every node and
// aggregate of it), optionally one node or one aggregate; without a cluster it lists the estate's
// problems only. GET /api/netapp/pressure[?cluster=].
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, enc } from "../api";
import { Failed, LoadingRows } from "./Status";
import { objectHref } from "../links";
import { windowLabel } from "../format";

type State = "ok" | "warn" | "bad" | "nodata";
type Head = { Used: number | null; Daily: number | null; LatMs: number | null; OptLatMs: number | null; LatPct: number | null; Conf: number | null; State: State; Note: string };
type CP = {
  PerMin: number; B2B: number; Deferred: number; NVLog: number; Timer: number;
  B2BPct: number; DeferredPct: number; NVLogPct: number; NVLogNormal: number | null;
  TimePct: number | null; TimeNormal: number | null; State: State; Problems: string[] | null;
};
type NodeRow = { Cluster: string; Node: string; Head: Head; CP?: CP; VMs: number; State: State; Problems: string[] | null };
type AggrRow = { Cluster: string; Aggr: string; Node: string; Head: Head; VMs: number; State: State; Problems: string[] | null };
export type NAPressureResp = {
  Nodes: NodeRow[] | null; Aggrs: AggrRow[] | null; NodesRead: number; AggrsRead: number;
  NodesBad: number; AggrsBad: number; NodesWarn: number; AggrsWarn: number; VMsBehind: number;
  NotRead: string[] | null; Errors: string[] | null;
};

const pct = (v: number | null | undefined) => (v == null ? "–" : `${v < 10 ? v.toFixed(1) : Math.round(v)}%`);
const msT = (v: number | null | undefined) => (v == null ? "–" : v < 1 ? `${v.toFixed(2)} ms` : `${v.toFixed(1)} ms`);
const tone = (s: State) => (s === "bad" ? "crit" : s === "warn" ? "warn" : "");
const stateWord: Record<State, string> = { bad: "past it", warn: "near it", ok: "fine", nodata: "not read" };

/** Used against the optimal point: a bar to 150%, with a mark at 100%. */
function HeadBar({ h }: { h: Head }) {
  if (h.Used == null) return <span className="muted">not read</span>;
  const w = Math.min(100, (h.Used / 150) * 100);
  const color = h.State === "bad" ? "var(--critical)" : h.State === "warn" ? "var(--warning)" : "var(--ink)";
  return (
    <span title={h.Note} style={{ display: "inline-flex", alignItems: "center", gap: 6 }}>
      <span aria-hidden style={{ position: "relative", display: "inline-block", width: 60, flex: "none", height: 8, borderRadius: 4, background: "var(--line-2)" }}>
        <span style={{ position: "absolute", left: 0, top: 0, bottom: 0, width: `${w}%`, borderRadius: 4, background: color, opacity: h.State === "ok" ? 0.35 : 1 }} />
        <span style={{ position: "absolute", left: `${(100 / 150) * 100}%`, top: -2, bottom: -2, width: 1, background: "var(--ink)" }} />
      </span>
      <span className={tone(h.State)} style={{ display: "inline-flex", flexDirection: "column", lineHeight: 1.15, whiteSpace: "nowrap" }}>{pct(h.Used)}<small className="muted" title={windowLabel("15m")}>{windowLabel("15m", true)}</small></span>
    </span>
  );
}

function Lat({ h }: { h: Head }) {
  if (h.LatMs == null) return <span className="muted">–</span>;
  return <span title="Latency now, and ONTAP's latency at the optimal point">{msT(h.LatMs)} <span className="muted">/ {msT(h.OptLatMs)}</span></span>;
}

function Trend({ h }: { h: Head }) {
  if (h.Daily == null) return <span className="muted">–</span>;
  const trend = h.Daily >= 100, spike = (h.Used ?? 0) >= 85 && h.Daily < 85;
  return <span title="ONTAP's daily moving average of the same ratio">{pct(h.Daily)} <small className="muted">{windowLabel("daily", true)}</small> {trend ? <span className="crit">all day</span> : spike ? <span className="muted">spike</span> : null}</span>;
}

function CPCell({ cp }: { cp?: CP }) {
  if (!cp) return <span className="muted">not read</span>;
  const parts: [string, string, State][] = [];
  if (cp.B2BPct > 0) parts.push([`back-to-back ${pct(cp.B2BPct)}`, "CPs that started before the last one was on disk: writes wait", cp.B2BPct >= 10 ? "bad" : cp.B2BPct >= 2 ? "warn" : "ok"]);
  if (cp.DeferredPct > 0) parts.push([`deferred ${pct(cp.DeferredPct)}`, "CPs needed while the last still ran, held back a moment: a step before back-to-back", cp.DeferredPct >= 20 ? "bad" : cp.DeferredPct >= 5 ? "warn" : "ok"]);
  if (cp.NVLogPct > 0) {
    const x = cp.NVLogNormal ? cp.NVLog / cp.NVLogNormal : null;
    parts.push([`NVLog full ${pct(cp.NVLogPct)}${x != null && x >= 1.5 ? ` (×${x.toFixed(1)})` : ""}`, "CPs started because NVLog half filled before the 10-second timer: the write rate", "ok"]);
  }
  return (
    <span>
      {cp.PerMin.toFixed(1)}/min
      {parts.map(([t, help, s]) => <span key={t} className={`muted ${tone(s)}`} title={help}>{" · "}{t}</span>)}
    </span>
  );
}

function Problems({ p, state }: { p: string[] | null; state: State }) {
  if (!p?.length) return <span className="muted">{stateWord[state]}</span>;
  return <span className={tone(state)}>{p.join("; ")}</span>;
}

/** NetApp headroom (node CPU, aggregates) and consistency points. */
export function NetAppPressure({ cluster, node, aggr }: { cluster?: string; node?: string; aggr?: string }) {
  const q = useQuery({
    queryKey: ["netapp-pressure", cluster ?? ""],
    queryFn: ({ signal }) => api<NAPressureResp>(`/api/netapp/pressure${cluster ? `?cluster=${enc(cluster)}` : ""}`, signal),
    staleTime: 60_000,
  });
  if (q.isPending) return <section className="pn"><div className="ph"><b>Headroom and consistency points</b></div><LoadingRows what="NetApp headroom" rows={3} /></section>;
  if (q.isError) return <section className="pn"><div className="ph"><b>Headroom and consistency points</b></div><div className="pb"><Failed error={q.error} onRetry={() => void q.refetch()} /></div></section>;
  const d = q.data;
  const nodes = (d.Nodes ?? []).filter((n) => (!node || n.Node === node) && !aggr);
  const aggrs = (d.Aggrs ?? []).filter((a) => (!aggr || a.Aggr === aggr) && (!node || a.Node === node));
  const estate = !cluster;
  const where = (c: string) => <Link to={objectHref("array", { name: c, platform: "ontap" })}>{c}</Link>;
  // Node and aggregate names open their own pages (no link when the name is not reported).
  const nm = (to: string, text: string) => (to ? <Link to={to}>{text}</Link> : text || "–");
  return (
    <section className="pn" aria-label="NetApp headroom and consistency points">
      <div className="ph">
        <b>Headroom and consistency points{estate ? ": NetApp nodes and aggregates past or near their optimal point" : ""}</b>
        <span className="note">
          100% = ONTAP's optimal point: past it, a little more work costs a lot more latency. Headroom here is the
          15-minute average; the Capacity page's Headroom tab shows the busiest daily p95 of 7 days, so the two differ.
          {estate && d.VMsBehind > 0 ? ` ${d.VMsBehind} VMs on a node or aggregate past it.` : ""}
        </span>
      </div>
      {d.NotRead?.map((n) => <p key={n} className="pb note">{n}</p>)}
      {estate && nodes.length === 0 && aggrs.length === 0 && !d.NotRead?.length && (
        <p className="pb note">Every NetApp node ({d.NodesRead}) and aggregate ({d.AggrsRead}) is under its optimal point, with healthy consistency points.</p>
      )}
      {nodes.length > 0 && (
        <table className="fixed">
          <thead><tr>
            {estate && <th>Cluster</th>}<th>Node</th>
            <th title="CPU utilisation as a % of ONTAP's optimal point, 15-minute average">CPU headroom used</th>
            <th title="Latency now / at the optimal point">Latency</th>
            <th title="Daily moving average: a spike or all day">Daily</th>
            <th title="Consistency points (CPs) per minute and their kinds">Consistency points</th>
            <th className="n" title="Share of time the node is writing a CP to disk">In a CP</th>
            <th className="n" title="VMs with a LUN on this node">VMs</th>
            <th className="nap-prob">Problem</th>
          </tr></thead>
          <tbody>
            {nodes.map((n) => (
              <tr key={n.Cluster + "/" + n.Node}>
                {estate && <td>{where(n.Cluster)}</td>}<td>{nm(objectHref("node", { cluster: n.Cluster, node: n.Node }), n.Node)}</td>
                <td><HeadBar h={n.Head} /></td><td><Lat h={n.Head} /></td><td><Trend h={n.Head} /></td>
                <td><CPCell cp={n.CP} /></td>
                <td className="n" title={n.CP?.TimeNormal != null ? `normally ${pct(n.CP.TimeNormal)}` : undefined}>{pct(n.CP?.TimePct)}</td>
                <td className="n">{n.VMs || "–"}</td>
                <td><Problems p={n.Problems} state={n.State} /></td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {aggrs.length > 0 && (
        <table className="fixed">
          <thead><tr>
            {estate && <th>Cluster</th>}<th>Aggregate</th><th>Node</th>
            <th title="Aggregate headroom: its utilisation as a % of ONTAP's optimal point, 15-minute average. ONTAP's optimal point weighs latency too, so it can pass 100% while its disks read normal busy on the aggregate's page">Aggregate headroom used</th>
            <th title="Latency now / at the optimal point">Latency</th>
            <th title="Daily moving average: a spike or all day">Daily</th>
            <th className="n" title="VMs with a LUN on a volume of this aggregate">VMs</th>
            <th className="nap-prob">Problem</th>
          </tr></thead>
          <tbody>
            {aggrs.map((a) => (
              <tr key={a.Cluster + "/" + a.Aggr}>
                {estate && <td>{where(a.Cluster)}</td>}<td>{nm(objectHref("aggr", { cluster: a.Cluster, aggr: a.Aggr }), a.Aggr)}</td><td>{nm(objectHref("node", { cluster: a.Cluster, node: a.Node }), a.Node)}</td>
                <td><HeadBar h={a.Head} /></td><td><Lat h={a.Head} /></td><td><Trend h={a.Head} /></td>
                <td className="n">{a.VMs || "–"}</td>
                <td><Problems p={a.Problems} state={a.State} /></td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {(d.Errors?.length ?? 0) > 0 && <p className="pb note warn">Partly read: {d.Errors!.join("; ")}</p>}
    </section>
  );
}
