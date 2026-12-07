import { useEffect } from "react";
import { Link, useLocation } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, arrayLabel, issueText, latState, ms, num, type ArrayHealth, type Capacity, type Estate, type Insights, type Sources, type Summary } from "../api";
import { Failed, Loading } from "../components/Status";
import { SearchBox } from "../components/SearchBox";
import { causeTitle } from "../components/Causes";
import { Sev } from "../components/Sev";

const enc = encodeURIComponent;
const tasks: [string, string, string][] = [
  ["/ask", "Ask in plain words", "Any VM, LUN, fabric or pool question, answered from SANset"],
  ["/vms?slow=1", "Why is this VM slow?", "Full SAN path, latency by hop, what is off normal"],
  ["/luns", "Can I remove this LUN?", "Every user of a NAA, with a delete check"],
  ["/impact", "What breaks if I reboot this?", "Paths lost for a switch, FI, host or array port"],
  ["/fabric", "Is the fabric healthy?", "Logins, zones, single-fabric hosts, link errors"],
  ["/reclaim", "What can I reclaim?", "Orphans with the evidence to prove it"],
];

function kilo(n: number): string {
  if (n >= 1e6) return `${(n / 1e6).toFixed(1)}M`;
  if (n >= 1e3) return `${Math.round(n / 1e3)}k`;
  return `${Math.round(n)}`;
}

// Arrays sized by IOPS, coloured by how far their worst storage group is from normal.
// The top arrays get their own tile; the calm tail folds into one striped tile so 45 arrays still fit.
function Treemap({ e }: { e: Estate }) {
  const arrays = [...(e.Arrays ?? [])].sort((a, b) => b.IOPS - a.IOPS);
  if (!arrays.length) return <div className="empty">No array metrics yet.</div>;
  // Warn when the worst group is close to the slow rule: within 80% of slowMs and already past the ratio.
  const drift = (a: ArrayHealth) => a.SlowGroups > 0 || ((a.WorstNow ?? 0) >= 0.8 * e.SlowMs && a.Ratio >= e.SlowRatio);
  const off = arrays.filter(drift);
  const big = arrays.filter((a) => !off.includes(a)).slice(0, Math.max(0, 9 - off.length));
  const shown = [...off, ...big].sort((a, b) => b.IOPS - a.IOPS);
  const rest = arrays.filter((a) => !shown.includes(a));
  const restIOPS = rest.reduce((s, a) => s + a.IOPS, 0);
  const max = arrays[0].IOPS || 1;
  return (
    <div className="treemap">
      {shown.map((a) => {
        const st = a.SlowGroups > 0 ? "crit" : drift(a) ? "warn" : "";
        return (
          <Link key={a.Array} className={`tm ${st}`} to="/heatmap" style={{ flex: `${Math.max(1, (a.IOPS / max) * 4)} 1 140px` }}
            title={`${a.Groups} storage groups, worst ${a.Worst} at ${ms(a.WorstNow)}`}>
            <b>{arrayLabel(a.Array)}</b>
            {kilo(a.IOPS)} IOPS
            <br />
            {st ? `${a.Ratio.toFixed(1)}x normal latency, ${a.Worst}` : "normal"}
          </Link>
        );
      })}
      {rest.length > 0 && (
        <Link className="tm rest" to="/heatmap" style={{ flex: "3 1 260px" }}>
          <b>{rest.length} more arrays</b>
          {kilo(restIOPS)} IOPS, all within normal
        </Link>
      )}
    </div>
  );
}

type Row = { s: "crit" | "warn"; text: React.ReactNode; to: string; right?: string };

