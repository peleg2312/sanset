import { useEffect, useState, type ReactNode } from "react";
import { foldNotes } from "../notefold";
import { Link, useLocation } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { RolloutAlert } from "../components/RolloutAlert";
import { api, apiDown, arrayHref, fiLink, elemName, serialsShort, notReached, srcName, arrayLabel, fmtDateTime, fmtTime, fmtWhen, infoIssues, issueText, kilo, latState, ms, naLoneVolume, num, ratio, slowCount, type ArrayHealth, type Capacity, type ChangePage, type Count, type Estate, type TriageResp, type TriageState, type IncidentsResp, type Insights, type OCPSummary, type OpticsResp, type Present, type Summary, POOL_FULL } from "../api";
import type { FabricHealth } from "./FabricPage";
import { Failed, Loading, LoadingRows } from "../components/Status";
import { Sev, StatusMark } from "../components/Sev";
import { objLink } from "../data/objects";
import { objectHref, poolHref, unitHref } from "../links";
import { ChangeList, historyStart } from "../components/ChangeList";
import { ageText, useFreshness } from "../components/Stale";
import { feeds } from "../srcfeeds";
import { Purpose } from "../components/Purpose";
import { causeName, causeSev } from "../components/Causes";
import { TeamNotes, notesQuery } from "../components/TeamNotes";
import { MorningBrief } from "../components/MorningBrief";
import { issueProblems, useOpenProblems } from "../components/openProblems";
import "./incidents.css";
import { PeerOutliers } from "../components/Analysis";
import { loadPins, PinnedRow, savePins } from "../components/pins";
import { AIOnDuty } from "../components/AIDuty";
import { has, nothing, storage } from "../components/present";
import { noLatency } from "../sitetext";
import { arraysNotInText, capacityUnread, layerTone } from "../coldstart";
import { pageFor } from "../components/pages";
import { TriageActions, TriageBadges } from "../components/Triage";
import { smooth } from "../base";
import "./home.css";
import { feedsMayBeOld, srcState } from "../srcstate";

const enc = encodeURIComponent;
// Small task links in the status band: [link, label, tooltip].
const tasks: [string, string, string][] = [
  ["/impact", "What breaks if I reboot?", "Paths lost for a switch, FI, host or array port"],
  ["/luns", "Can I remove a LUN?", "Every user of a NAA, with a delete check"],
  ["/reclaim", "What can I reclaim?", "Orphans with the evidence to prove it"],
];
// Topology issues that already show as open problems; the risks panel leaves them out.
const asProblem: readonly string[] = issueProblems;
// Each risk row opens the list that holds those objects; the rest open Reclaim and risks.
const riskLink: Record<string, string> = {
  pv_unbound: "/reclaim?kind=pv", powerflex_volume_unmapped: "/reclaim?kind=powerflex", rdm_no_hosts: "/luns?kind=stale_rdm",
  lun_conflict: "/luns?kind=conflict", path_host_blind: "/checks?open=vm_path_blind", powerflex_unmapped_in_use: "/checks?open=pflex_unmapped_in_use", datastore_without_naa: "/reclaim?kind=datastore",
};
// Short labels on Home; "LUN", not "device".
const riskText: Record<string, string> = { ...issueText, pv_unbound: "Released OpenShift PV still holding storage" };
// Off-normal volumes (ONTAP, PowerFlex) open the heatmap cut to their system.
const heatPlatform: Record<string, string> = { ontap: "ontap", pflex: "powerflex" };


// Arrays by IOPS: small tiles (serial, signal, IOPS bar), busiest first, edged by how far their worst storage group is
// from normal. Every off-normal array gets a tile; on a calm day the six busiest show; the calm tail folds into one line.
function Treemap({ e }: { e: Estate }) {
  // The bars grow in once, when the tiles first draw; polling re-sorts tiles (moving a node restarts its animation),
  // so the intro class comes off after the first run.
  const [intro, setIntro] = useState(true);
  useEffect(() => { const t = setTimeout(() => setIntro(false), 900); return () => clearTimeout(t); }, []);
  // Arrays whose Unisphere is stale show faded, with the age in the tooltip: their IOPS is not live.
  const f = useFreshness().data;
  const oldSrc = new Map((f?.Sources ?? []).filter((x) => x.Stale && x.Type === "unisphere").map((x) => [x.Name, x]));
  const old = (a: string) => (f?.Streams?.[a] != null ? undefined : oldSrc.get(f?.Arrays[a] ?? "")); // a streaming array is live
  const arrays = [...(e.Arrays ?? [])].sort((a, b) => b.IOPS - a.IOPS);
  if (!arrays.length) return <div className="empty">No array metrics yet.</div>;
  // Off normal only when the worst group is past the slow line too (latState, as everywhere else): "×5 normal" on a
  // 1.2 ms group is noise, and 20 of 25 arrays carried it (review O11). Otherwise the tile is just its IOPS.
  const drift = (a: ArrayHealth) => a.SlowGroups > 0 || worstOverSlow(a, e.SlowMs, e.SlowRatio);
  // An array without numbers (a missing metric field, a broken array) gets a tile too: never folded into "all normal".
  const off = arrays.filter((a) => drift(a) || a.NoNumbers);
  const target = Math.max(off.length, 6);
  const big = arrays.filter((a) => !off.includes(a)).slice(0, Math.max(0, target - off.length));
  const shown = [...off, ...big].sort((a, b) => b.IOPS - a.IOPS);
  const rest = arrays.filter((a) => !shown.includes(a));
  const restIOPS = rest.reduce((s, a) => s + a.IOPS, 0);
  const max = arrays[0].IOPS || 1;
  return (
    <>
      <div className={`hm-arrs${intro ? " hm-intro" : ""}`}>
        {shown.map((a) => {
          // Red for a saturated front end (the array is the cause); amber for slow groups of their own or drift.
          const st = a.Cause === "director" ? "crit" : drift(a) ? "warn" : "";
          if (a.NoNumbers) {
            return (
              <Link key={a.Array} className="hm-arr old" to={objectHref("array", { name: a.Array, platform: "powermax" })}
                title={`PowerMax ${a.Array}: no storage group latency now (its Unisphere does not send it, or the array answers nothing). Sources says why.`}>
                <span className="hm-arr-t"><b>{arrayLabel(a.Array)}</b></span>
                <span className="hm-arr-s"><span>no numbers</span><span className="hm-arr-io">{a.IOPS ? `${kilo(a.IOPS)} IOPS` : ""}</span></span>
                <i className="hm-arr-bar" aria-hidden="true"><i style={{ width: `${Math.max(2, (a.IOPS / max) * 100)}%` }} /></i>
              </Link>
            );
          }
          const o = old(a.Array);
          return (
            // The tile names the array: it opens the array (a saturated front end on its Front end tab; an off-normal one on its worst group).
            <Link key={a.Array} className={`hm-arr ${st}${o ? " old" : ""}`} to={st === "crit" ? objectHref("array", { name: a.Array, platform: "powermax", tab: "frontend" }) : (st && objectHref("sg", { array: a.Array, sg: a.Worst })) || objectHref("array", { name: a.Array, platform: "powermax" })}
              title={`PowerMax ${a.Array}: ${kilo(a.IOPS)} IOPS${e.ArraysAsOf?.[a.Array] ? ` as of ${fmtTime(e.ArraysAsOf[a.Array])}` : ""}. ${o ? `Stale: numbers ${ageText(o.AgeSeconds ?? 0)} old (${o.Name}). ` : ""}${st === "crit" ? `Front end ${Math.round(a.Busy ?? 0)}% busy. ` : ""}${a.Groups} storage groups${a.SlowGroups ? `, ${a.SlowGroups} slow` : ""}, worst ${a.Worst} at ${ms(a.WorstNow)}${st && knownRatio(a) ? `, ${ratio(a.Ratio)} normal` : ""}`}>
              <span className="hm-arr-t"><b>{arrayLabel(a.Array)}</b></span>
              <span className="hm-arr-s">{st === "crit" ? <em>FE {Math.round(a.Busy ?? 0)}% busy</em> : st ? <em>{tileSignal(a)}</em> : <span>normal</span>}<span className="hm-arr-io">{kilo(a.IOPS)} IOPS</span></span>
              <i className="hm-arr-bar" aria-hidden="true"><i style={{ transform: `scaleX(${Math.max(0.02, a.IOPS / max).toFixed(3)})` }} /></i>
            </Link>
          );
        })}
      </div>
      {/* The grid shows three rows of tiles (home polish CSS; TILES_MIN); the rest are one click away. */}
      {(rest.length > 0 || shown.length > TILES_MIN) && (
        <div className="hm-foot hm-foot-row">
          {shown.length > TILES_MIN && <Link className="more" to="/arrays">All {num(arrays.length)} arrays</Link>}
          {rest.length > 0 && <Link className="more" to="/heatmap">{num(rest.length)} more, {kilo(restIOPS)} IOPS, all normal</Link>}
        </div>
      )}
    </>
  );
}

