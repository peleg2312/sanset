import { useEffect, useState, type CSSProperties, type ReactNode } from "react";
import { Link, useLocation } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { RolloutAlert } from "../components/RolloutAlert";
import { api, apiDown, notReached, srcName, arrayLabel, fmtTime, issueText, kilo, latState, ms, num, ratio, slowCount, type ArrayHealth, type Capacity, type ChangePage, type Estate, type Expiries, type TriageResp, type TriageState, type Insights, type Present, type Problems as ProblemsResp, type Sources, type Summary, POOL_FULL } from "../api";
import { Failed, Loading, LoadingRows } from "../components/Status";
import { Sev } from "../components/Sev";
import { ChangeList } from "../components/ChangeList";
import { ageText, useFreshness } from "../components/Stale";
import { Purpose } from "../components/Purpose";
import { causeName, causeSev } from "../components/Causes";
import { TeamNotes, notesQuery } from "../components/TeamNotes";
import { MorningBrief } from "../components/MorningBrief";
import { IncidentsCard } from "../components/IncidentsCard";
import "./incidents.css";
import { PeerOutliers } from "../components/Analysis";
import { loadPins, PinnedRow, savePins } from "../components/pins";
import { has, nothing, storage } from "../components/present";
import { pageFor } from "../components/pages";
import { TriageActions, TriageBadges } from "../components/Triage";
import "./home.css";

const enc = encodeURIComponent;
// [link, short label, longer hint shown as a tooltip]
const tasks: [string, string, string][] = [
  ["/vms?slow=1", "Why is a VM slow?", "Full SAN path, latency by hop, what is off normal"],
  ["/luns", "Can I remove a LUN?", "Every user of a NAA, with a delete check"],
  ["/impact", "What breaks if I reboot?", "Paths lost for a switch, FI, host or array port"],
  ["/fabric", "Is the fabric OK?", "Logins, zones, single-fabric hosts, link errors"],
  ["/reclaim", "What can I reclaim?", "Orphans with the evidence to prove it"],
];
// Topology issues that already show as open problems; the risks panel leaves them out.
const asProblem = ["hba_not_logged_in", "single_fabric", "hba_not_zoned"];
// Each risk row opens the list that holds those objects; the rest open Reclaim and risks.
const riskLink: Record<string, string> = {
  pv_unbound: "/reclaim?kind=pv", powerflex_volume_unmapped: "/reclaim?kind=powerflex", rdm_no_hosts: "/luns?kind=stale_rdm",
  lun_conflict: "/luns?kind=conflict", path_host_blind: "/checks?open=vm_path_blind", powerflex_unmapped_in_use: "/checks?open=pflex_unmapped_in_use", datastore_without_naa: "/reclaim?kind=datastore",
};
// Short labels on Home; "LUN", not "device".
const riskText: Record<string, string> = { ...issueText, pv_unbound: "Released OpenShift PV still holding storage" };
// Off-normal volumes (ONTAP, PowerFlex) open the heatmap cut to their system.
const heatPlatform: Record<string, string> = { ontap: "ontap", pflex: "powerflex" };
const TOP = 6;
// The estate strip holds 8 cells on one line at 1440 px and up; with more (conflict and stale RDM cells on a
// bad day) the last one wrapped alone onto a full-width second line, so it becomes the even two-row grid.
const STRIP_ONE_LINE = 8;


