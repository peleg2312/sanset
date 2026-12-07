import { useEffect, useState, type ReactNode } from "react";
import { Link, useLocation } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, arrayLabel, issueText, latState, ms, num, type ArrayHealth, type Capacity, type ChangePage, type Estate, type Insights, type Sources, type Summary } from "../api";
import { Failed, Loading } from "../components/Status";
import { SearchBox } from "../components/SearchBox";
import { Sev } from "../components/Sev";
import { ChangeList } from "../components/ChangeList";
import "./home.css";

const enc = encodeURIComponent;
const vmLink = (ref: string) => `/vms/${enc(ref.split("/")[0])}/${enc(ref.split("/")[1])}`;
// [link, short label, longer hint shown as a tooltip]
const tasks: [string, string, string][] = [
  ["/ask", "Ask SANset", "Any VM, LUN, fabric or pool question, answered from SANset"],
  ["/vms?slow=1", "Why is a VM slow?", "Full SAN path, latency by hop, what is off normal"],
  ["/luns", "Can I remove a LUN?", "Every user of a NAA, with a delete check"],
  ["/impact", "What breaks if I reboot?", "Paths lost for a switch, FI, host or array port"],
  ["/fabric", "Fabric health", "Logins, zones, single-fabric hosts, link errors"],
  ["/reclaim", "What can I reclaim?", "Orphans with the evidence to prove it"],
];
// Topology issues that already show as open problems; the risks panel leaves them out.
const asProblem = ["hba_not_logged_in", "single_fabric", "hba_not_zoned"];
const TOP = 6;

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
            {st ? `${a.Ratio.toFixed(1)}x normal, ${a.Worst}` : "normal"}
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

/** Animated open/close: the grid row grows from 0fr to 1fr; closed content is inert (not focusable). */
function Reveal({ open, id, children }: { open: boolean; id?: string; children: ReactNode }) {
  return (
    <div id={id} className={`hm-reveal${open ? " open" : ""}`} inert={!open}>
      <div>{children}</div>
    </div>
  );
}

type Prob = { key: string; s: "crit" | "warn"; title: ReactNode; sub?: ReactNode; to: string; count?: number; right?: string; detail?: ReactNode };

function ProbRow({ p }: { p: Prob }) {
  const [open, setOpen] = useState(false);
  return (
    <li>
      <Sev s={p.s} compact />
      <span className="hm-pt">
        <Link to={p.to}>{p.title}</Link>
        {p.sub && <span className="note"> {p.sub}</span>}
        {p.detail && (
          <>
            {" "}
            <button type="button" className="more" aria-expanded={open} aria-controls={`d-${p.key}`} onClick={() => setOpen(!open)}>{open ? "Hide" : "Which?"}</button>
            <Reveal open={open} id={`d-${p.key}`}><div className="hm-detail">{p.detail}</div></Reveal>
          </>
        )}
      </span>
      <span className="hm-r">{p.right}</span>
    </li>
  );
}

function Problems({ rows, total }: { rows: Prob[]; total: number }) {
  const [all, setAll] = useState(false);
  return (
    <section className="pn hm-pn" aria-labelledby="problems" id="problems-panel">
      <div className="ph"><h2 id="problems">Open problems<span className="count">{num(total)}</span></h2></div>
      {rows.length === 0 ? <div className="empty">Nothing is off normal right now.</div> : (
        <>
          <ul className="hm-rows">{rows.slice(0, TOP).map((p) => <ProbRow key={p.key} p={p} />)}</ul>
          {rows.length > TOP && (
            <>
              <Reveal open={all} id="problems-more"><ul className="hm-rows hm-more">{rows.slice(TOP).map((p) => <ProbRow key={p.key} p={p} />)}</ul></Reveal>
              <div className="hm-foot">
                <button type="button" className="more" aria-expanded={all} aria-controls="problems-more" onClick={() => setAll(!all)}>
                  {all ? "Show fewer" : `Show all ${rows.length}`}
                </button>
              </div>
            </>
          )}
        </>
      )}
    </section>
  );
}