// Tiles drawn on Home: 3 rows of 3 at 1366 px and up, 4 rows of 2 under it (polish/home.css hides the rest).
const TILES_MIN = 8;
// A ratio of 1 is "no normal known yet" (first weeks, or a new group): say how many groups are slow instead of "×1.0".
const knownRatio = (a: ArrayHealth) => a.Ratio > 1.05;
/** The array's worst storage group is over the slow line (latState "crit": past SlowMs and, with a normal, SlowRatio times it). */
const worstOverSlow = (a: ArrayHealth, slowMs: number, slowRatio: number) =>
  a.WorstNow != null && latState(a.WorstNow, knownRatio(a) ? a.WorstNow / a.Ratio : null, slowMs, slowRatio) === "crit";
function tileSignal(a: ArrayHealth): string {
  return knownRatio(a) ? `${ratio(a.Ratio)} normal` : a.SlowGroups ? `${a.SlowGroups} slow group${a.SlowGroups === 1 ? "" : "s"}` : `worst ${ms(a.WorstNow)}`;
}

/** Six tile-shaped placeholders, the grid Treemap draws, so the panel keeps its height when metrics land. */
function TileSkeleton() {
  return (
    <div className="hm-arrs" role="status" aria-busy="true">
      <span className="sr-only">Loading array metrics…</span>
      {Array.from({ length: 6 }, (_, i) => (
        <span key={i} className="hm-arr hm-arr-skel" aria-hidden="true">
          <span className="skel" style={{ width: `${[62, 54, 58, 66, 50, 60][i]}%` }} />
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
  group: "storage group slow", pool: "powerflex pool", aggr: "netapp aggregate", fabric: "slow drain fabric", fi: "ucs fabric interconnect fi uplink", host: "host side",
};

// inc: the open incident this row is part of (a link beside the row).
type Prob = {
  key: string; pin?: boolean; tip?: string; s: "crit" | "warn"; title: ReactNode; sub?: ReactNode; to: string; count?: number; right?: string; detail?: ReactNode; inc?: string;
  /** Root causes: what people said (docs/triage.md) and the key to change it. */
  tri?: TriageState; triKey?: string;
  /** Rows of one kind (slow storage groups on many arrays): three or more fold into one row (groupRows). */
  grp?: string; grpName?: string;
};

// What a folded row says, per kind of root cause: "<n> arrays: <words>".
const grpWords: Record<string, [string, string]> = {
  array: ["arrays", "storage groups slow"], group: ["storage groups", "slow"], director: ["arrays", "front-end directors busy"],
  writepend: ["arrays", "write cache full"], srdf: ["SRDF/S groups", "slow remote writes"], pool: ["PowerFlex pools", "volumes slow"],
  aggr: ["NetApp systems", "volumes slow"],
};
/** Three or more rows of one kind become one row: worst severity, VMs added up, the rows themselves under Which?. */
function groupRows(rows: Prob[]): Prob[] {
  const by = new Map<string, Prob[]>();
  for (const r of rows) if (r.grp && grpWords[r.grp]) by.set(r.grp, [...(by.get(r.grp) ?? []), r]);
  const out: Prob[] = [];
  const done = new Set<string>();
  for (const r of rows) {
    const g = r.grp && by.get(r.grp);
    if (!g || g.length < 3) { out.push(r); continue; }
    if (done.has(r.grp!)) continue;
    done.add(r.grp!);
    const [what, words] = grpWords[r.grp!];
    const vms = g.reduce((n, x) => n + (x.count ?? 0), 0);
    const anyVMs = g.some((x) => x.right);
    out.push({
      key: `grp-${r.grp}`, s: g.some((x) => x.s === "crit") ? "crit" : "warn", count: vms, to: g[0].to,
      title: <b>{num(g.length)} {what}: {words}</b>, sub: `worst ${g[0].grpName ?? ""}`.trim(),
      right: anyVMs ? `${num(vms)} VMs` : undefined,
      tip: g.map((x) => x.grpName).filter(Boolean).join(", "),
      detail: <ul className="hm-sub">{g.map((x) => <li key={x.key}><Sev s={x.s} compact /><Link to={x.to}>{x.title}</Link>{x.right && <span className="hm-n">{x.right}</span>}</li>)}</ul>,
    });
  }
  return out;
}
// Gilad 2026-12-09: the box was still too tall. Three rows; the rest one click away.
const TOP_ROWS = 3;
function ProbRow({ p, canTriage }: { p: Prob; canTriage: boolean }) {
  const [open, setOpen] = useState(false);
  const [acts, setActs] = useState(false);
  // One line per problem: title and detail truncate (full text in the tooltip); the actions sit at the right edge,
  // and what they open drops in under the row.
  return (
    <li title={p.tip} className="hm-prob">
      <Sev s={p.s} compact />
      <span className="hm-pt">
        <Link to={p.to}>{p.title}</Link>
        {p.sub && <span className="note"> {p.sub}</span>}
      </span>
      <span className="hm-r hm-acts">
        {p.tri && <TriageBadges st={p.tri} />}
        {p.detail && <button type="button" className="more" aria-expanded={open} aria-controls={`d-${p.key}`} onClick={() => setOpen(!open)}>{open ? "Hide" : "Which?"}</button>}
        {p.triKey && canTriage && <button type="button" className="more" aria-expanded={acts} onClick={() => setActs(!acts)} title="Acknowledge, assign or snooze">{acts ? "Close" : "Triage"}</button>}
        {p.inc && <Link className="hm-inc-l" to={`/incidents/${enc(p.inc)}`} title={`Part of incident ${p.inc}`}>incident</Link>}
        {p.right && <span className="hm-n">{p.right}</span>}
      </span>
      {(p.detail || acts) && (
        <div className="hm-under">
          {acts && <div className="hm-detail"><TriageActions k={p.triKey!} st={p.tri} canEdit /></div>}
          {p.detail && <Reveal open={open} id={`d-${p.key}`}><div className="hm-detail">{p.detail}</div></Reveal>}
        </div>
      )}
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

// Needs you now: open problems and open incidents in one list, worst first.
// Every row is in the list; the panel is as tall as the rail beside it and the list scrolls inside (home.css).
function Problems({ rows: allRows, pending, noMetrics, inc, muted, canTriage, noLat, label }: { rows: Prob[]; pending: boolean; noMetrics: unknown; inc?: IncidentsResp; muted: Prob[]; canTriage: boolean; noLat?: boolean; label?: Count }) {
  const [unacked, setUnacked] = useState(false);
  const [all, setAll] = useState(false);
  const acked = allRows.filter((r) => r.tri?.Ack).length;
  const rows = groupRows(unacked ? allRows.filter((r) => !r.tri?.Ack) : allRows);
  const shown = all ? rows : rows.slice(0, TOP_ROWS);
  const closed = inc ? inc.Total - inc.Open : 0;
  return (
    <section className="pn hm-pn hm-first" aria-labelledby="problems" id="problems-panel">
      <div className="ph hm-ph-short"><h2 id="problems" title={label ? [label.Label, ...(label.Parts ?? []).map((x) => x.Label)].join("\n") : undefined}>Needs you now<span className={`count${allRows.some((r) => r.s === "crit") ? " crit" : ""}`}>{num(rows.length)}</span>{rows.length < allRows.length && <small className="note"> {num(allRows.length)} problems</small>}</h2>
        <span className="hm-ph-links">
          {rows.length > TOP_ROWS && <button type="button" className="more" aria-expanded={all} onClick={() => setAll(!all)}>{all ? "Show fewer" : "Show all"}</button>}
          {inc && inc.Total > 0 && <Link className="more" to="/incidents" title={closed > 0 ? `${num(closed)} closed in 24 h` : undefined}>{inc.Open ? `${num(inc.Open)} incident${inc.Open > 1 ? "s" : ""}` : "Incidents"}</Link>}
          {muted.length > 0 && <Link className="more" to="/checks" title={`${num(muted.length)} in maintenance or snoozed, not counted: ${muted.map((m) => m.key).join(", ")}`}>{num(muted.length)} muted</Link>}
          {acked > 0 && <button type="button" className="tog" aria-pressed={unacked} onClick={() => setUnacked(!unacked)} title="Leave out problems someone acknowledged">Unacknowledged<small>{num(allRows.length - acked)}</small></button>}
        </span>
      </div>
      {label?.How && rows.length > 0 && <p className="note hm-how">{label.How}</p>}
      {rows.length === 0 ? (pending ? <LoadingRows what="open problems" rows={TOP_ROWS} /> : <div className="empty">{noMetrics ? `No topology problems. Latency is unknown: ${apiDown(noMetrics) ? "SANset's API is not answering" : "metrics are not reachable"}.` : unacked ? "Every open problem is acknowledged." : noLat ? "No open problems in the topology. Latency is not read: no Aria, array or switch is configured." : <AllClear />}</div>) : (
        <>
          <div className="hm-list" tabIndex={0} aria-label="Open problems, worst first">
            <ul className="hm-rows hm-dense hm-short">{shown.map((p) => <ProbRow key={p.key} p={p} canTriage={canTriage} />)}</ul>
          </div>
        </>
      )}
    </section>
  );
}

/** Needs you now with nothing in it: a small sun on the horizon (the logo's shape) and one calm line. */
function AllClear() {
  return (
    <span className="hm-clear">
      <svg width="44" height="28" viewBox="0 0 44 28" aria-hidden="true">
        <path className="hm-clear-sun" d="M10 22a12 12 0 0 1 24 0z" />
        <path className="hm-clear-ray" d="M22 3v3M9.5 8.5l2 2M34.5 8.5l-2 2M4 16h3M37 16h3" />
        <path className="hm-clear-line" d="M2 22.5h40M9 26h26" />
      </svg>
      <span><b>All clear.</b> Nothing is off normal right now.</span>
    </span>
  );
}

type Tone = "crit" | "warn" | "ok" | "none";
// [number, label, tone of the number, what the words mean]. A number is red or amber only when it is not zero.
type Fig = [ReactNode, string, Tone?, string?];
/** One layer of the SAN: a status dot, two or three numbers, one link (the whole card). The size of the layer
 * (sub) sits in the card's header, muted, so the strip stays short enough to sit above the fold at 1280 x 720. */
function LayerCard({ title, to, figs, sub, pending, unmeasured }: { title: string; to: string; figs: (Fig | false)[]; sub?: string; pending?: boolean; unmeasured?: boolean }) {
  const fs = figs.filter((f): f is Fig => !!f);
  // unmeasured: no numbers in yet (first minutes after a start): grey, never green.
  const st: Tone = layerTone(fs, !!pending, !!unmeasured);
  return (
    <Link to={to} className={`hm-layer ${st}`} title={[sub, ...fs.filter((f) => f[3]).map((f) => `${f[1]}: ${f[3]}`)].filter(Boolean).join("\n") || undefined}>
      <span className="hm-layer-h"><StatusMark s={st} /><b>{title}</b><span className="hm-go" aria-hidden="true">›</span></span>
      <span className="hm-figs">
        {pending ? <><span className="skel" style={{ width: "70%" }} /><span className="skel" style={{ width: "50%" }} /></> : !fs.length ? <span className="hm-fig">{sub}</span> : fs.map(([n, l, t, tip], i) => (
          <span key={i} className={`hm-fig${t === "crit" || t === "warn" ? ` is-${t}` : ""}`}><b>{n}</b> {tip ? <span className="hm-term">{l}</span> : l}</span>
        ))}
      </span>
      {sub && (fs.length > 0 || pending) && <span className="hm-layer-s">{sub}</span>}
      <span className="sr-only">{st === "crit" ? "Needs attention" : st === "warn" ? "Worth a look" : st === "ok" ? "Normal" : pending ? "Loading" : ""}</span>
    </Link>
  );
}
const tone = (n: number | undefined, t: Tone): Tone => (n ? t : "none");

export function Home() {
  const q = useQuery({ queryKey: ["summary"], queryFn: ({ signal }) => api<Summary>("/api/summary", signal) });
  // The open problems: the same parts and count as the header pill and the brief (components/openProblems.ts).
  const op = useOpenProblems(q.data?.Present);
  const { est, src, exp, incs } = op;
  const ins = useQuery({ queryKey: ["insights"], queryFn: ({ signal }) => api<Insights>("/api/insights", signal), retry: false, refetchInterval: 120_000 });
  const chg = useQuery({ queryKey: ["changes", "home"], queryFn: ({ signal }) => api<ChangePage>("/api/changes?since=24h&limit=6", signal), retry: false, refetchInterval: 300_000 });
  // The same 90-day trend as the Capacity page (its default), the report, the brief and the Grafana runway,
  // so a pool's "days" here is the number its link opens.
  const cap = useQuery({ queryKey: ["capacity", "90d"], queryFn: ({ signal }) => api<Capacity>("/api/capacity?window=90d", signal), retry: false });
  const tri = useQuery({ queryKey: ["triage"], queryFn: ({ signal }) => api<TriageResp>("/api/triage", signal), retry: false });
  // Layer cards: the same cached answers the Fabric, Optics and OpenShift pages use, only for kinds the site has.
  const P = q.data?.Present;
  // Counts only (maps=0): the port maps are most of the answer and Home draws none of them.
  const fh = useQuery({ queryKey: ["fabrichealth", "counts"], queryFn: ({ signal }) => api<FabricHealth>("/api/fabric/health?maps=0", signal), refetchInterval: 60_000, retry: false, enabled: !!P?.MDS });
  const opt = useQuery({ queryKey: ["optics"], queryFn: ({ signal }) => api<OpticsResp>("/api/fabric/optics", signal), refetchInterval: 300_000, retry: false, enabled: !!P?.MDS });
  const ocp = useQuery({ queryKey: ["ocp"], queryFn: ({ signal }) => api<OCPSummary>("/api/ocp", signal), retry: false, enabled: !!P?.OpenShift });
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
  const parts = op.parts;
  // Which rows there are, their folding and the counts come from the server (internal/api/counts.go).
  const cn = op.counts.data?.Counts ?? {};
  const srvRows = new Map((parts.open?.Rows ?? []).map((r) => [r.Key, r]));
  for (const c of [...parts.causes, ...parts.muted]) {
    const vms = Math.max(c.VMsOn ?? 0, c.Count);
    const n = c.Objects ?? 1;
    const worst = c.Members?.[0];
    const lat = c.Now != null ? `${ms(c.Now)}${c.Normal ? `, ${ratio(c.Now / c.Normal)} normal` : ""}` : "";
    let title: ReactNode, sub: ReactNode, to: string;
    switch (c.Kind) {
      case "director":
        title = <b>{arrayLabel(c.Array)}: FE directors {Math.round(c.Busy ?? 0)}% busy</b>;
        sub = `${n} slow group${n === 1 ? "" : "s"} on ${(c.Items ?? []).slice(0, 3).join(", ")}`;
        to = c.Items?.length === 1 ? objectHref("director", { array: c.Array, director: c.Items[0] }) : objectHref("array", { name: c.Array, platform: "powermax", tab: "frontend" });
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
        to = objectHref("pool", { system: c.Array, pool: c.Group }) || `/heatmap?platform=powerflex&array=${enc(c.Array)}`;
        break;
      case "aggr": {
        // One slow volume is that volume's problem (QoS limit, its own load), not the aggregate's: name and open it.
        const lone = naLoneVolume(c);
        title = lone ? <b>NetApp {c.Array}, volume {lone.volume}</b> : <b>NetApp {c.Array}{c.Group ? `, ${n > 1 ? `${n} slow volumes on ` : ""}${c.Group}` : ""}</b>;
        sub = lone ? `aggregate ${c.Group || "not known"}, ${lat}` : `${n} volume${n === 1 ? "" : "s"} slow, ${lat}`;
        to = lone ? objLink("netapp-volume", { cluster: c.Array, svm: lone.svm, volume: lone.volume })
          : c.Group ? objLink("netapp-aggr", { cluster: c.Array, aggr: c.Group }) : arrayHref(c.Array, "groups", "ontap");
        break;
      }
      case "fabric":
        title = <b>{c.Group === "slow-drain" ? "Slow drain" : "Host links near line rate"} on {n} switch port{n === 1 ? "" : "s"}</b>;
        sub = `${num(c.Hosts ?? 0)} host${c.Hosts === 1 ? "" : "s"} behind them`;
        to = "/congestion";
        break;
      case "fi": // a UCS fabric interconnect: uplinks down, busy, errors or a fault
        title = <b>UCS FI-{c.Group} of {c.Array}: {c.Items?.[0] ?? "uplinks"}</b>;
        sub = `${num(c.Hosts ?? 0)} host${c.Hosts === 1 ? "" : "s"} behind it`;
        to = fiLink(c.Array, c.Group);
        break;
      default:
        title = <b>{c.Group}, {arrayLabel(c.Array)}</b>;
        sub = lat;
        to = objectHref("sg", { array: c.Array, sg: c.Group }) || objectHref("array", { name: c.Array, platform: "powermax" });
    }
    const late = c.Kind === "director" || c.Kind === "writepend" || c.Kind === "srdf" || c.Kind === "array" || c.Kind === "group" ? arrAsOf(c.Array) : "";
    if (late) sub = <>{sub} · <span className="warn">{late}, Unisphere late</span></>;
    (c.Triage?.Snoozed || c.Triage?.Maint ? muted : rows).push({
      // No vCenter: no "0 VMs" (not known, not zero).
      key: c.Key, grp: srvRows.get(c.Key)?.Group || undefined, grpName: c.Kind === "group" ? c.Group : c.Kind === "pool" || c.Kind === "aggr" ? `${c.Array}${c.Group ? ` ${c.Group}` : ""}` : arrayLabel(c.Array), s: causeSev(c, e!), count: vms, tri: c.Triage, triKey: `cause:${c.Key}`, right: vmw ? `${num(vms)} VM${vms === 1 ? "" : "s"}` : "", title, sub,
      tip: vmw ? `${num(c.VMsOn ?? 0)} VMs on it${allUnknown ? "" : `, ${num(c.Count)} slow now`}` : "No vCenter configured, so the VMs on it are not known",
      // With slow VMs, the row opens the slow-VM list cut to this cause; else the page that shows it.
      to: c.Count > 0 && !allUnknown ? `/vms?slow=1&cause=${enc(c.Key)}` : to,
      detail: c.Kind !== "group" && (c.Members?.length ?? 0) > 1 ? c.Members!.map((m) => <span key={m} className="chip">{m}</span>) : undefined,
    });
  }
  const hostSide = [...parts.hostSide].sort((a, b) => b.Count - a.Count);
  if (hostSide.length || (e?.HostSideHosts ?? 0) > 0) {
    // On a bad day the server sends only the biggest causes; it counts them all.
    const vms = e?.HostSideVMs ?? hostSide.reduce((n, c) => n + c.Count, 0);
    const hosts = e?.HostSideHosts ?? hostSide.length;
    rows.push({
      key: "host-side", s: "warn", count: vms, right: `${num(vms)} VMs`,
      title: <b>Host side on {num(hosts)} host{hosts > 1 ? "s" : ""}</b>, sub: `VMs slow, storage normal${vmsNote ? `, ${vmsNote}` : ""}`,
      to: "/vms?slow=1",
      detail: hostSide.length === 0 ? undefined : hostSide.map((c) => {
        const vc = (c.VMs ?? [])[0]?.split("/")[0];
        const label = <>{c.Host} <small>{num(c.Count)}</small></>;
        return vc ? <Link key={c.Key} className="chip" to={`/hosts/${enc(vc)}/${enc(c.Host)}`}>{label}</Link> : <span key={c.Key} className="chip">{label}</span>;
      }),
    });
  }
  const add = (p: Prob) => { rows.push(p); };
  if (parts.unlisted > 0) add({ key: "unlisted", s: "warn", title: <>{num(parts.unlisted)} smaller slow spot{parts.unlisted > 1 ? "s" : ""}</>, sub: "not listed here, smallest first", to: "/luns?slow=1" });
  if (iss.hba_not_logged_in) add({ key: "hba-login", s: "crit", title: <>{num(iss.hba_not_logged_in)} HBA{iss.hba_not_logged_in > 1 ? "s" : ""} not logged in to any switch</>, to: "/checks?open=hba_not_logged_in" });
  if (iss.single_fabric) add({ key: "single", s: "warn", count: iss.single_fabric, right: `${num(iss.single_fabric)} VMs`, title: <>Storage on one fabric only</>, to: "/vms?problems=1" });
  if (iss.hba_not_zoned) add({ key: "hba-zone", s: "warn", title: <>{num(iss.hba_not_zoned)} HBA{iss.hba_not_zoned > 1 ? "s" : ""} logged in but in no active zone</>, to: "/fabric" });
  for (const x of parts.sources) {
    add({ key: `src-${x.Name}`, pin: true, s: x.Status === "failing" ? "crit" : "warn", title: <>Source {srcName(x.Name)} is {srcState(x)}{x.Status === "partial" && x.Why ? <>: {x.Why}</> : null}</>,
      // Age in the app's own words ("21 min"), not the collector's "21m"; the raw reason stays in the tooltip.
      tip: [x.Why, x.Hint && `Check: ${x.Hint}`].filter(Boolean).join(". ") || undefined, sub: `${x.Why ? `${x.Why[0].toUpperCase()}${x.Why.slice(1)}. ` : ""}${x.LastSuccess ? `last data ${ageText(Math.max(0, Date.now() / 1000 - x.LastSuccess))} ago` : "no data yet"}${feeds[x.Type] && feedsMayBeOld(x) ? `. Old or missing: ${feeds[x.Type]}` : ""}`, to: `/sources?open=${enc(x.Type)}` });
  }
  // Certificates, licences and contracts ending within 30 days (docs/expiry.md).
  for (const x of parts.expiries) {
    add({
      key: `exp-${x.Kind}-${x.Name}`, s: x.Level === "crit" ? "crit" : "warn", to: "/sources#expiries",
      title: <>{x.Kind === "certificate" ? `Certificate of ${srcName(x.Name)}` : x.Name} {x.DaysLeft < 0 ? "has ended" : `ends in ${num(x.DaysLeft)} day${x.DaysLeft === 1 ? "" : "s"}`}</>,
      sub: new Date(x.Ends).toLocaleDateString(), tip: x.Note,
    });
  }
  // Criticals the health scores hold beyond slow storage: replication, switch health, full pools, failed parts.
  for (const x of parts.crit) {
    add({
      key: `crit-${x.Rule}-${x.Title}`, s: "crit", title: <b>{x.Title}</b>, to: x.Link || "/health",
      sub: x.Count === 1 ? x.Detail : undefined, right: x.Count > 1 ? `${num(x.Count)} systems` : undefined,
      detail: x.Count > 1 ? (x.Objects ?? []).map((o) => <span key={o} className="chip">{o}</span>) : undefined,
    });
  }
  // Open incidents join the same list. One built only from root causes is already a row above: the row links to it.
  const causeEl = (c: (typeof causes)[number]): string =>
    c.Kind === "host" ? c.Key : c.Kind === "group" ? `sg:${c.Array}/${c.Group}` : c.Kind === "pool" ? `pfpool:${c.Array}/${c.Group}`
      : c.Kind === "aggr" ? (c.Group ? `aggr:${c.Array}/${c.Group}` : `ontap:${c.Array}`) : c.Kind === "fabric" || c.Kind === "fi" ? "" : `array:${c.Array}`;
  const byEl = new Map(causes.map((c) => [causeEl(c), c.Kind === "host" ? "host-side" : c.Key]));
  for (const r of (incs?.Incidents ?? []).filter((r) => r.Open)) {
    const rowKey = byEl.get(r.Element);
    const row = rowKey ? rows.find((x) => x.key === rowKey) : undefined;
    if (row && !row.inc) row.inc = r.ID;
  }
  for (const r of parts.incidents) {
    const [kind, name] = elemName(r.Element);
    const title = serialsShort(r.Title);
    add({
      key: `inc-${r.ID}`, s: r.Severity === "crit" ? "crit" : "warn", title: <b>{title}</b>, to: `/incidents/${enc(r.ID)}`, count: r.VMs || undefined,
      sub: <>{!title.includes(name.split(" on ")[0]) && `${kind} ${name} · `}incident since {fmtWhen(r.Start)}</>, right: r.VMs ? `${num(r.VMs)} VMs` : undefined,
      tip: `Incident ${r.ID}: ${r.Signals} signal${r.Signals === 1 ? "" : "s"} that started together`,
    });
  }
  // A row the server counts but this page has no detail for (an incident older than the 24 h list, a cause past
  // the estate's cut): drawn plainly from the server's own line, so the list always has every counted row.
  const drawnRows = new Set(rows.map((r) => r.key));
  for (const r of parts.open?.Rows ?? []) {
    if (drawnRows.has(r.Key)) continue;
    add({ key: r.Key, s: r.Sev, title: <b>{r.Title}</b>, to: r.Link, count: r.VMs || undefined, right: r.VMs ? `${num(r.VMs)} VMs` : undefined, grp: r.Group || undefined, grpName: r.Title });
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
  const offTotal = Math.max(off.length, outside ? ins.data!.OutsideTotal! : (ins.data?.OffNormalTotal ?? 0) - (offAll.length - off.length));

  const risks = Object.entries(iss).filter(([kind]) => !asProblem.includes(kind) && !infoIssues.includes(kind)).sort((a, b) => b[1] - a[1]);
  // Space and risks sit side by side: show as many pools as risk rows (3 to 5) so neither panel has a hole.
  // Full pools first, whatever their growth (a pool at 100% does not grow); then the ones growing toward full.
  const usedOf = (p: { Used: number; Total: number }) => (p.Total > 0 ? p.Used / p.Total : 0);
  const fullPools = [...(cap.data?.Pools ?? [])].filter((p) => usedOf(p) >= POOL_FULL).sort((a, b) => usedOf(b) - usedOf(a));
  const growing = [...(cap.data?.Pools ?? [])].filter((p) => p.DaysLeft != null && usedOf(p) < POOL_FULL).sort((a, b) => a.DaysLeft! - b.DaysLeft!);
  // No trend yet (pools under 7 days old, a fresh install): the fullest pools, so
  // "which runs out first" still has an answer, not "none filling up".
  const noTrend = growing.length === 0 && (cap.data?.Pools ?? []).some((p) => p.New && !p.Stale);
  const fullest = noTrend ? [...(cap.data?.Pools ?? [])].filter((p) => p.Total > 0 && usedOf(p) < POOL_FULL).sort((a, b) => usedOf(b) - usedOf(a)) : [];
  const pools = [...fullPools, ...growing, ...fullest].slice(0, Math.max(Math.min(5, Math.max(3, risks.length)), Math.min(fullPools.length, 8)));

  // The verdict: criticals need you now; warnings are worth a look.
  const nCrit = rows.filter((r) => r.s === "crit").length, nWarn = rows.length - nCrit;
  const lateSrc = (src.data?.Sources ?? []).filter((x) => x.Status === "late" || x.Status === "failing");
  // Never pulled yet (first start, or no pull metrics in the store): not "on time".
  const unread = (src.data?.Sources ?? []).filter((x) => x.Status === "unknown");
  // Numbers flow but a part is missing (a switch's flows, zones): not "on time" either.
  const partialSrc = (src.data?.Sources ?? []).filter((x) => x.Status === "partial");
  // Only kuparashit (or UCS, OpenShift): nothing measures latency, so no green "All normal".
  const noLat = noLatency(pr);
  // First minutes after a start: array platforms with no latency yet. Storage is not green until they are in.
  const notIn = arr ? arraysNotInText(e) : "";
  const verdict: [Tone, string] = rows.length === 0 && est.isPending ? ["none", "Checking the estate…"]
    // The label says what is counted: "15 issues need you (82 problems in them)" (counts.go, docs/counts.md).
    : nCrit ? ["crit", cn.open_problems?.Label ?? `${num(rows.length)} open problems`]
    : nWarn ? ["warn", `Nothing urgent: ${(cn.open_problems?.Label ?? `${num(rows.length)} open problems`).replace(/ needs? you/, " to look at")}`]
    : est.error ? ["warn", "No problems found, latency unknown"]
    : notIn ? ["none", `No problems found, ${notIn} metrics not in yet`]
    : !noLat ? ["ok", "All normal"] : ["none", "No problems found, no latency source"];
  // Pulled on time but not stored (vmagent or the external database refuses the writes): never "on time".
  const fresh = src.data?.WriteProblem ? <Link to="/sources" className="warn" title={src.data.WriteProblem}>pulled numbers are not being stored: see Sources</Link>
    : lateSrc.length ? <span className="warn">{num(lateSrc.length)} source{lateSrc.length > 1 ? "s" : ""} {lateSrc.some((x) => x.Status === "failing") ? "late or failing" : "late"}</span>
    // A source with no pull recorded (first minutes, or no vmagent scraping the collector) is not "on time".
    : unread.length ? <Link to="/sources" title="No pull recorded yet: see Sources">{num(unread.length)} source{unread.length > 1 ? "s" : ""} not reported yet</Link>
    : partialSrc.length ? <Link to="/sources" title="Data flows but a part is missing: see Sources">{num(partialSrc.length)} source{partialSrc.length > 1 ? "s" : ""} partial</Link>
    : src.data ? "every source on time" : "";

  // Layer cards: one per part of the SAN the site has.
  const hostSideN = e?.HostSideHosts ?? causes.filter((c) => c.Kind === "host").length;
  const storageCauses = causes.filter((c) => c.Kind !== "host" && c.Kind !== "fabric" && c.Kind !== "fi");
  const storageCrit = storageCauses.some((c) => causeSev(c, e!) === "crit");
  const fhd = fh.data;
  const lookN = fhd ? (fhd.ProblemCounts ? Object.entries(fhd.ProblemCounts).reduce((n, [st, k]) => (st === "ok" || st === "unused" ? n : n + k), 0) : fhd.ProblemsTotal ?? 0) : 0;
  const drainN = fhd?.ProblemCounts?.drain ?? 0;
  const switches = (fhd?.Sides ?? []).reduce((n, x) => n + x.Switches.length, 0);
  const soonest = growing[0];
  const oc = ocp.data?.Clusters ?? [];
  const ocT = oc.reduce((a, c) => ({ pvs: a.pvs + c.PVs, unbound: a.unbound + c.Unbound, unlinked: a.unlinked + c.Unlinked }), { pvs: 0, unbound: 0, unlinked: 0 });
  const ariaOK = has(pr, ["Aria"]);
  // The metrics store does not answer (the API does): latency and pool space are unknown, not 0 and green.
  const latDown = est.isError && !apiDown(est.error);
  const capDown = capacityUnread(cap.data, cap.isError && !apiDown(cap.error));
  const layers: ReactNode[] = [
    vmw && <LayerCard key="vms" title="Hosts and VMs" to={e?.SlowTotal && !allUnknown ? "/vms?slow=1" : "/vms"} pending={est.isPending && ariaOK} unmeasured={latDown}
      figs={[
        // Latency not readable (VictoriaMetrics down): unknown, never "0 VMs slow".
        ariaOK && (latDown ? ["?", "VMs slow: latency not readable", "none", notReached(est.error)] : allUnknown ? ["?", "VMs slow: no VM latency from Aria", "warn"] : [slowCount(e), vmsNote && !vcs ? `VMs slow as of ${asOf}` : "VMs slow", tone(e?.SlowTotal, "crit")]),
        ariaOK && !latDown && !allUnknown && [num(hostSideN), "slow hosts", tone(hostSideN, "warn"), "hosts whose VMs are slow while their storage is normal (host side)"],
        has(pr, ["MDS"]) && [num(iss.single_fabric ?? 0), "VMs on one fabric", tone(iss.single_fabric, "warn"), "VMs whose storage paths all go through fabric A or all through B: one switch failure cuts them off"],
      ]}
      sub={`${num(s.VMs)} VMs · ${num(s.Hosts)} hosts`} />,
    // No switch read yet (first minutes after a start): "0 ports to look at" is not a green answer.
    has(pr, ["MDS"]) && <LayerCard key="fabric" title="Fabric" to="/fabric" pending={fh.isPending} unmeasured={!!fhd && switches === 0}
      figs={[
        [num(lookN), drainN ? `port${lookN === 1 ? "" : "s"}, ${num(drainN)} slow drain` : `port${lookN === 1 ? "" : "s"} to look at`, tone(lookN, drainN ? "crit" : "warn"), drainN ? "slow drain: a device that reads its frames too slowly and holds up the switch's buffers for everyone" : undefined],
        [num(iss.hba_not_logged_in ?? 0), "HBAs not logged in", tone(iss.hba_not_logged_in, "crit"), "host fibre channel cards that no switch sees: that path is down"],
        // Failing, weak and dropping: the same count as the Fabric, Optics and switch pages.
        !!opt.data && [num(opt.data.Bad + opt.data.Weak + opt.data.Dropping), `optic${opt.data.Bad + opt.data.Weak + opt.data.Dropping === 1 ? "" : "s"} to look at`, tone(opt.data.Bad + opt.data.Weak + opt.data.Dropping, opt.data.Bad ? "crit" : "warn"), "switch optics (SFPs) with low or falling light: a dirty fibre or a failing SFP"],
      ]}
      sub={fhd ? `${num(switches)} switches · ${num(fhd.PortsSeen)} ports` : fh.isError ? "Fabric health not read" : ""} />,
    arr && <LayerCard key="storage" title="Storage" to="/arrays" pending={est.isPending} unmeasured={!!notIn || latDown}
      figs={latDown ? [["?", "array latency not readable", "none", notReached(est.error)]] : e?.ArraysUnread ? [["–", "array metrics not in yet", "none", "no array latency has come in yet: the first Unisphere, Harvest or PowerFlex pull lands within minutes of a start"]] : [
        // One name fits the card; more are counted, named in the tooltip.
        !!notIn && ["–", (e?.ArraysNotIn ?? []).length > 1 ? `${e!.ArraysNotIn!.length} array kinds not in yet` : `${notIn} not in yet`, "none", `no latency from ${notIn} yet: the first pull lands within minutes of a start, and until then it is not counted below`],
        busyArrays ? [num(busyArrays), `of ${num(arrays.length)} arrays FE busy`, "crit", "FE: the front end, the array's host-facing ports and directors. Busy: nearly saturated, so every LUN behind it waits"] : slowArrays ? [num(slowArrays), `of ${num(arrays.length)} arrays slow`, storageCrit ? "crit" : "warn", "arrays with at least one storage group slower than the slow rule"] : [num(storageCauses.length), `slow spot${storageCauses.length === 1 ? "" : "s"}`, tone(storageCauses.length, storageCrit ? "crit" : "warn")],
        // One count (counts.go off_normal); its label (how many the open problems hold) is the tooltip, and the pane beside says it.
        !!cn.off_normal?.Known && [num(cn.off_normal.N), "slower than normal", tone(cn.off_normal.N, "warn"), `${cn.off_normal.Label}. ${cn.off_normal.What}`],
      ]}
      sub={`${arrays.length ? `${num(arrays.length)} PowerMax · ` : ""}${num(s.LUNs)} LUNs`} />,
    arr && <LayerCard key="cap" title="Capacity" to="/capacity" pending={cap.isPending} unmeasured={capDown}
      figs={capDown ? [["?", cap.data?.Errors?.length || cap.isError ? "pool space not readable" : "pool space not in yet", "none", foldNotes(cap.data?.Errors).text || (cap.isError ? notReached(cap.error) : "no pool numbers in VictoriaMetrics yet: the first array pulls land within minutes of a start")]] : [
        [num(fullPools.length), `pool${fullPools.length === 1 ? "" : "s"} full`, tone(fullPools.length, "crit")],
        soonest ? [`${Math.round(soonest.DaysLeft!)} d`, "to next full pool", soonest.DaysLeft! < 90 ? "crit" : "none"]
          // Pools with under 7 days of history have no trend: not "none filling up" (a fresh install, every pool).
          : (cap.data?.Pools ?? []).some((p) => p.New) ? ["–", "no trend yet", "none", "pools with under 7 days of history have no forecast yet"] : ["–", "none filling up"],
      ]}
      sub={capDown ? (cap.data?.Errors?.length || cap.isError ? "Metrics are not reachable" : "No pool read yet") : cap.data ? `${num(cap.data.Pools.length)} pools` : ""} />,
    has(pr, ["OpenShift"]) && <LayerCard key="ocp" title="OpenShift" to="/ocp" pending={ocp.isPending}
      figs={[
        oc.length > 0 && [num(ocT.unbound), "released PVs", tone(ocT.unbound, "warn"), "volumes whose claim was deleted but which still hold storage"],
        oc.length > 0 && [num(ocT.unlinked), "not on an array", tone(ocT.unlinked, "warn"), "volumes SANset cannot match to an array LUN or volume"],
      ]}
      sub={oc.length ? `${num(ocT.pvs)} PVs · ${num(oc.length)} cluster${oc.length === 1 ? "" : "s"}` : "No cluster read yet"} />,
  ].filter(Boolean);

  // The panels; the layout at the end places them.
  const band = (
    <section className={`hm-band ${verdict[0]}`} aria-labelledby="h-home">
      <div className="hm-band-top">
        <h1 id="h-home"><span className="sr-only">Home: </span><StatusMark s={verdict[0]} size={17} />{rows.length ? <a href="#problems" onClick={(ev) => { ev.preventDefault(); document.getElementById("problems-panel")?.scrollIntoView({ block: "start", behavior: smooth() }); }}>{verdict[1]}</a> : verdict[1]}</h1>
        <span className="hm-fresh note">{e?.At && !noLat ? `Latency as of ${fmtTime(e.At)}` : ""}{e?.At && !noLat && fresh ? " · " : ""}{fresh}</span>
      </div>
      <RolloutAlert ready={!q.isPending && !est.isPending} />
      <MorningBrief open={est.isPending ? undefined : rows.length} />
    </section>
  );
  // Shortcuts to the common questions: a quiet line at the foot of the page, out of the verdict's way.
  const shortcuts = (
    <nav className="hm-tasks" aria-label="Common tasks">
      <span className="note">Quick answers:</span>
      {tasks.filter(([to]) => has(pr, pageFor(to.split("?")[0])?.needs)).map(([to, t, d]) => <Link key={to} to={to} title={d}>{t}</Link>)}
      <span className="note hm-kbd">Press <kbd>/</kbd> anywhere to search</span>
    </nav>
  );
  const slowEmpty = !arr ? undefined : e?.ArraysUnread && !offAll.length ? "Array metrics not in yet" : !ins.data ? (ins.isPending ? undefined : notReached(ins.error)) : off.length === 0 ? (cn.off_normal?.N ? "All in the problems" : "All near normal") : undefined;
  const slowPane = (top: number) => arr && (
    <Pane id="h-off" title="Also slower than normal" emptyTip={offAll.length ? `${cn.off_normal?.Label ?? "Only the open problems are slower than normal"}: none outside them` : e?.ArraysUnread ? "No array latency has come in yet" : "Every storage group and volume is near its normal"} note={ins.data?.Seasonal ? "Write vs normal for this hour" : "Write vs 4-week normal"} empty={slowEmpty}
      foot={offTotal > top && <Link className="more" to={`/ask?q=${enc("What is off normal right now?")}`}>{num(offTotal - top)} more</Link>}>
      {!ins.data ? <LoadingRows what="off normal" rows={top} /> : (
        <ul className="hm-rows">
          {off.slice(0, top).map((o) => (
            <li key={o.Kind + o.System + o.ID} className="hm-one">
              {/* Same rule as everywhere else: red only past the slow line, not on ratio alone. */}
              <Sev s={latState(o.NowMs, o.NormalMs, e?.SlowMs, e?.SlowRatio) === "crit" ? "crit" : "warn"} compact />
              <span className="hm-pt" title={`${o.ID}, ${o.Kind === "sg" ? arrayLabel(o.System) : o.System}: write ${ms(o.NowMs)}, ${o.NoNormal ? "normal not known yet" : `normal ${ms(o.NormalMs)}`}`}>
                {o.Kind === "sg" ? <Link to={objectHref("sg", { array: o.System, sg: o.ID })}><b>{o.ID}</b></Link>
                  : o.Kind === "pflex" ? <Link to={objectHref("pfvol", { system: o.System, volume: o.ID })}><b>{o.ID}</b></Link>
                  : o.Kind === "ontap" ? <Link to={unitHref("ontap", o.System, o.ID)}><b>{o.ID}</b></Link>
                  : heatPlatform[o.Kind] ? <Link to={`/heatmap?platform=${heatPlatform[o.Kind]}&array=${enc(o.System)}`}><b>{o.ID}</b></Link> : <b>{o.ID}</b>}
                <span className="note"> {o.Kind === "sg" ? arrayLabel(o.System) : o.System}</span>
              </span>
              <span className="hm-r" title={o.Seasonal ? `Normal for this hour of the week ${ms(o.NormalMs)}, band up to ${ms(o.BandMs ?? 0)}, score ${o.Score}` : o.Learning ? "Learning: not enough history for an hour-of-week normal yet, so judged by the 4-week median" : undefined}>
                {ms(o.NowMs)}{o.NoNormal ? <span className="note">, no normal yet</span> : <>, <b>{ratio(o.Ratio)}</b></>}{o.Learning && !o.NoNormal && <span className="note"> learning</span>}</span>
            </li>
          ))}
        </ul>
      )}
    </Pane>
  );
  const chgEmpty = !chg.data ? (chg.isPending ? undefined : "Change history not available") : !chg.data.Rows?.length ? (historyStart(chg.data.From, 864e5) ? `Nothing changed since ${fmtDateTime(chg.data.From)}, when change history starts` : "Nothing changed in the last 24 hours") : undefined;
  const chgPane = (
    <Pane id="h-chg" title="Changed in the last 24 h" count={chg.data ? num(chg.data.Total) : undefined} empty={chgEmpty}
      foot={chg.data && <Link className="more" to="/history?since=24h">{chg.data.Total > 1 ? `All ${num(chg.data.Total)} changes` : "What changed"}</Link>}>
      {!chg.data ? <LoadingRows what="changes" rows={6} /> : <div className="scroll"><ChangeList rows={chg.data.Rows ?? []} compact /></div>}
    </Pane>
  );
  const arrEmpty = e && !e.Arrays?.length ? "No array metrics yet" : !e && !est.isPending ? `${apiDown(est.error) ? "SANset's API is not answering" : "Metrics are not reachable"}, so array health is unknown` : undefined;
  const arraysPane = arr && (
    <Pane id="h-arrays" title="Arrays, busiest first" note="FE busy: front end nearly full · ×N: worst group vs its normal, shown only past the slow line" empty={arrEmpty}>
      {e ? <Treemap e={e} /> : <TileSkeleton />}
    </Pane>
  );
  const spacePane = (top: number) => arr && (
    <Pane id="h-space" title="Running out of space" note={noTrend ? "Fullest first: no trend yet" : "Full now, then 90-day trend"} empty={!cap.isPending && pools.length === 0 ? "No pool is full or filling up" : undefined}
      foot={cap.data && <Link className="more" to="/capacity">All {num(cap.data.Pools.length)} pools</Link>}>
      {pools.length === 0 ? <LoadingRows what="pools" rows={3} /> : (
        <ul className="hm-rows">
          {pools.slice(0, top).map((p) => (
            <li key={p.Platform + p.Array + p.Name}>
              <span className="hm-pt"><Link to={objectHref("array", { name: p.Array, platform: p.Platform })}>{arrayLabel(p.Array)}</Link> {poolHref(p.Platform, p.Array, p.Name) ? <Link className="note" to={poolHref(p.Platform, p.Array, p.Name)}>{p.Name}</Link> : <span className="note">{p.Name}</span>}{/* No "forecast" link while the pool has no trend yet (fresh install): there is no forecast to open. */}
                {(p.DaysLeft != null || usedOf(p) >= POOL_FULL) && <>{" "}<Link className="note" to={`/capacity?pool=${enc(`${p.Platform}/${p.Array}/${p.Name}`)}`} title="Its forecast on the Capacity page">forecast</Link></>}</span>
              {usedOf(p) >= POOL_FULL ? <b className="hm-r crit">{Math.round(usedOf(p) * 100)}% used</b>
                : p.DaysLeft == null ? <b className="hm-r" title="Under 7 days of history: no forecast yet">{Math.round(usedOf(p) * 100)}% used</b>
                : <b className={`hm-r${p.DaysLeft! < 90 ? " crit" : ""}`}>{Math.round(p.DaysLeft!)} days</b>}
            </li>
          ))}
        </ul>
      )}
    </Pane>
  );
  const nNote = exp.data?.Note ?? 0;
  const riskPane = (top: number) => (
    <Pane id="h-risk" title="Inventory risks" count={risks.length + (nNote > 0 ? 1 : 0) || undefined} empty={risks.length === 0 && !nNote ? "None found" : undefined}
      foot={<Link className="more" to="/reclaim">{risks.length + (nNote > 0 ? 1 : 0) > top ? `All ${risks.length + (nNote > 0 ? 1 : 0)} risks` : "Reclaim and risks"}</Link>}>
      <ul className="hm-rows">
        {nNote > 0 && <li><span className="hm-pt"><Link to="/sources#expiries">Certificates or contracts ending within {exp.data!.NoteDays} days</Link></span><b className="hm-r">{num(nNote)}</b></li>}
        {risks.slice(0, nNote > 0 ? top - 1 : top).map(([kind, n]) => <li key={kind}><span className="hm-pt"><Link to={riskLink[kind] ?? "/reclaim"}>{riskText[kind] ?? kind}</Link></span><b className="hm-r">{num(n)}</b></li>)}
      </ul>
    </Pane>
  );
  const peers = has(pr, ["VMware", "PowerMax", "PowerFlex", "MDS"]) && <PeerOutliers top={4} />;
  const notes = e && causes.length > 0 && <TeamNotes title="Team notes on today's problems" q={notesQuery(
    [...causes].sort((a, b) => Number(causeSev(b, e) === "crit") - Number(causeSev(a, e) === "crit")).slice(0, 2)
      .flatMap((c) => [...causeName(c), c.Group, c.Array, c.Host, causeWords[c.Kind]]), 300)} />;
  const lists = <><AIOnDuty /><MyLists pr={pr} /></>;

  // Verdict, then one card per layer (the summary, visible without scrolling), then what needs you beside a rail of
  // short lists (the rail sets the row's height), then changes and arrays, then the slower reads.
  return (
    <>
      {band}
      {layers.length > 0 && <nav className="hm-layers" aria-label="Layers" style={{ gridTemplateColumns: `repeat(${layers.length}, minmax(0, 1fr))` }}>{layers}</nav>}
      <div className="hm-top">
        <div className="hm-main">
          <Problems rows={rows} pending={op.counts.isPending} label={cn.open_problems} noMetrics={est.error} inc={incs} muted={muted} canTriage={tri.data?.can_edit ?? false} noLat={noLat} />
          {/* Balanced columns (Dec 12, Gilad: dead space under a short Needs you now): Inventory risks sits under it. */}
          {riskPane(6)}
        </div>
        <div className="hm-rail">
          {slowPane(4)}
          {spacePane(5)}
        </div>
      </div>
      {/* A side with nothing to show folds to one line and the other takes the whole row. */}
      <div className={`hm-two${chgEmpty || !arr || arrEmpty ? " one" : ""}`}>{chgPane}{arraysPane}</div>
      {peers}
      {notes}
      {lists}
      {shortcuts}
    </>
  );
}

/** A Home panel: title, a note, rows, a footer link. With nothing to show it folds to its title line and one short sentence. */
function Pane({ id, title, count, note, empty, emptyTip, foot, className, children }: { id: string; title: string; count?: ReactNode; note?: string; empty?: string; emptyTip?: string; foot?: ReactNode; className?: string; children: ReactNode }) {
  return (
    <section className={`pn hm-pn${empty ? " hm-slim" : ""}${className ? ` ${className}` : ""}`} aria-labelledby={id}>
      <div className="ph"><h2 id={id}>{title}{count != null && count !== "" && <span className="count">{count}</span>}</h2>{empty ? <span className="hm-empty" title={emptyTip ?? empty}>{empty}</span> : note && <span className="note" title={note}>{note}</span>}</div>
      {!empty && children}
      {!empty && foot && <div className="hm-foot">{foot}</div>}
    </section>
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