// Arrays by IOPS: one even grid of tiles, busiest first, coloured by how far their worst storage group is from normal.
// Every off-normal array gets a tile; calm arrays fill the grid to whole rows of five; the calm tail folds into one line.
function Treemap({ e }: { e: Estate }) {
  // Arrays whose Unisphere is stale show faded, with the age in the tooltip: their IOPS is not live.
  const f = useFreshness().data;
  const oldSrc = new Map((f?.Sources ?? []).filter((x) => x.Stale && x.Type === "unisphere").map((x) => [x.Name, x]));
  const old = (a: string) => oldSrc.get(f?.Arrays[a] ?? "");
  const arrays = [...(e.Arrays ?? [])].sort((a, b) => b.IOPS - a.IOPS);
  if (!arrays.length) return <div className="empty">No array metrics yet.</div>;
  // Warn when the worst group is close to the slow rule: within 80% of slowMs and already past the ratio.
  const drift = (a: ArrayHealth) => a.SlowGroups > 0 || ((a.WorstNow ?? 0) >= 0.8 * e.SlowMs && a.Ratio >= e.SlowRatio);
  const off = arrays.filter(drift);
  const target = Math.max(10, Math.ceil(off.length / 5) * 5);
  const big = arrays.filter((a) => !off.includes(a)).slice(0, Math.max(0, target - off.length));
  const shown = [...off, ...big].sort((a, b) => b.IOPS - a.IOPS);
  const rest = arrays.filter((a) => !shown.includes(a));
  const restIOPS = rest.reduce((s, a) => s + a.IOPS, 0);
  const max = arrays[0].IOPS || 1;
  return (
    <>
      <div className="hm-arrs">
        {shown.map((a) => {
          // Red for a saturated front end (the array is the cause); amber for slow groups of their own or drift.
          const st = a.Cause === "director" ? "crit" : drift(a) ? "warn" : "";
          const o = old(a.Array);
          return (
            // An off-normal tile opens its worst storage group's LUNs (as Also off normal does); a calm one the heatmap.
            <Link key={a.Array} className={`hm-arr ${st}${o ? " old" : ""}`} to={st === "crit" ? "/neighbours" : st && a.Worst ? `/luns?group=${enc(`${a.Array}/${a.Worst}`)}` : "/heatmap"}
              title={`PowerMax ${a.Array}. ${o ? `Stale: numbers ${ageText(o.AgeSeconds ?? 0)} old (${o.Name}). ` : ""}${st === "crit" ? `Front end ${Math.round(a.Busy ?? 0)}% busy. ` : ""}${a.Groups} storage groups${a.SlowGroups ? `, ${a.SlowGroups} slow` : ""}, worst ${a.Worst} at ${ms(a.WorstNow)}${st && knownRatio(a) ? `, ${ratio(a.Ratio)} normal` : ""}`}>
              <span className="hm-arr-t"><b>{/^PMAX /.test(arrayLabel(a.Array)) ? <><span className="hm-pfx">PMAX </span>{arrayLabel(a.Array).slice(5)}</> : arrayLabel(a.Array)}</b>{st === "crit" ? <em>FE {Math.round(a.Busy ?? 0)}%</em> : st && <em>{tileSignal(a)}</em>}</span>
              <span className="hm-arr-s">{kilo(a.IOPS)} IOPS{e.ArraysAsOf?.[a.Array] ? <span className="note"> · as of {fmtTime(e.ArraysAsOf[a.Array])}</span> : st && <span className="note"> · {a.Worst}</span>}</span>
              <i className="hm-arr-bar" aria-hidden="true"><i style={{ width: `${Math.max(2, (a.IOPS / max) * 100)}%` }} /></i>
            </Link>
          );
        })}
      </div>
      {rest.length > 0 && (
        <div className="hm-foot"><Link className="more" to="/heatmap">{num(rest.length)} more arrays, {kilo(restIOPS)} IOPS, all normal</Link></div>
      )}
    </>
  );
}

// A ratio of 1 is "no normal known yet" (first weeks, or a new group): say how many groups are slow instead of "×1.0".
const knownRatio = (a: ArrayHealth) => a.Ratio > 1.05;
function tileSignal(a: ArrayHealth): string {
  return knownRatio(a) ? ratio(a.Ratio) : a.SlowGroups ? `${a.SlowGroups} slow` : ms(a.WorstNow);
}

/** Ten tile-shaped placeholders, the grid Treemap draws, so the panel keeps its height when metrics land. */
function TileSkeleton() {
  return (
    <div className="hm-arrs" role="status" aria-busy="true">
      <span className="sr-only">Loading array metrics…</span>
      {Array.from({ length: 10 }, (_, i) => (
        <span key={i} className="hm-arr hm-arr-skel" aria-hidden="true">
          <span className="skel" style={{ width: `${[62, 54, 58, 66, 50][i % 5]}%` }} />
          <span className="skel" style={{ width: "44%" }} />
          <span className="skel hm-arr-bar" />
        </span>
      ))}
    </div>
  );
}

/** Open/close: opens in one step and fades in (see .hm-reveal); closed content is inert (not focusable). */
function Reveal({ open, id, children }: { open: boolean; id?: string; children: ReactNode }) {
  return (
    <div id={id} className={`hm-reveal${open ? " open" : ""}`} inert={!open}>
      <div>{children}</div>
    </div>
  );
}

// tip: the row's tooltip, on the li, since the stretched title link covers the row.
// Words the team's notes use for each kind of root cause (team notes search on Home).
const causeWords: Record<string, string> = {
  director: "front end director busy", writepend: "write pending cache", srdf: "srdf replication", array: "array slow",
  group: "storage group slow", pool: "powerflex pool", aggr: "netapp aggregate", fabric: "slow drain fabric", host: "host side",
};

type Prob = {
  key: string; pin?: boolean; tip?: string; s: "crit" | "warn"; title: ReactNode; sub?: ReactNode; to: string; count?: number; right?: string; detail?: ReactNode;
  /** Root causes: what people said (docs/triage.md) and the key to change it. */
  tri?: TriageState; triKey?: string;
};