export function Home() {
  const q = useQuery({ queryKey: ["summary"], queryFn: ({ signal }) => api<Summary>("/api/summary", signal) });
  const est = useQuery({ queryKey: ["estate"], queryFn: ({ signal }) => api<Estate>("/api/estate", signal), retry: false });
  const src = useQuery({ queryKey: ["sources"], queryFn: ({ signal }) => api<Sources>("/api/sources", signal), retry: false });
  const ins = useQuery({ queryKey: ["insights"], queryFn: ({ signal }) => api<Insights>("/api/insights", signal), retry: false, refetchInterval: 120_000 });
  const chg = useQuery({ queryKey: ["changes", "home"], queryFn: ({ signal }) => api<ChangePage>("/api/changes?since=24h&limit=6", signal), retry: false, refetchInterval: 300_000 });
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

  // Open problems: one row per slow storage group; every host-side cause folds into one row.
  const rows: Prob[] = [];
  let total = 0;
  const causes = e?.Causes ?? [];
  for (const c of causes.filter((c) => c.Kind === "group")) {
    const crit = latState(c.Now, c.Normal, e!.SlowMs, e!.SlowRatio) === "crit";
    const first = (c.VMs ?? [])[0];
    rows.push({
      key: c.Key, s: crit ? "crit" : "warn", count: c.Count, right: `${num(c.Count)} VM${c.Count === 1 ? "" : "s"}`,
      title: <b>{c.Group}, {arrayLabel(c.Array)}</b>, sub: <>{ms(c.Now)} write, normal {ms(c.Normal)}</>,
      to: first ? vmLink(first) : "/vms?slow=1",
    });
    total++;
  }
  const hostSide = causes.filter((c) => c.Kind === "host").sort((a, b) => b.Count - a.Count);
  if (hostSide.length) {
    // On a bad day the server sends only the biggest causes; it counts them all.
    const vms = e?.HostSideVMs ?? hostSide.reduce((n, c) => n + c.Count, 0);
    const hosts = e?.HostSideHosts ?? hostSide.length;
    rows.push({
      key: "host-side", s: "warn", count: vms, right: `${num(vms)} VMs`,
      title: <b>Host side on {num(hosts)} host{hosts > 1 ? "s" : ""}</b>, sub: "VMs slow, storage normal",
      to: "/vms?slow=1",
      detail: hostSide.map((c) => {
        const vc = (c.VMs ?? [])[0]?.split("/")[0];
        const label = <>{c.Host} <small>{num(c.Count)}</small></>;
        return vc ? <Link key={c.Key} className="chip" to={`/hosts/${enc(vc)}/${enc(c.Host)}`}>{label}</Link> : <span key={c.Key} className="chip">{label}</span>;
      }),
    });
    total += hosts;
  }
  if (e?.CausesTotal != null) total = e.CausesTotal; // every cause, also those not sent
  const add = (p: Prob) => { rows.push(p); total++; };
  if (iss.hba_not_logged_in) add({ key: "hba-login", s: "crit", title: <>{num(iss.hba_not_logged_in)} HBA{iss.hba_not_logged_in > 1 ? "s" : ""} not logged in to any switch</>, to: "/fabric" });
  if (iss.single_fabric) add({ key: "single", s: "warn", count: iss.single_fabric, right: `${num(iss.single_fabric)} VMs`, title: <>Storage on one fabric only</>, to: "/vms?problems=1" });
  if (iss.hba_not_zoned) add({ key: "hba-zone", s: "warn", title: <>{num(iss.hba_not_zoned)} HBA{iss.hba_not_zoned > 1 ? "s" : ""} logged in but in no active zone</>, to: "/fabric" });
  for (const x of (src.data?.Sources ?? []).filter((x) => x.Status === "late" || x.Status === "failing")) {
    add({ key: `src-${x.Name}`, s: x.Status === "failing" ? "crit" : "warn", title: <>Source {x.Name} is {x.Status}</>, sub: x.Why, to: `/sources?open=${enc(x.Type)}` });
  }
  // By impact: VMs affected, doubled for critical; a critical problem with no VM count (HBA, source) weighs as 100 VMs.
  const impact = (p: Prob) => (p.count ?? (p.s === "crit" ? 100 : 0)) * (p.s === "crit" ? 2 : 1);
  rows.sort((a, b) => impact(b) - impact(a));

  const pools = [...(cap.data?.Pools ?? [])].filter((p) => p.DaysLeft != null).sort((a, b) => a.DaysLeft! - b.DaysLeft!).slice(0, 5);
  const risks = Object.entries(iss).filter(([kind]) => !asProblem.includes(kind)).sort((a, b) => b[1] - a[1]);
  const built = new Date(s.BuiltAt).toLocaleString(undefined, { hour: "2-digit", minute: "2-digit", day: "numeric", month: "short" });

  return (
    <>
      <section className="hm-hero" aria-labelledby="h-home">
        <div className="hm-head">
          <h1 id="h-home">Estate health</h1>
          <span className="note">Topology built {built}</span>
        </div>
        <SearchBox hero />
        <nav className="hm-tasks" aria-label="Common tasks">
          {tasks.map(([to, t, d]) => <Link key={to} className="btn sm" to={to} title={d}>{t}</Link>)}
        </nav>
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
        <div className="ph"><h2 id="h-arrays">Arrays by IOPS</h2><span className="note">Colour = worst storage group against its 4-week normal</span></div>
        {e ? <Treemap e={e} /> : est.isPending ? <Loading what="array metrics" /> : <div className="empty">Metrics are not reachable, so array health is unknown.</div>}
      </section>
      <div className="hm-grid">
        <Problems rows={rows} total={total} />
        <section className="pn hm-pn" aria-labelledby="h-off">
          <div className="ph"><h2 id="h-off">Off normal now</h2><span className="note">Write latency vs 4-week normal</span></div>
          {!ins.data ? <div className="empty">{ins.isPending ? "Loading…" : "Metrics are not reachable."}</div> : ins.data.OffNormal.length === 0 ? <div className="empty">Every storage group and volume is near its normal.</div> : (
            <>
              <ul className="hm-rows">
                {ins.data.OffNormal.slice(0, TOP).map((o) => (
                  <li key={o.Kind + o.System + o.ID}>
                    <Sev s={o.Ratio >= 4 ? "crit" : "warn"} compact />
                    <span className="hm-pt">
                      {o.Kind === "sg" ? <Link to={`/luns?array=${enc(o.System)}&q=`}><b>{o.ID}</b></Link> : <b>{o.ID}</b>}
                      <span className="note"> {o.Kind === "sg" ? arrayLabel(o.System) : o.System}</span>
                    </span>
                    <span className="hm-r" title={`normal ${ms(o.NormalMs)}`}>{ms(o.NowMs)}, <b>{o.Ratio.toFixed(1)}×</b></span>
                  </li>
                ))}
              </ul>
              {ins.data.OffNormalTotal > TOP && <div className="hm-foot"><Link className="more" to="/ask">{num(ins.data.OffNormalTotal - TOP)} more: ask what is slow</Link></div>}
            </>
          )}
        </section>
        <section className="pn hm-pn" aria-labelledby="h-space">
          <div className="ph"><h2 id="h-space">Running out of space</h2><span className="note">30-day trend</span></div>
          {pools.length === 0 ? <div className="empty">{cap.isPending ? "Loading…" : "No pool is growing toward full."}</div> : (
            <>
              <ul className="hm-rows">
                {pools.map((p) => (
                  <li key={p.Platform + p.Array + p.Name}>
                    <span className="hm-pt">{p.Name} <span className="note">{arrayLabel(p.Array)}</span></span>
                    <b className={`hm-r${p.DaysLeft! < 90 ? " crit" : ""}`}>{Math.round(p.DaysLeft!)} days</b>
                  </li>
                ))}
              </ul>
              <div className="hm-foot"><Link className="more" to="/capacity">All {num(cap.data?.Pools.length ?? 0)} pools</Link></div>
            </>
          )}
        </section>
        <section className="pn hm-pn" aria-labelledby="h-risk">
          <div className="ph"><h2 id="h-risk">Topology risks</h2><span className="note">Latest inventory</span></div>
          {risks.length === 0 ? <div className="empty">No data problems found.</div> : (
            <ul className="hm-rows">
              {risks.map(([kind, n]) => <li key={kind}><span className="hm-pt">{issueText[kind] ?? kind}</span><b className="hm-r">{num(n)}</b></li>)}
            </ul>
          )}
        </section>
      </div>
      <section className="pn" aria-labelledby="h-chg">
        <div className="ph"><h2 id="h-chg">Changed in the last 24 hours<span className="count">{chg.data ? num(chg.data.Total) : ""}</span></h2><span className="note">zoning, logins, masking, storage groups, moves</span></div>
        {!chg.data ? <div className="empty">{chg.isPending ? "Loading…" : "Change history not available."}</div> : !chg.data.Rows?.length ? <div className="empty">Nothing changed in the last 24 hours.</div> : (
          <>
            <div className="scroll"><ChangeList rows={chg.data.Rows} /></div>
            <div className="chg-foot"><Link className="more" to="/history?since=24h">{chg.data.Total > chg.data.Rows.length ? `All ${num(chg.data.Total)} changes` : "Open What changed"}</Link></div>
          </>
        )}
      </section>
      <section className="pn" aria-labelledby="h-luns">
        <div className="ph"><h2 id="h-luns">LUNs by use</h2></div>
        <div className="hm-uses">
          {[["datastore", "Datastores"], ["rdm", "RDMs"], ["unused", "Unused"], ["conflict", "Datastore and RDM"], ["stale_rdm", "Stale RDMs"]].map(([kind, label]) => (
            <Link key={kind} to={`/luns?kind=${kind}`}><b>{num(k[kind] ?? 0)}</b><span>{label}</span></Link>
          ))}
        </div>
      </section>
    </>
  );
}