export function Home() {
  const q = useQuery({ queryKey: ["summary"], queryFn: ({ signal }) => api<Summary>("/api/summary", signal) });
  const est = useQuery({ queryKey: ["estate"], queryFn: ({ signal }) => api<Estate>("/api/estate", signal), retry: false });
  const src = useQuery({ queryKey: ["sources"], queryFn: ({ signal }) => api<Sources>("/api/sources", signal), retry: false });
  const ins = useQuery({ queryKey: ["insights"], queryFn: ({ signal }) => api<Insights>("/api/insights", signal), retry: false, refetchInterval: 120_000 });
  const cap = useQuery({ queryKey: ["capacity", "30d"], queryFn: ({ signal }) => api<Capacity>("/api/capacity?window=30d", signal), retry: false });
  // The header's "open problems" link is /#problems: scroll there once the panel is drawn.
  const { hash, key } = useLocation();
  const drawn = q.isSuccess;
  useEffect(() => {
    if (drawn && hash === "#problems") document.getElementById("problems-panel")?.scrollIntoView({ block: "start" });
  }, [drawn, hash, key]);
  if (q.isPending) return <Loading what="the estate" />;
  if (q.isError) return <Failed error={q.error} />;
  const s = q.data.Summary;
  const k = s.LUNsByKind;
  const iss = s.Issues ?? {};
  const e = est.data;
  const arrays = e?.Arrays ?? [];
  const slowArrays = arrays.filter((a) => a.SlowGroups > 0).length;

  // Open problems: one line per cause, not per VM.
  const rows: Row[] = [];
  for (const c of e?.Causes ?? []) {
    const crit = c.Kind === "group" && latState(c.Now, c.Normal, e!.SlowMs, e!.SlowRatio) === "crit";
    const first = (c.VMs ?? [])[0];
    rows.push({ s: crit ? "crit" : "warn", text: <>{causeTitle(c)}</>, to: first ? `/vms/${enc(first.split("/")[0])}/${enc(first.split("/")[1])}` : "/vms?slow=1", right: `${num(c.Count)} VMs` });
  }
  if (iss.hba_not_logged_in) rows.push({ s: "crit", text: <>{num(iss.hba_not_logged_in)} host HBA{iss.hba_not_logged_in > 1 ? "s" : ""} not logged in to any switch</>, to: "/fabric" });
  if (iss.single_fabric) rows.push({ s: "warn", text: <>{num(iss.single_fabric)} VMs with storage on one fabric only</>, to: "/vms?problems=1" });
  if (iss.hba_not_zoned) rows.push({ s: "warn", text: <>{num(iss.hba_not_zoned)} HBA{iss.hba_not_zoned > 1 ? "s" : ""} logged in but in no active zone</>, to: "/fabric" });
  for (const x of (src.data?.Sources ?? []).filter((x) => x.Status === "late" || x.Status === "failing")) {
    rows.push({ s: x.Status === "failing" ? "crit" : "warn", text: <>{x.Name} is {x.Status}{x.Why ? `: ${x.Why}` : ""}</>, to: "/sources" });
  }
  const pools = [...(cap.data?.Pools ?? [])].filter((p) => p.DaysLeft != null).sort((a, b) => a.DaysLeft! - b.DaysLeft!).slice(0, 5);
  const risks = Object.entries(iss).sort((a, b) => b[1] - a[1]);

  return (
    <>
      <div className="pagehead">
        <h1>Search and estate health</h1>
        <span className="note">Topology built {new Date(s.BuiltAt).toLocaleString(undefined, { hour: "2-digit", minute: "2-digit", day: "numeric", month: "short" })}</span>
      </div>
      <section aria-label="Search">
        <b style={{ display: "block", marginBottom: 8 }}>Search by VM, host, datastore, NAA, WWN or PVC</b>
        <SearchBox hero />
        <p className="note" style={{ marginTop: 6 }}>Partial names, IDs and WWNs with or without colons all work. Press / anywhere to search.</p>
      </section>
      <section aria-labelledby="h-tasks">
        <h2 id="h-tasks" style={{ marginBottom: 10 }}>Common tasks</h2>
        <div className="tasks">
          {tasks.map(([to, t, d]) => <Link key={to} className="task" to={to}><b>{t}</b><span>{d}</span></Link>)}
        </div>
      </section>
      <section className="kpis" aria-label="Estate size">
        <Link className={`kpi${slowArrays ? " crit" : ""}`} to="/heatmap"><b>{arrays.length || "–"}</b><span>arrays{arrays.length ? `, ${slowArrays ? `${slowArrays} slow` : "all normal"}` : ""}</span></Link>
        <Link className={`kpi${e?.SlowTotal ? " crit" : ""}`} to="/vms?slow=1"><b>{num(e?.SlowTotal ?? 0)}</b><span>VMs slow now</span></Link>
        <Link className="kpi" to="/vms"><b>{num(s.VMs)}</b><span>VMs on {num(s.VCenters)} vCenters</span></Link>
        <Link className="kpi" to="/vms?view=hosts"><b>{num(s.Hosts)}</b><span>ESXi hosts in {num(s.Clusters)} clusters</span></Link>
        <Link className="kpi" to="/luns"><b>{num(s.LUNs)}</b><span>LUNs and devices</span></Link>
        <Link className="kpi" to="/luns?kind=datastore"><b>{num(s.Datastores)}</b><span>datastores</span></Link>
      </section>
      <section className="pn" aria-labelledby="h-arrays">
        <div className="ph"><h2 id="h-arrays">Arrays by IOPS and distance from normal</h2><span className="note">Normal = 4-week median of the worst storage group</span></div>
        {e ? <Treemap e={e} /> : est.isPending ? <Loading what="array metrics" /> : <div className="empty">Metrics are not reachable, so array health is unknown.</div>}
      </section>
      <div className="home2">
        <section className="pn" aria-labelledby="problems" id="problems-panel">
          <div className="ph"><h2 id="problems">Open problems</h2><span className="note">{rows.length}</span></div>
          {rows.length === 0 ? <div className="empty">Nothing is off normal right now.</div> : (
            <ul className="rows">
              {rows.map((r, i) => (
                <li key={i}>
                  <span><Sev s={r.s} /> <Link to={r.to}>{r.text}</Link></span>
                  <span className="note">{r.right}</span>
                </li>
              ))}
            </ul>
          )}
        </section>
        <section className="pn" aria-labelledby="h-off">
          <div className="ph"><h2 id="h-off">Off normal now</h2><span className="note">Write latency against its 4-week normal</span></div>
          {!ins.data ? <div className="empty">{ins.isPending ? "Loading…" : "Metrics are not reachable."}</div> : ins.data.OffNormal.length === 0 ? <div className="empty">Every storage group and volume is near its normal.</div> : (
            <ul className="rows">
              {ins.data.OffNormal.slice(0, 6).map((o) => (
                <li key={o.Kind + o.System + o.ID}>
                  <span><Sev s={o.Ratio >= 4 ? "crit" : "warn"} /> {o.Kind === "sg" ? <Link to={`/luns?array=${enc(o.System)}&q=`}>{o.ID}</Link> : o.ID} <span className="note">{o.Label}, {o.Kind === "sg" ? arrayLabel(o.System) : o.System}</span></span>
                  <b title={`normal ${ms(o.NormalMs)}`}>{ms(o.NowMs)}, {o.Ratio.toFixed(1)}×</b>
                </li>
              ))}
              {ins.data.OffNormalTotal > 6 && <li><Link to="/ask">{num(ins.data.OffNormalTotal - 6)} more: ask what is slow now</Link><span /></li>}
            </ul>
          )}
        </section>
        <section className="pn" aria-labelledby="h-space">
          <div className="ph"><h2 id="h-space">Running out of space</h2><span className="note">Straight-line forecast, last 30 days</span></div>
          {pools.length === 0 ? <div className="empty">{cap.isPending ? "Loading…" : "No pool is growing toward full."}</div> : (
            <ul className="rows">
              {pools.map((p) => (
                <li key={p.Platform + p.Array + p.Name}>
                  <span>{p.Name}, {arrayLabel(p.Array)}</span>
                  <b className={p.DaysLeft! < 90 ? "crit" : ""} style={{ color: p.DaysLeft! < 90 ? "var(--critical)" : undefined }}>{Math.round(p.DaysLeft!)} days</b>
                </li>
              ))}
              <li><Link to="/capacity">All {num(cap.data?.Pools.length ?? 0)} pools on Capacity</Link><span /></li>
            </ul>
          )}
        </section>
        <section className="pn" aria-labelledby="h-risk">
          <div className="ph"><h2 id="h-risk">Topology risks</h2><span className="note">from the latest inventory</span></div>
          {risks.length === 0 ? <div className="empty">No data problems found.</div> : (
            <ul className="rows">
              {risks.map(([kind, n]) => (
                <li key={kind}><span>{issueText[kind] ?? kind}</span><b>{num(n)}</b></li>
              ))}
            </ul>
          )}
        </section>
        <section className="pn" aria-labelledby="h-luns">
          <div className="ph"><h2 id="h-luns">LUNs by use</h2><span className="note">from kuparashit</span></div>
          <ul className="rows">
            {[["datastore", "Datastores"], ["rdm", "RDMs"], ["unused", "Unused (orphans)"], ["conflict", "Both datastore and RDM"], ["stale_rdm", "Stale RDMs, no host sees them"]].map(([kind, label]) => (
              <li key={kind}><Link to={`/luns?kind=${kind}`}>{label}</Link><b>{num(k[kind] ?? 0)}</b></li>
            ))}
          </ul>
        </section>
      </div>
    </>
  );
}