function ProbRow({ p, canTriage }: { p: Prob; canTriage: boolean }) {
  const [open, setOpen] = useState(false);
  const [acts, setActs] = useState(false);
  return (
    <li title={p.tip}>
      <Sev s={p.s} compact />
      <span className="hm-pt">
        <Link to={p.to}>{p.title}</Link>
        {p.sub && <span className="note"> {p.sub}</span>}
        {p.tri && <> <TriageBadges st={p.tri} /></>}
        {p.triKey && canTriage && (
          <>
            {" "}
            <button type="button" className="more" aria-expanded={acts} onClick={() => setActs(!acts)} title="Acknowledge, assign or snooze">{acts ? "Close" : "Triage"}</button>
            {acts && <div className="hm-detail"><TriageActions k={p.triKey} st={p.tri} canEdit /></div>}
          </>
        )}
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

// While latency is still loading (or unreachable), "nothing is off normal" would be a false all-clear.
/** Lists pinned from Ask SANset, on this browser: live counts, one click to the list. Hidden when none.
 * A pin whose list needs a kind of source the site no longer has is left out (its count would read as 0). */
function MyLists({ pr }: { pr: Present | undefined }) {
  const [pins, setPins] = useState(loadPins);
  const shown = pins.filter((p) => has(pr, pageFor(p.Open.split("?")[0])?.needs));
  if (!shown.length) return null;
  const remove = (api: string) => { const n = pins.filter((p) => p.API !== api); savePins(n); setPins(n); };
  return (
    <section className="pn" aria-labelledby="h-mylists">
      <div className="ph"><h2 id="h-mylists">My lists<span className="count">{shown.length}</span></h2><span className="note">Pinned from Ask SANset on this browser</span></div>
      <ul className="hm-rows">{shown.map((p) => <PinnedRow key={p.API} p={p} onRemove={() => remove(p.API)} />)}</ul>
    </section>
  );
}

function Problems({ rows: allRows, pending, noMetrics, muted, canTriage }: { rows: Prob[]; pending: boolean; noMetrics: unknown; muted: Prob[]; canTriage: boolean }) {
  const [all, setAll] = useState(false);
  const [unacked, setUnacked] = useState(false);
  const acked = allRows.filter((r) => r.tri?.Ack).length;
  const rows = unacked ? allRows.filter((r) => !r.tri?.Ack) : allRows;
  return (
    <section className="pn hm-pn hm-first" aria-labelledby="problems" id="problems-panel">
      <div className="ph"><h2 id="problems">Open problems<span className={`count${allRows.some((r) => r.s === "crit") ? " crit" : ""}`}>{num(allRows.length)}</span></h2>
        {acked > 0 ? <button type="button" className="tog" aria-pressed={unacked} onClick={() => setUnacked(!unacked)} title="Leave out problems someone acknowledged">Unacknowledged only<small>{num(allRows.length - acked)}</small></button> : <span className="note">Worst first</span>}
      </div>
      {rows.length === 0 ? (pending ? <LoadingRows what="open problems" rows={5} /> : <div className="empty">{noMetrics ? `No topology problems. Latency is unknown: ${apiDown(noMetrics) ? "SANset's API is not answering" : "metrics are not reachable"}.` : "Nothing is off normal right now."}</div>) : (
        <>
          <ul className="hm-rows">{rows.slice(0, TOP).map((p) => <ProbRow key={p.key} p={p} canTriage={canTriage} />)}</ul>
          {rows.length > TOP && (
            <>
              <Reveal open={all} id="problems-more"><ul className="hm-rows hm-more">{rows.slice(TOP).map((p) => <ProbRow key={p.key} p={p} canTriage={canTriage} />)}</ul></Reveal>
              <div className="hm-foot">
                <button type="button" className="more" aria-expanded={all} aria-controls="problems-more" onClick={() => setAll(!all)}>
                  {all ? "Show fewer" : `Show all ${rows.length}`}
                </button>
              </div>
            </>
          )}
        </>
      )}
      {muted.length > 0 && (
        <div className="hm-foot note" title={muted.map((m) => m.key).join(", ")}>
          {num(muted.length)} more in maintenance or snoozed, not counted · <Link to="/checks">windows</Link>
        </div>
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
  const crit = useQuery({ queryKey: ["problems"], queryFn: ({ signal }) => api<ProblemsResp>("/api/problems", signal), retry: false, refetchInterval: 60_000 });
  // The same 90-day trend as the Capacity page (its default), the report, the brief and the Grafana runway,
  // so a pool's "days" here is the number its link opens.
  const cap = useQuery({ queryKey: ["capacity", "90d"], queryFn: ({ signal }) => api<Capacity>("/api/capacity?window=90d", signal), retry: false });
  const exp = useQuery({ queryKey: ["expiries"], queryFn: ({ signal }) => api<Expiries>("/api/expiries", signal), retry: false, refetchInterval: 600_000 });
  const tri = useQuery({ queryKey: ["triage"], queryFn: ({ signal }) => api<TriageResp>("/api/triage", signal), retry: false });
  // The header's "open problems" link is /#problems: scroll there once the panel is drawn.
  const { hash, key } = useLocation();
  const drawn = q.isSuccess;
  useEffect(() => {
    if (drawn && hash === "#problems") document.getElementById("problems-panel")?.scrollIntoView({ block: "start" });
  }, [drawn, hash, key]);
  if (q.isPending) return <Loading what="the estate" />;
  if (q.isError) return <Failed error={q.error} onRetry={() => q.refetch()} />;
  const s = q.data.Summary;
  // What the site has: tiles and panels for kinds of source it does not have are left out (present.tsx).
  const pr = q.data.Present;
  if (nothing(pr)) return <NoSources />;
  // Aria alone adds no objects: no VMs to hang its numbers on, so no "nothing broke" or "0 problems".
  if (!has(pr, ["VMware", ...storage, "MDS", "UCS", "OpenShift"])) return <NoSources ariaOnly />;
  const vmw = has(pr, ["VMware"]), arr = has(pr, storage);
  const k = s.LUNsByKind;
  const iss = s.Issues ?? {};
  const e = est.data;
  const arrays = e?.Arrays ?? [];
  // Arrays by root cause: a saturated front end is the array's problem; lone slow groups are their own.
  const busyArrays = arrays.filter((a) => a.Cause === "director").length;
  const slowArrays = arrays.filter((a) => a.SlowGroups > 0).length;

  // Open problems: one row per root cause (a busy front end, a PowerFlex pool, an ONTAP aggregate, slow-drain
  // ports, an array's slow groups, a lone group); every host-side cause folds into one row.
  const rows: Prob[] = [];
  const muted: Prob[] = []; // snoozed or in a maintenance window: listed apart, not counted
  const causes = e?.Causes ?? [];
  // Aria down: slow VM counts are the last known ones (or not known); storage rows stand on their own.
  const asOf = e?.VMsAsOf ? fmtTime(e.VMsAsOf) : "";
  // One Aria down: only its vCenters' VMs are "as of" or unknown.
  const vcs = e?.StaleVCs?.length ? `${e.StaleVCs.slice(0, 2).join(", ")}${e.StaleVCs.length > 2 ? ` +${e.StaleVCs.length - 2}` : ""} ` : "";
  const vmsNote = e?.VMsUnknown ? `${vcs ? `${vcs}unknown, ` : ""}Aria down` : asOf ? `${vcs}as of ${asOf}, Aria down` : "";
  const allUnknown = !!e?.VMsUnknown && !vcs;
  // A late Unisphere: its arrays' rows are its last numbers.
  const arrAsOf = (a: string) => (e?.ArraysAsOf?.[a] ? `as of ${fmtTime(e.ArraysAsOf[a])}` : "");
  for (const c of causes.filter((c) => c.Kind !== "host")) {
    const vms = Math.max(c.VMsOn ?? 0, c.Count);
    const n = c.Objects ?? 1;
    const worst = c.Members?.[0];
    const lat = c.Now != null ? `${ms(c.Now)}${c.Normal ? `, ${ratio(c.Now / c.Normal)} normal` : ""}` : "";
    let title: ReactNode, sub: ReactNode, to: string;
    switch (c.Kind) {
      case "director":
        title = <b>{arrayLabel(c.Array)}: FE directors {Math.round(c.Busy ?? 0)}% busy</b>;
        sub = `${n} slow group${n === 1 ? "" : "s"} on ${(c.Items ?? []).slice(0, 3).join(", ")}`;
        to = "/neighbours";
        break;
      case "writepend":
        title = <b>{arrayLabel(c.Array)}: cache write pending {Math.round(c.Pending ?? 0)}%</b>;
        sub = `${n} group${n === 1 ? "" : "s"}, ${num(c.Count)} VM${c.Count === 1 ? "" : "s"} slow on writes; reads normal`;
        to = `/luns?slow=1&array=${enc(c.Array)}`;
        break;
      case "srdf":
        title = <b>{arrayLabel(c.Array)}: SRDF/S group {c.Group}{c.Remote ? ` to ${arrayLabel(c.Remote)}` : ""}, {ms(c.RDFTime ?? null)} remote write</b>;
        sub = `${n} group${n === 1 ? "" : "s"}, ${num(c.Count)} VM${c.Count === 1 ? "" : "s"} slow on writes; reads normal`;
        to = "/replication";
        break;
      case "array":
        title = <b>{arrayLabel(c.Array)}: {n} storage groups slow</b>;
        sub = worst ? `worst ${worst}, ${lat}` : lat;
        to = `/luns?slow=1&array=${enc(c.Array)}`;
        break;
      case "pool":
        title = <b>PowerFlex {c.Array}, pool {c.Group}{c.Rebuilding ? ": rebuilding" : ""}</b>;
        sub = `${n} volume${n === 1 ? "" : "s"} slow, ${lat}`;
        to = `/heatmap?platform=powerflex&array=${enc(c.Array)}`;
        break;
      case "aggr":
        title = <b>NetApp {c.Array}{c.Group ? `, ${c.Group}` : ""}</b>;
        sub = `${n} volume${n === 1 ? "" : "s"} slow, ${lat}`;
        to = `/heatmap?platform=ontap&array=${enc(c.Array)}`;
        break;
      case "fabric":
        title = <b>{c.Group === "slow-drain" ? "Slow drain" : "Host links near line rate"} on {n} switch port{n === 1 ? "" : "s"}</b>;
        sub = `${num(c.Hosts ?? 0)} host${c.Hosts === 1 ? "" : "s"} behind them`;
        to = "/congestion";
        break;
      default:
        title = <b>{c.Group}, {arrayLabel(c.Array)}</b>;
        sub = lat;
        to = `/luns?group=${enc(`${c.Array}/${c.Group}`)}`;
    }
    const late = c.Kind === "director" || c.Kind === "writepend" || c.Kind === "srdf" || c.Kind === "array" || c.Kind === "group" ? arrAsOf(c.Array) : "";
    if (late) sub = <>{sub} · <span className="warn">{late}, Unisphere late</span></>;
    (c.Triage?.Snoozed || c.Triage?.Maint ? muted : rows).push({
      // No vCenter: no "0 VMs" (not known, not zero).
      key: c.Key, s: causeSev(c, e!), count: vms, tri: c.Triage, triKey: `cause:${c.Key}`, right: vmw ? `${num(vms)} VM${vms === 1 ? "" : "s"}` : "", title, sub,
      tip: vmw ? `${num(c.VMsOn ?? 0)} VMs on it${allUnknown ? "" : `, ${num(c.Count)} slow now`}` : "No vCenter configured, so the VMs on it are not known",
      // With slow VMs, the row opens the slow-VM list cut to this cause; else the page that shows it.
      to: c.Count > 0 && !allUnknown ? `/vms?slow=1&cause=${enc(c.Key)}` : to,
      detail: c.Kind !== "group" && (c.Members?.length ?? 0) > 1 ? c.Members!.map((m) => <span key={m} className="chip">{m}</span>) : undefined,
    });
  }
  const hostSide = causes.filter((c) => c.Kind === "host").sort((a, b) => b.Count - a.Count);
  if (hostSide.length) {
    // On a bad day the server sends only the biggest causes; it counts them all.
    const vms = e?.HostSideVMs ?? hostSide.reduce((n, c) => n + c.Count, 0);
    const hosts = e?.HostSideHosts ?? hostSide.length;
    rows.push({
      key: "host-side", s: "warn", count: vms, right: `${num(vms)} VMs`,
      title: <b>Host side on {num(hosts)} host{hosts > 1 ? "s" : ""}</b>, sub: `VMs slow, storage normal${vmsNote ? `, ${vmsNote}` : ""}`,
      to: "/vms?slow=1",
      detail: hostSide.map((c) => {
        const vc = (c.VMs ?? [])[0]?.split("/")[0];
        const label = <>{c.Host} <small>{num(c.Count)}</small></>;
        return vc ? <Link key={c.Key} className="chip" to={`/hosts/${enc(vc)}/${enc(c.Host)}`}>{label}</Link> : <span key={c.Key} className="chip">{label}</span>;
      }),
    });
  }
  const add = (p: Prob) => { rows.push(p); };
  if (iss.hba_not_logged_in) add({ key: "hba-login", s: "crit", title: <>{num(iss.hba_not_logged_in)} HBA{iss.hba_not_logged_in > 1 ? "s" : ""} not logged in to any switch</>, to: "/fabric" });
  if (iss.single_fabric) add({ key: "single", s: "warn", count: iss.single_fabric, right: `${num(iss.single_fabric)} VMs`, title: <>Storage on one fabric only</>, to: "/vms?problems=1" });
  if (iss.hba_not_zoned) add({ key: "hba-zone", s: "warn", title: <>{num(iss.hba_not_zoned)} HBA{iss.hba_not_zoned > 1 ? "s" : ""} logged in but in no active zone</>, to: "/fabric" });
  for (const x of (src.data?.Sources ?? []).filter((x) => x.Status === "late" || x.Status === "failing")) {
    add({ key: `src-${x.Name}`, pin: true, s: x.Status === "failing" ? "crit" : "warn", title: <>Source {srcName(x.Name)} is {x.Status}</>,
      // Age in the app's own words ("21 min"), not the collector's "21m"; the raw reason stays in the tooltip.
      tip: x.Why || undefined, sub: x.LastSuccess ? `last data ${ageText(Math.max(0, Date.now() / 1000 - x.LastSuccess))} ago` : "no data yet", to: `/sources?open=${enc(x.Type)}` });
  }
  // Certificates, licences and contracts ending within 30 days (docs/expiry.md).
  for (const x of (exp.data?.Items ?? []).filter((x) => x.Level === "crit" || x.Level === "warn")) {
    add({
      key: `exp-${x.Kind}-${x.Name}`, s: x.Level === "crit" ? "crit" : "warn", to: "/sources#expiries",
      title: <>{x.Kind === "certificate" ? `Certificate of ${srcName(x.Name)}` : x.Name} {x.DaysLeft < 0 ? "has ended" : `ends in ${num(x.DaysLeft)} day${x.DaysLeft === 1 ? "" : "s"}`}</>,
      sub: new Date(x.Ends).toLocaleDateString(), tip: x.Note,
    });
  }
  // Criticals the health scores hold beyond slow storage: replication, switch health, full pools, failed parts.
  for (const x of crit.data?.Problems ?? []) {
    add({
      key: `crit-${x.Rule}-${x.Title}`, s: "crit", title: <b>{x.Title}</b>, to: x.Link || "/health",
      sub: x.Count === 1 ? x.Detail : undefined, right: x.Count > 1 ? `${num(x.Count)} systems` : undefined,
      detail: x.Count > 1 ? (x.Objects ?? []).map((o) => <span key={o} className="chip">{o}</span>) : undefined,
    });
  }
  // By impact: VMs affected, doubled for critical; a critical problem with no VM count (HBA, source) weighs as 100 VMs.
  const impact = (p: Prob) => (p.count ?? (p.s === "crit" ? 100 : 0)) * (p.s === "crit" ? 2 : 1);
  // Late or failing sources lead: every number below them may be old.
  rows.sort((a, b) => Number(!!b.pin) - Number(!!a.pin) || impact(b) - impact(a));

  // Off normal now leaves out storage groups already listed as open problems, so no row shows twice.
  const offKind: Partial<Record<string, string>> = { group: "sg", array: "sg", director: "sg", pool: "pflex", aggr: "ontap" };
  const inProblems = new Set(causes.flatMap((c) => (c.Kind === "group" ? [c.Group] : c.Members ?? []).map((m) => `${offKind[c.Kind]}|${c.Array}|${m}`)));
  const offAll = ins.data?.OffNormal ?? [];
  // The server knows every object under a cause (a cause names only its first 50): prefer its list and count.
  const outside = ins.data?.OutsideTotal != null;
  const off = outside ? ins.data!.Outside ?? [] : offAll.filter((o) => !inProblems.has(`${o.Kind}|${o.System}|${o.ID}`));
  const offMore = outside ? Math.max(0, ins.data!.OutsideTotal! - Math.min(TOP, off.length))
    : Math.max(0, (ins.data?.OffNormalTotal ?? 0) - (offAll.length - off.length) - Math.min(TOP, off.length));

  const risks = Object.entries(iss).filter(([kind]) => !asProblem.includes(kind)).sort((a, b) => b[1] - a[1]);
  // Space and risks sit side by side: show as many pools as risk rows (3 to 5) so neither panel has a hole.
  // Full pools first, whatever their growth (a pool at 100% does not grow); then the ones growing toward full.
  const usedOf = (p: { Used: number; Total: number }) => (p.Total > 0 ? p.Used / p.Total : 0);
  const fullPools = [...(cap.data?.Pools ?? [])].filter((p) => usedOf(p) >= POOL_FULL).sort((a, b) => usedOf(b) - usedOf(a));
  const growing = [...(cap.data?.Pools ?? [])].filter((p) => p.DaysLeft != null && usedOf(p) < POOL_FULL).sort((a, b) => a.DaysLeft! - b.DaysLeft!);
  const pools = [...fullPools, ...growing].slice(0, Math.max(Math.min(5, Math.max(3, risks.length)), Math.min(fullPools.length, 8)));

  // [link, number, label, tone, tooltip]. One line at 1440; below that a clean two-row grid (see home.css).
  const strip: ([string, ReactNode, string, string?, string?] | false)[] = [
    // Red goes on the slow count, not the array total.
    arr && (busyArrays ? ["/neighbours", num(busyArrays), `of ${num(arrays.length)} arrays FE busy`, "crit", "Arrays whose front-end directors are saturated"]
      : slowArrays ? ["/heatmap", num(slowArrays), `of ${num(arrays.length)} arrays slow`, "warn", "Arrays with slow storage groups"]
      : ["/heatmap", arrays.length ? num(arrays.length) : "–", arrays.length ? "arrays, all normal" : "arrays", "em"]),
    // No Aria: no VM latency at all, so no "0 VMs slow".
    !(vmw && has(pr, ["Aria"])) ? false : allUnknown ? ["/sources", "?", "VMs slow: Aria down", "warn", "No slow VM numbers since Aria stopped"]
      : ["/vms?slow=1", slowCount(e), vmsNote ? (vcs ? "VMs slow" : `VMs slow as of ${asOf}`) : "VMs slow", e?.SlowTotal ? "crit" : vmsNote ? "warn" : "em",
        vmsNote ? (vcs ? `${e!.StaleVCs!.join(", ")}: ${e!.VMsUnknown ? "not known" : `last known, as of ${asOf}`}, Aria down` : "Last known: Aria is down")
          : e?.SlowCapped ? `At least ${num(e.SlowTotal)}: only the ${num(500)} worst were checked against their normal (no stored VM normals yet)` : undefined],
    vmw && ["/vms", num(s.VMs), "VMs", undefined, `${num(s.VCenters)} vCenters`],
    vmw && ["/vms?view=hosts", num(s.Hosts), "hosts", undefined, `${num(s.Clusters)} clusters`],
    (vmw || arr) && ["/luns", num(s.LUNs), "LUNs"],
    vmw && ["/luns?kind=datastore", num(s.Datastores), "datastores"],
    vmw && ["/luns?kind=rdm", num(k.rdm ?? 0), "RDMs"],
    vmw && ["/luns?kind=unused", num(k.unused ?? 0), "unused LUNs"],
  ];
  if (k.conflict) strip.push(["/luns?kind=conflict", num(k.conflict), "datastore and RDM", "warn"]);
  if (k.stale_rdm) strip.push(["/luns?kind=stale_rdm", num(k.stale_rdm), `stale RDM${k.stale_rdm > 1 ? "s" : ""}`, "warn"]);
  // Counted without the cells a site does not have (no Aria, no VMware), so the grid has no empty column.
  const cells = strip.filter((x) => x !== false);

  return (
    <>
      <section className="hm-hero" aria-labelledby="h-home">
        <div><h1 id="h-home">Home</h1><Purpose /></div>
        <nav className="hm-tasks" aria-label="Common tasks">
          {tasks.filter(([to]) => has(pr, pageFor(to.split("?")[0])?.needs) && (to !== "/vms?slow=1" || has(pr, ["Aria"]))).map(([to, t, d]) => <Link key={to} className="btn sm" to={to} title={d}>{t}</Link>)}
        </nav>
      </section>
      <MorningBrief />
      {has(pr, ["VMware", ...storage, "MDS"]) && <IncidentsCard />}
      <RolloutAlert ready={!q.isPending && !est.isPending} />
      <nav className={`hm-strip${cells.length > STRIP_ONE_LINE ? " two" : ""}`} aria-label="Estate size" style={{ "--n": Math.ceil(cells.length / 2) } as CSSProperties}>
        {cells.map(([to, n, label, st, tip]) => (
          <Link key={to} to={to} className={st} title={tip}><b>{n}</b> {label}</Link>
        ))}
      </nav>
      <div className="hm-grid hm-lead">
        <Problems rows={rows} pending={est.isPending} noMetrics={est.error} muted={muted} canTriage={tri.data?.can_edit ?? false} />
        {arr && <section className="pn hm-pn" aria-labelledby="h-off">
          <div className="ph"><h2 id="h-off">Also slower than normal</h2><span className="note">{ins.data?.Seasonal ? "Write latency vs its normal for this hour of the week" : "Write latency vs 4-week normal"}</span></div>
          {!ins.data ? (ins.isPending ? <LoadingRows what="off normal" rows={5} /> : <div className="empty">{notReached(ins.error)}</div>) : off.length === 0 ? <div className="empty">{offAll.length ? "Only the open problems are off normal." : "Every storage group and volume is near its normal."}</div> : (
            <>
              <ul className="hm-rows">
                {off.slice(0, TOP).map((o) => (
                  <li key={o.Kind + o.System + o.ID} className="hm-one">
                    {/* Same rule as everywhere else: red only past the slow line, not on ratio alone. */}
                    <Sev s={latState(o.NowMs, o.NormalMs, e?.SlowMs, e?.SlowRatio) === "crit" ? "crit" : "warn"} compact />
                    <span className="hm-pt" title={`${o.ID}, ${o.Kind === "sg" ? arrayLabel(o.System) : o.System}: write ${ms(o.NowMs)}, ${o.NoNormal ? "normal not known yet" : `normal ${ms(o.NormalMs)}`}`}>
                      {o.Kind === "sg" ? <Link to={`/luns?group=${enc(`${o.System}/${o.ID}`)}`}><b>{o.ID}</b></Link>
                        : o.Kind === "pflex" ? <Link to={`/luns?pfvolume=${enc(`${o.System}/${o.ID}`)}`}><b>{o.ID}</b></Link>
                        : heatPlatform[o.Kind] ? <Link to={`/heatmap?platform=${heatPlatform[o.Kind]}&array=${enc(o.System)}`}><b>{o.ID}</b></Link> : <b>{o.ID}</b>}
                      <span className="note"> {o.Kind === "sg" ? arrayLabel(o.System) : o.System}</span>
                    </span>
                    <span className="hm-r" title={o.Seasonal ? `Normal for this hour of the week ${ms(o.NormalMs)}, band up to ${ms(o.BandMs ?? 0)}, score ${o.Score}` : o.Learning ? "Learning: not enough history for an hour-of-week normal yet, so judged by the 4-week median" : undefined}>
                      {ms(o.NowMs)}{o.NoNormal ? <span className="note">, normal not known yet</span> : <>, <b>{ratio(o.Ratio)}</b></>}{o.Learning && !o.NoNormal && <span className="note"> learning</span>}</span>
                  </li>
                ))}
              </ul>
              {offMore > 0 && <div className="hm-foot"><Link className="more" to={`/ask?q=${enc("What is off normal right now?")}`}>{num(offMore)} more</Link></div>}
            </>
          )}
        </section>}
      </div>
      {has(pr, ["VMware", "PowerMax", "PowerFlex", "MDS"]) && <PeerOutliers />}
      {e && causes.length > 0 && <TeamNotes title="Team notes on today's problems" q={notesQuery(
        [...causes].sort((a, b) => Number(causeSev(b, e) === "crit") - Number(causeSev(a, e) === "crit")).slice(0, 2)
          .flatMap((c) => [...causeName(c), c.Group, c.Array, c.Host, causeWords[c.Kind]]), 300)} />}
      {arr && <section className="pn" aria-labelledby="h-arrays">
        <div className="ph"><h2 id="h-arrays">Arrays, busiest first</h2><span className="note">Colour: worst storage group vs 4-week normal</span></div>
        {e ? <Treemap e={e} /> : est.isPending ? <TileSkeleton /> : <div className="empty">{apiDown(est.error) ? "SANset's API is not answering" : "Metrics are not reachable"}, so array health is unknown.</div>}
      </section>}
      {/* Space and topology risks: two short lists in one quiet panel, below the live problems. */}
      <div className="pn hm-pair">
        {arr && <section className="hm-half" aria-labelledby="h-space">
          <div className="ph"><h2 id="h-space">Running out of space</h2><span className="note">Full now, then 90-day trend</span></div>
          {pools.length === 0 ? (cap.isPending ? <LoadingRows what="pools" /> : <div className="empty">No pool is full or growing toward full.</div>) : (
            <>
              <ul className="hm-rows">
                {pools.map((p) => (
                  <li key={p.Platform + p.Array + p.Name}>
                    <span className="hm-pt"><Link to={`/capacity?pool=${enc(`${p.Platform}/${p.Array}/${p.Name}`)}`}>{arrayLabel(p.Array)}</Link> <span className="note">{p.Name}</span></span>
                    {usedOf(p) >= POOL_FULL ? <b className="hm-r crit">{Math.round(usedOf(p) * 100)}% used</b>
                      : <b className={`hm-r${p.DaysLeft! < 90 ? " crit" : ""}`}>{Math.round(p.DaysLeft!)} days</b>}
                  </li>
                ))}
              </ul>
              <div className="hm-foot"><Link className="more" to="/capacity">All {num(cap.data?.Pools.length ?? 0)} pools</Link></div>
            </>
          )}
        </section>}
        <section className="hm-half" aria-labelledby="h-risk">
          <div className="ph"><h2 id="h-risk">Inventory risks</h2></div>
          {risks.length === 0 && !exp.data?.Note ? <div className="empty">No inventory risks found.</div> : (
            <>
              <ul className="hm-rows">
                {risks.map(([kind, n]) => <li key={kind}><span className="hm-pt"><Link to={riskLink[kind] ?? "/reclaim"}>{riskText[kind] ?? kind}</Link></span><b className="hm-r">{num(n)}</b></li>)}
                {(exp.data?.Note ?? 0) > 0 && <li><span className="hm-pt"><Link to="/sources#expiries">Certificates or contracts ending within {exp.data!.NoteDays} days</Link></span><b className="hm-r">{num(exp.data!.Note)}</b></li>}
              </ul>
              <div className="hm-foot"><Link className="more" to="/reclaim">All risks</Link></div>
            </>
          )}
        </section>
      </div>
      <MyLists pr={pr} />
      <section className="pn" aria-labelledby="h-chg">
        <div className="ph"><h2 id="h-chg">Changed in the last 24 hours<span className="count">{chg.data ? num(chg.data.Total) : ""}</span></h2></div>
        {!chg.data ? (chg.isPending ? <LoadingRows what="changes" rows={6} /> : <div className="empty">Change history not available.</div>) : !chg.data.Rows?.length ? <div className="empty">Nothing changed in the last 24 hours.</div> : (
          <>
            <div className="scroll"><ChangeList rows={chg.data.Rows} /></div>
            <div className="chg-foot"><Link className="more" to="/history?since=24h">{chg.data.Total > 1 ? `All ${num(chg.data.Total)} changes` : "What changed"}</Link></div>
          </>
        )}
      </section>
    </>
  );
}

/** Home on a fresh install: no source of any kind configured yet. */
function NoSources({ ariaOnly }: { ariaOnly?: boolean }) {
  return (
    <>
      <section className="hm-hero" aria-labelledby="h-home">
        <div><h1 id="h-home">Home</h1><Purpose /></div>
      </section>
      <section className="pn">
        <p className="pb">
          {ariaOnly
            ? <>Only Aria is configured. Aria gives VM latency, but SANset needs a vCenter (kuparashit), an array or a switch to list VMs and map their paths. Add one in <Link to="/settings">Settings</Link>, Sources.</>
            : <>No sources configured yet. Add vCenters (kuparashit), Aria, arrays and switches in <Link to="/settings">Settings</Link>, Sources; <Link to="/sources">Sources</Link> then shows when each one last answered.</>}
        </p>
      </section>
    </>
  );
}
