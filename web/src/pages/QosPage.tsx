// QoS (internal/api/qos.go, qos_plan.go, docs/qos.md): the IOPS limit tiers
// that fit the VMs (the team's vm_io_analyze.py, on SANset's own data), the
// VMs that go above them, and every limit already set on vCenter disks and
// on the arrays, per vCenter and per storage system. Read only.
import "./storage.css";
import "./fabric.css";
import "./qos.css";
import { useState, type ReactNode } from "react";
import { Link } from "react-router-dom";
import { keepPreviousData, useQuery, useQueryClient } from "@tanstack/react-query";
import { postJSON } from "../data/client";
import { api, arrayLabel, fmtDate } from "../api";
import { fmtWhen, num, ratio } from "../format";
import { Failed, Loading, LoadingRows } from "../components/Status";
import { Purpose } from "../components/Purpose";
import { Select, type Opt } from "../components/Select";
import { Chips } from "../components/Chips";
import { SortTh } from "../components/SortTh";
import { PageTabs } from "../components/PageTabs";
import { ErrText } from "../components/ErrText";
import { useUrlState } from "../components/urlState";
import { useSite, withSite } from "../site";
import { csvName, download } from "../csv";
import { PeakHeat, TierEditor, type Points } from "./QosEditor";

type Member = { Name: string; Href?: string };
type QVM = { VC: string; Name: string };
type Row = {
  ID: string; Platform: string; System: string; Site?: string; Kind: string; Object: string; Href?: string; Policy?: string;
  Members?: Member[]; MoreMembers?: number; Shared?: boolean; Adaptive?: string; PerTB?: boolean;
  MaxIOPS?: number; MaxMBs?: number; MinIOPS?: number; IOPS: number; MBs: number; PeakIOPS: number; Use: number; PeakUse: number;
  Held: number; HeldUnit?: string; State: string; Why: string; VMs: number; VCs: string[]; TopVMs?: QVM[]; Note?: string;
};
type Check = { Tone: string; Title: string; Detail: string; Filter?: Record<string, string>; Count: number };
type VCRoll = { VC: string; Site: string; VMs: number; Behind: number; DiskLimits: number; Held: number; Near: number; HeldVMs: number; Twice: number; Limits: number; ByPlatform: Record<string, number>; DiskLimitsRead: boolean };
type SysRoll = { Platform: string; System: string; Site: string; Limits: number; Held: number; Near: number; VMs: number; Read: boolean };
type Level = { Array: string; Level: string; Groups: number; Limited: number };
type Gap = { Platform: string; What: string; Detail: string };
type Limits = {
  Rows: Row[]; Total: number; Counts: { Limits: number; Held: number; Near: number; Room: number; Idle: number; Unread: number; VMsBehind: number; VMsHeld: number; Twice: number };
  VCenters: VCRoll[]; Systems: SysRoll[]; Levels: Level[]; Checks: Check[]; Gaps: Gap[]; Platforms: string[]; Facets: Record<string, string[]>; Errors: string[];
};
type Tier = { No: number; Limit: number; VMs: number; Active: number; Idle: number; NeedMin: number; NeedMax: number; MBsMax: number; Over: number; JobsOver?: number };
type PVM = {
  VC: string; Name: string; Cluster: string; Systems: string[]; Typical: number; Max: number; Need: number; NeedMBs: number; Tier: number; Limit: number; Idle: boolean;
  DaysOver: number; Days: number; OutlierDays: number; Shift?: string; ShiftUp?: boolean; Peaks: number; Check?: string; Suggest?: number;
  VCLimit?: number; ArrayLimit?: number; ArrayLimitOn?: string; Looks: string[]; Avg?: boolean; Why: string; Href: string; Days30?: number[];
};
type Group = { Key: string; Label: string; Platform?: string; VMs: number; Idle: number; ByTier: number[]; Looks: number; SumLimits: number; SumTypical: number; Oversub: number };
type Plan = {
  Tiers: Tier[]; Manual: boolean; VMs: PVM[]; Total: number; InScope: number; Idle: number; LookCount: Record<string, number>; Dist: number[];
  ByVC: Group[]; ByCluster: Group[]; BySystem: Group[]; Facets: Record<string, string[]>; Settings: Record<string, number>; Notes: string[]; Days: number; Since: string; Errors: string[];
  HeatDays: string[]; Heat: number[][];
};

const plWord: Record<string, string> = { ontap: "NetApp", powermax: "PowerMax", powerflex: "PowerFlex", vast: "VAST", vmware: "vCenter" };
const stTag: Record<string, string> = { held: "crit", near: "warn", room: "ok", idle: "info", unread: "info" };
const stWord: Record<string, string> = { held: "holding back", near: "near the limit", room: "room", idle: "no I/O", unread: "value not read" };
const dlTitle: Record<string, string> = { tiers: "One row per tier: limit, VMs, needs", vms: "One row per VM: tier, need, peaks, routine jobs, check, level change (the script's columns, then SANset's)", exceptions: "One row per exception day: unusual peaks, routine runs over the limit, high latency" };
const lookWord: Record<string, string> = { over: "Check the tier", routine: "Routine job over the limit", shift: "Load changed", peak: "Unusual peaks", latency: "High latency", tight: "vCenter limit too low", notier: "Too big for the top tier", thin: "Few days of data" };
const sysLabel = (key: string) => {
  const [p, n] = key.split("|");
  return `${plWord[p] ?? p} ${p === "powermax" ? n : n}`;
};
const iops = (x?: number) => (x && x > 0 ? num(Math.round(x)) : "–");
const pct = (x: number) => (x < 0 ? "–" : `${Math.round(100 * x)}%`);
const STEP = 30;

export function QosPage() {
  const { site } = useSite();
  const [u, setU] = useUrlState({
    vc: "", cluster: "", sys: "", sec: "",
    tiers: 4, headroom: 1.5, days: 30, io: "", limits: "", fill: 0.8,
    look: "", tier: "", q: "", sort: "-look", off: 0, nmin: 0, nmax: 0,
    state: "", pl: "", lq: "",
  });
  const sysName = u.sys ? u.sys.split("|")[1] ?? "" : "";
  const sysPl = u.sys ? u.sys.split("|")[0] ?? "" : "";
  const scope = new URLSearchParams();
  if (u.vc) scope.set("vc", u.vc);
  if (u.cluster) scope.set("cluster", u.cluster);
  if (u.sys) scope.set("system", u.sys);
  const pq = new URLSearchParams(scope);
  pq.set("tiers", String(u.tiers));
  pq.set("headroom", String(u.headroom));
  pq.set("days", String(u.days));
  if (u.fill !== 0.8) pq.set("fill", String(u.fill));
  if (u.io) pq.set("io", u.io);
  if (u.limits) pq.set("limits", u.limits);
  pq.set("tzo", String(new Date().getTimezoneOffset())); // routine job times in local time
  const listQ = new URLSearchParams(pq);
  if (u.look) listQ.set("look", u.look);
  if (u.tier) listQ.set("tier", u.tier);
  if (u.q) listQ.set("q", u.q);
  if (u.nmax > 0) { listQ.set("nmin", String(u.nmin)); listQ.set("nmax", String(u.nmax)); }
  listQ.set("sort", u.sort.replace(/^-/, ""));
  listQ.set("desc", u.sort.startsWith("-") ? "1" : "0");
  listQ.set("offset", String(u.off));
  listQ.set("limit", "25");
  const plan = useQuery({
    queryKey: ["qos-plan", site, listQ.toString()],
    queryFn: ({ signal }) => api<Plan>(`/api/qos/plan?${listQ}`, signal),
    placeholderData: keepPreviousData, staleTime: 5 * 60_000,
  });
  const points = useQuery({
    queryKey: ["qos-points", site, pq.toString()],
    queryFn: ({ signal }) => api<Points>(`/api/qos/plan/points?${pq}`, signal),
    placeholderData: keepPreviousData, staleTime: 5 * 60_000,
  });
  const lq = new URLSearchParams();
  if (u.vc) lq.set("vc", u.vc);
  if (sysName) { lq.set("system", sysName); lq.set("platform", sysPl); }
  if (u.pl && !sysPl) lq.set("platform", u.pl);
  if (u.state) lq.set("state", u.state);
  if (u.lq) lq.set("q", u.lq);
  // Only the Limits tab lists rows (1.2 MB at 2,000); the other tabs need the counts and roll-ups.
  lq.set("limit", u.sec === "limits" ? "2000" : "1");
  const lim = useQuery({
    queryKey: ["qos-limits", site, lq.toString()],
    queryFn: ({ signal }) => api<Limits>(`/api/qos?${lq}`, signal),
    placeholderData: keepPreviousData, staleTime: 5 * 60_000, refetchInterval: 5 * 60_000,
  });
  if (plan.isPending && lim.isPending) return <Loading what="QoS limits and the tier plan (30 days of VM peaks)" />;
  if (plan.isError && lim.isError) return <Failed error={plan.error} onRetry={() => { plan.refetch(); lim.refetch(); }} />;
  const p = plan.data;
  const l = lim.data;
  const set = (kv: Partial<typeof u>) => setU({ off: 0, ...kv });
  const vcOpts: Opt[] = [{ value: "", label: "All vCenters" }, ...uniq([...(p?.Facets.vc ?? []), ...(l?.Facets.vc ?? [])]).map((v) => ({ value: v, label: v }))];
  const clOpts: Opt[] = [{ value: "", label: "All clusters" }, ...(p?.Facets.cluster ?? []).map((v) => ({ value: v, label: v }))];
  const sysOpts: Opt[] = [{ value: "", label: "All storage" }, ...uniq([...(p?.Facets.system ?? []), ...(l?.Facets.system ?? [])]).map((v) => ({ value: v, label: sysLabel(v) }))];
  const looks = p?.LookCount.any ?? 0;
  const held = l?.Counts.Held ?? 0;
  // No VM in the plan: a fresh install (no IOPS history yet) or a scope with none.
  const noHist = !!p && p.InScope === 0;
  return (
    <>
      <div className="st-head">
        <div>
          <h1>QoS<small>{p ? (noHist ? "no VM IOPS history yet" : `${p.Tiers.length} tier${p.Tiers.length === 1 ? "" : "s"} for ${num(p.InScope)} VMs`) : ""}{l ? ` · ${num(l.Counts.Limits)} limit${l.Counts.Limits === 1 ? "" : "s"} in place` : ""}</small></h1>
          <Purpose everySite />
        </div>
        <details className="fz-how qs-how">
          <summary>How this works</summary>
          <ul className="fz-expl">
            <li><b>Tier plan</b>, the same method as the team's vm_io_analyze.py: each VM's <b>day high</b> is the level it held that day (Aria's 20-second peaks, read + write; a lone spike under a minute does not set it). Its <b>need</b> is its highest normal day of the last {u.days} days + {Math.round((u.headroom - 1) * 100)}%. A day far above its usual range is left out; after a lasting change of load (×1.8 on working days, 2+ days) only the days since then count.</li>
            <li>The active VMs' needs fall into {u.tiers} natural groups on a log scale. Each tier's limit is its busiest need ÷ {u.fill}, rounded up, so no VM uses more than {Math.round(u.fill * 100)}% of its limit (the dashed line; change it with Full at). Tier 1 is at least 1,000 IOPS. Almost idle VMs (under 50 IOPS and 1 MB/s) go to tier 1.</li>
            <li><b>Exceptions</b>: unusual peaks (over 2× the usual day high and 500+ IOPS or 50+ MB/s), a <b>routine job</b> (same time on most days, like a backup) that goes over the limit (talk to the owner), <b>check the tier</b> when it goes over on 30% of days or more, and high latency (20+ ms and 3× its usual). Each comes with the three CSVs of the script.</li>
            <li>SANset keeps daily numbers, not every 20-second sample: a routine job that runs for more than a few minutes counts in the need, and exceptions are per day.</li>
            <li><b>Limits in place</b>: vCenter disk IOPS limits (direct vCenter source), NetApp QoS policy groups (Harvest), PowerMax host I/O limits (Unisphere), PowerFlex per-host volume limits and VAST view QoS. SANset only reads them; set them in vCenter or on the array.</li>
          </ul>
        </details>
      </div>
      <div className="qs-filters">
        <Select label="vCenter" prefix="vCenter" value={u.vc} onChange={(v) => set({ vc: v, cluster: "" })} options={vcOpts} size="sm" />
        <Select label="Cluster" prefix="Cluster" value={u.cluster} onChange={(v) => set({ cluster: v })} options={clOpts} size="sm" />
        <Select label="Storage" prefix="Storage" value={u.sys} onChange={(v) => set({ sys: v })} options={sysOpts} size="sm" />
        {(u.vc || u.cluster || u.sys) && <button type="button" className="more" onClick={() => set({ vc: "", cluster: "", sys: "" })}>Clear</button>}
        {(plan.isFetching || lim.isFetching) && <span className="note">Updating…</span>}
        <RunBar />
      </div>
      <div className="st-kpis qs-kpis">
        <button type="button" className="kpi" onClick={() => set({ sec: "plan", look: "", tier: "" })}><b>{p && !noHist ? num(p.InScope) : "–"}</b><div><span>VMs in the plan</span><small>{noHist ? "no IOPS history yet" : p ? `${num(p.Idle)} almost idle` : ""}</small></div></button>
        <button type="button" className={`kpi${looks ? " warn" : ""}`} onClick={() => set({ sec: "plan", look: "any" })}><b>{p && !noHist ? num(looks) : "–"}</b><div><span>Need a look</span><small>tier checks, routine jobs, peaks</small></div></button>
        <button type="button" className={`kpi${held ? " crit" : ""}`} onClick={() => set({ sec: "limits", state: "held" })}><b>{num(held)}</b><div><span>Limits holding back now</span><small>{l ? `${num(l.Counts.VMsHeld)} VMs wait on purpose` : ""}</small></div></button>
        <button type="button" className="kpi" onClick={() => set({ sec: "limits", state: "" })}><b>{l ? num(l.Counts.Limits) : "–"}</b><div><span>Limits in place</span><small>{l ? `${num(l.Counts.VMsBehind)} VMs behind one` : ""}</small></div></button>
        {l && l.Counts.Twice > 0 && <button type="button" className="kpi warn" onClick={() => set({ sec: "limits", state: "twice" })}><b>{num(l.Counts.Twice)}</b><div><span>VMs limited twice</span><small>in vCenter and on the array</small></div></button>}
      </div>
      <PageTabs label="QoS" first="plan" tabs={[
        { key: "plan", label: "Tier plan", badge: looks ? { n: looks, tone: "warn" } : undefined, node: p ? <PlanTab p={p} pts={points.data} u={u} set={set} csv={`/api/qos/plan.csv?${pq}`} busy={plan.isFetching} /> : plan.isError ? <Failed error={plan.error} onRetry={() => plan.refetch()} /> : <LoadingRows what="the tier plan (30 days of every VM, kept once loaded)" /> },
        { key: "when", label: "When peaks happen", node: p ? (noHist ? <NoHistory scoped={!!(u.vc || u.cluster || u.sys)} /> : <PeakHeat days={p.HeatDays} heat={p.Heat} />) : <LoadingRows what="the peaks" /> },
        { key: "limits", label: "Limits in place", badge: held ? { n: held, tone: "crit" } : undefined, node: l ? <LimitsTab l={l} u={u} set={set} /> : lim.isError ? <Failed error={lim.error} onRetry={() => lim.refetch()} /> : <LoadingRows what="the limits" /> },
        { key: "vcenters", label: "By vCenter", node: <ByVC p={p} l={l} set={set} /> },
        { key: "storage", label: "By storage", node: <BySystem p={p} l={l} set={set} /> },
        { key: "levels", label: "Service levels", hide: !l?.Levels.length, node: l ? <Levels l={l} set={set} /> : null },
      ]} />
    </>
  );
}

type RunStatus = { Running: boolean; Step: number; Steps: number; Started?: string; BuiltAt?: string; TookMs: number; DataTo?: string; VMs: number; Error?: string };

// RunBar: when the daily analysis (30 days of every VM) was made, and a
// button to run it again now. It reads the metrics database only.
function RunBar() {
  const qc = useQueryClient();
  const [err, setErr] = useState("");
  const st = useQuery({
    queryKey: ["qos-run"],
    queryFn: ({ signal }) => api<RunStatus>("/api/qos/plan/run", signal),
    refetchInterval: (q) => (q.state.data?.Running ? 500 : 60_000),
  });
  const s = st.data;
  const [was, setWas] = useState(false);
  if (s && was && !s.Running) { // just finished: show the new plan
    setWas(false);
    qc.invalidateQueries({ queryKey: ["qos-plan"] });
    qc.invalidateQueries({ queryKey: ["qos-points"] });
    qc.invalidateQueries({ queryKey: ["qos-limits"] });
  }
  const run = async () => {
    setErr("");
    try {
      const r = await postJSON<RunStatus>("/api/qos/plan/run", {});
      qc.setQueryData(["qos-run"], r);
      setWas(true);
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
  };
  const secs = (ms: number) => (ms < 10_000 ? `${(ms / 1000).toFixed(1)} s` : `${Math.round(ms / 1000)} s`);
  return (
    <span className="qs-run" role="status">
      {s?.Running ? (
        <>
          <span className="qs-run-bar" aria-hidden="true"><i style={{ width: `${Math.round((100 * s.Step) / Math.max(1, s.Steps))}%` }} /></span>
          <span className="note">Running the analysis… {s.Step} of {s.Steps}</span>
        </>
      ) : s?.BuiltAt ? (
        <span className="note" title={s.DataTo ? `Days up to ${fmtWhen(s.DataTo)} (whole days), ${num(s.VMs)} VMs` : undefined}>Analysis from {fmtWhen(s.BuiltAt)}, took {secs(s.TookMs)}</span>
      ) : (
        <span className="note">Analysis runs on the first visit, then once a day</span>
      )}
      <button type="button" className="btn xs" disabled={!!s?.Running} onClick={run} title="Read the last 30 days of every VM again now and rebuild the plan (metrics database only, no source is called)">{s?.Running ? "Running…" : "Run analysis now"}</button>
      {(err || s?.Error) && <span className="note"><ErrText list={[err || s?.Error || ""]} /></span>}
    </span>
  );
}

function uniq(a: string[]): string[] {
  return [...new Set(a)].sort();
}

type U = { vc: string; cluster: string; sys: string; sec: string; tiers: number; headroom: number; days: number; fill: number; io: string; limits: string; look: string; tier: string; q: string; sort: string; off: number; nmin: number; nmax: number; state: string; pl: string; lq: string };
type SetU = (kv: Partial<U>) => void;

// ---- Tier plan ----

function PlanTab({ p, pts, u, set, csv, busy }: { p: Plan; pts?: Points; u: U; set: SetU; csv: string; busy: boolean }) {
  const [mine, setMine] = useState(u.limits);
  const [dl, setDl] = useState("");
  const lc = p.LookCount;
  const maxTier = Math.max(1, ...p.Tiers.map((t) => t.VMs));
  return (
    <div className="qs-plan">
      <div className="qs-set" role="group" aria-label="Plan settings">
        <label>Tiers <span className="seg sm">{[2, 3, 4, 5, 6].map((n) => <button key={n} type="button" aria-pressed={!u.limits && u.tiers === n} onClick={() => set({ tiers: n, limits: "" })}>{n}</button>)}</span></label>
        <label title="The margin on top of what a VM really used: its need = its busiest normal day x this. At +50%, a VM whose normal busiest day was 2,000 IOPS needs 3,000.">Headroom <span className="seg sm">{[1.25, 1.5, 2].map((h) => <button key={h} type="button" aria-pressed={u.headroom === h} onClick={() => set({ headroom: h })}>+{Math.round((h - 1) * 100)}%</button>)}</span></label>
        <label title="A tier is full when its VMs' needs reach this share of the limit: the dashed line on the chart. Lower leaves more spare room, higher packs VMs into lower tiers. You can also drag a dashed line.">Full at <span className="seg sm">{[0.7, 0.75, 0.8, 0.85, 0.9, 1].map((f) => <button key={f} type="button" aria-pressed={Math.abs(u.fill - f) < 0.001} onClick={() => set({ fill: f })}>{Math.round(f * 100)}%</button>)}</span></label>
        <label>Days <span className="seg sm">{[7, 14, 30].map((d) => <button key={d} type="button" aria-pressed={u.days === d} onClick={() => set({ days: d })}>{d}</button>)}</span></label>
        <label title="ESXi 8.0 U3+ (mClock) and vSAN count an I/O over 32 KB as several">Count <span className="seg sm">
          <button type="button" aria-pressed={u.io !== "32k"} onClick={() => set({ io: "" })}>IOPS</button>
          <button type="button" aria-pressed={u.io === "32k"} onClick={() => set({ io: "32k" })}>32 KB units</button>
        </span></label>
        <form className="qs-mine" onSubmit={(e) => { e.preventDefault(); set({ limits: mine.replace(/\s+/g, "") }); }}>
          <label>Your limits <input className="inp sm" value={mine} onChange={(e) => setMine(e.target.value)} placeholder="e.g. 1000,3000,15000,30000" aria-label="Your tier limits, IOPS, comma separated" /></label>
          <button type="submit" className="btn sm">Check</button>
          {u.limits && <button type="button" className="more" onClick={() => { setMine(""); set({ limits: "" }); }}>Back to the proposed tiers</button>}
        </form>
      </div>
      {p.Errors.length > 0 && <p className="note warn">Some data is missing: <ErrText list={p.Errors} /></p>}
      {p.InScope === 0 ? <NoHistory scoped={!!(u.vc || u.cluster || u.sys)} /> : <>
      {p.Notes.length > 0 && <p className="note qs-notes">{p.Notes.join(" ")}</p>}
      <div className="qs-tiers">
        {p.Tiers.map((t) => (
          <button type="button" key={t.No} className={`qs-tier${u.tier === String(t.No) ? " on" : ""}`} onClick={() => set({ tier: u.tier === String(t.No) ? "" : String(t.No) })} aria-pressed={u.tier === String(t.No)}>
            <span className="qs-tn">Tier {t.No}</span>
            <b>{num(t.Limit)}<small> IOPS</small></b>
            <span className="qs-bar" aria-hidden="true"><i style={{ width: `${Math.max(2, (100 * t.VMs) / maxTier)}%` }} /></span>
            <span className="qs-tv">{num(t.VMs)} VMs{t.Idle ? `, ${num(t.Idle)} idle` : ""} <span className="note">({p.InScope ? Math.round((100 * t.VMs) / p.InScope) : 0}%)</span></span>
            <span className="note">{t.Active ? `needs ${num(Math.round(t.NeedMin))}–${num(Math.round(t.NeedMax))} IOPS, up to ${num(Math.round(t.MBsMax))} MB/s` : "no active VM"}</span>
            {t.Over > 0 && <span className="note">{num(t.Over)} went over it on some day</span>}
            {(t.JobsOver ?? 0) > 0 && <span className="note">{num(t.JobsOver ?? 0)} with a routine job over it</span>}
          </button>
        ))}
        {p.Manual && lc.notier ? <button type="button" className={`qs-tier${u.look === "notier" ? " on" : ""}`} onClick={() => set({ look: u.look === "notier" ? "" : "notier" })}><span className="qs-tn">Too big for the top tier</span><b>{num(lc.notier)}<small> VMs</small></b><span className="note">need more than your top limit allows at {Math.round(u.fill * 100)}%</span></button> : null}
      </div>
      <p className="note qs-hr">Need = each VM's busiest normal day + {Math.round((u.headroom - 1) * 100)}% headroom (a VM at 2,000 IOPS on its busiest normal day needs {num(Math.round(2000 * u.headroom))}). Tier limits leave {Math.round((1 - u.fill) * 100)}% more on top (Full at {Math.round(u.fill * 100)}%).</p>
      {pts ? <TierEditor pts={pts} fill={p.Settings.fill ?? u.fill}
        onCommit={(l) => set({ limits: l.join(","), tier: "" })} onFill={(f) => set({ fill: f, tier: "" })} onReset={() => set({ limits: "" })}
        range={u.nmax > 0 ? [u.nmin, u.nmax] : null} onRange={(r) => set(r ? { nmin: r[0], nmax: r[1] } : { nmin: 0, nmax: 0 })} /> : <Dist p={p} />}
      <div className="qs-looks">
        <Chips label="Which VMs" className="qs-chips" value={u.look} onChange={(v) => set({ look: v })} options={[
          { value: "any", label: "Need a look", count: lc.any ?? 0 },
          ...(["over", "routine", "shift", "peak", "latency", "tight", "thin"] as const).filter((k) => lc[k]).map((k) => ({ value: k, label: lookWord[k], count: lc[k] })),
        ]} />
        <input className="inp sm qs-q" type="search" placeholder="Find a VM" value={u.q} onChange={(e) => set({ q: e.target.value })} aria-label="Find a VM" />
        <span className="qs-dl">Download
          {(["tiers", "vms", "exceptions"] as const).map((f) => (
            <button key={f} type="button" className="more" disabled={!!dl} title={dlTitle[f]} onClick={async () => {
              setDl(f);
              try {
                const r = await fetch(withSite(`${csv}&file=${f}`));
                if (r.ok) download(csvName(`sanset-qos_${f}`), "\uFEFF" + (await r.text()).replace(/^\uFEFF/, ""));
              } finally { setDl(""); }
            }}>{dl === f ? "Preparing…" : `${f}.csv`}</button>
          ))}
        </span>
      </div>
      <VMTable p={p} u={u} set={set} busy={busy} />
      </>}
    </div>
  );
}

/** The plan, peaks and roll-ups with no VM in the plan: say why, and when it comes. */
function NoHistory({ scoped }: { scoped: boolean }) {
  return scoped ? (
    <div className="empty qs-empty"><b>No VM IOPS history in this scope.</b><p className="note">Pick another vCenter, cluster or storage system, or clear the filters.</p></div>
  ) : (
    <div className="empty qs-empty"><b>No VM IOPS history yet.</b><p className="note">The tier plan needs each VM's daily IOPS highs from Aria or vCenter. It appears once SANset has stored them, and settles after about 7 days. Limits already in place are on the next tabs.</p></div>
  );
}

/** How the needs spread on a log scale, with the tier limits. */
function Dist({ p }: { p: Plan }) {
  const lo = Math.max(0, p.Dist.findIndex((n) => n > 0) - 1);
  let hi = p.Dist.length - 1;
  while (hi > lo && !p.Dist[hi]) hi--;
  hi = Math.min(p.Dist.length - 1, Math.max(hi + 1, ...p.Tiers.map((t) => Math.ceil(Math.log10(Math.max(t.Limit, 1)) * 10))));
  const bins = p.Dist.slice(lo, hi + 1);
  const mx = Math.max(1, ...bins);
  if (!bins.some((n) => n > 0)) return null;
  const W = 100 / bins.length;
  const x = (v: number) => ((Math.log10(Math.max(v, 1)) * 10 - lo) / bins.length) * 100;
  const ticks = [10, 100, 1000, 10000, 100000].filter((v) => x(v) >= 0 && x(v) <= 100);
  return (
    <figure className="qs-dist" aria-label="How many VMs need how many IOPS, with the tier limits">
      <svg viewBox="0 0 100 30" preserveAspectRatio="none" role="img">
        {bins.map((n, i) => n > 0 && <rect key={i} x={i * W + 0.1} width={W - 0.2} y={26 - (24 * n) / mx} height={(24 * n) / mx} className="qs-bin"><title>{`${num(n)} VMs need ${num(Math.round(10 ** ((lo + i) / 10)))}–${num(Math.round(10 ** ((lo + i + 1) / 10)))} IOPS`}</title></rect>)}
        {p.Tiers.map((t) => <line key={t.No} x1={x(t.Limit)} x2={x(t.Limit)} y1={0} y2={26} className="qs-lim" vectorEffect="non-scaling-stroke" />)}
      </svg>
      <div className="qs-axis">{ticks.map((v) => <span key={v} style={{ left: `${x(v)}%` }}>{num(v)}</span>)}{p.Tiers.map((t) => <span key={`t${t.No}`} className="qs-tl" style={{ left: `${x(t.Limit)}%` }}>T{t.No}</span>)}</div>
      <figcaption className="note">VMs by need (IOPS, log scale). Lines: the tier limits.</figcaption>
    </figure>
  );
}

function Spark({ v }: { v: PVM }) {
  const d = v.Days30 ?? [];
  if (d.length < 2) return null;
  // Scale to the day highs; draw the tier limit only when it sits near them,
  // else a far-away limit flattens every line.
  const top = Math.max(...d, 1);
  const mx = v.Limit && v.Limit <= top * 1.6 ? Math.max(v.Limit, top) : top;
  const pts = d.map((y, i) => `${(i / (d.length - 1)) * 60},${18 - (17 * y) / mx}`).join(" ");
  const ly = v.Limit && v.Limit <= mx ? 18 - (17 * v.Limit) / mx : null;
  return (
    <svg className="qs-spark" viewBox="0 0 60 19" aria-label={`Day highs over ${d.length} days`}>
      {ly !== null && <line x1={0} x2={60} y1={ly} y2={ly} className="qs-sl" />}
      <polyline points={pts} className="qs-sp" />
    </svg>
  );
}

function VMTable({ p, u, set, busy }: { p: Plan; u: U; set: SetU; busy: boolean }) {
  const sort = (s: string) => set({ sort: s });
  return (
    <>
      <div className={`qs-scroll${busy ? " busy" : ""}`}>
        <table className="fixed qs-vms">
          <thead><tr>
            <SortTh id="name" sort={u.sort} onSort={sort}>VM</SortTh>
            <th>Where</th>
            <th title="Day highs, last days, and the tier limit (line)">Days</th>
            <SortTh id="typical" sort={u.sort} onSort={sort} first="-" className="r" title="Its usual day high (median)">Usual</SortTh>
            <SortTh id="need" sort={u.sort} onSort={sort} first="-" className="r" title="Highest normal day + headroom">Need</SortTh>
            <SortTh id="tier" sort={u.sort} onSort={sort} first="-" className="r">Tier</SortTh>
            <SortTh id="over" sort={u.sort} onSort={sort} first="-" className="r" title="Days over the tier limit">Over</SortTh>
            <th className="r" title="The tightest IOPS limit in place now: vCenter disk, else array">Limit now</th>
            <SortTh id="look" sort={u.sort} onSort={sort} first="-">Why</SortTh>
          </tr></thead>
          <tbody>{p.VMs.map((v) => (
            <tr key={v.VC + "/" + v.Name}>
              <td className="mono"><Link to={v.Href}>{v.Name}</Link><small className="qs-sub">{v.VC}</small></td>
              <td>{v.Cluster || "–"}<small className="qs-sub">{v.Systems.map(sysLabel).slice(0, 2).join(", ") || "–"}</small></td>
              <td><Spark v={v} /></td>
              <td className="r">{iops(v.Typical)}</td>
              <td className="r">{iops(v.Need)}</td>
              <td className="r">{v.Tier ? <>T{v.Tier}<small className="qs-sub">{num(v.Limit)}</small></> : <span className="tag warn">none</span>}</td>
              <td className={`r${v.Looks.includes("over") ? " warn" : ""}`}>{v.DaysOver ? num(v.DaysOver) : "–"}</td>
              <td className={`r${v.Looks.includes("tight") ? " crit" : ""}`}>{v.VCLimit ? <span title="vCenter disk limit">{num(v.VCLimit)}</span> : v.ArrayLimit ? <span title={v.ArrayLimitOn}>{num(v.ArrayLimit)}</span> : "–"}</td>
              <td className="qs-why" title={v.Why}>{v.Looks.map((k) => <span key={k} className={`tag ${k === "tight" ? "crit" : k === "over" || k === "routine" || k === "notier" ? "warn" : "info"}`}>{lookWord[k]}</span>)}<span className="note qs-1l">{v.Why}</span></td>
            </tr>
          ))}</tbody>
        </table>
      </div>
      {!p.VMs.length && <p className="empty">{p.InScope ? "No VM matches." : "No VM IOPS history in this scope yet."}</p>}
      {p.Total > 25 && (
        <p className="note qs-pager">
          {num(u.off + 1)}–{num(Math.min(u.off + 25, p.Total))} of {num(p.Total)}{" "}
          <button type="button" className="btn sm" disabled={u.off === 0} onClick={() => set({ off: Math.max(0, u.off - 25) })}>Previous</button>{" "}
          <button type="button" className="btn sm" disabled={u.off + 25 >= p.Total} onClick={() => set({ off: u.off + 25 })}>Next</button>
        </p>
      )}
      <p className="note">From {fmtDate(p.Since)}. Tiers are a proposal: set limits in vCenter storage policies or on the array.</p>
    </>
  );
}

// ---- Limits in place ----

function LimitsTab({ l, u, set }: { l: Limits; u: U; set: SetU }) {
  const [n, setN] = useState(STEP);
  const c = l.Counts;
  const plOpts: Opt[] = [{ value: "", label: "All kinds" }, ...(l.Facets.platform ?? []).map((v) => ({ value: v, label: plWord[v] ?? v }))];
  return (
    <div className="qs-limits">
      {l.Checks.length > 0 && <ul className="qs-checks">{l.Checks.map((k) => (
        <li key={k.Title} className={`qs-chk t-${k.Tone}`}>
          {k.Filter ? <button type="button" className="linkish" onClick={() => set({ state: k.Filter!.state ?? "", pl: k.Filter!.platform ?? "" })}><b>{k.Title}</b></button> : <b>{k.Title}</b>}
          <span className="note"> {k.Detail}</span>
        </li>
      ))}</ul>}
      {l.Gaps.length > 0 && <p className="note qs-gaps">{l.Gaps.map((g) => <span key={g.What}><b>{g.What}</b>: {g.Detail} </span>)}</p>}
      {l.Errors.length > 0 && <p className="note warn">Some data is missing: <ErrText list={l.Errors} /></p>}
      <div className="qs-looks" role="group" aria-label="Which limits">
        <span className="seg sm">
          {([["", "All", c.Limits], ["held", "Holding back", c.Held], ["near", "Near", c.Near], ["room", "Room", c.Room], ["unread", "Value not read", c.Unread], ["idle", "No I/O", c.Idle]] as [string, string, number][]).filter(([k, , v]) => !k || v).map(([k, w, v]) => (
            <button key={k} type="button" aria-pressed={u.state === k} onClick={() => set({ state: k })}>{w} <small>{num(v)}</small></button>
          ))}
          {["shared", "twice", "unused"].includes(u.state) && <button type="button" aria-pressed>{u.state === "shared" ? "Shared policies" : u.state === "twice" ? "Limited twice" : "Barely used"}</button>}
        </span>
        <Select label="Kind" prefix="Kind" value={u.pl} onChange={(v) => set({ pl: v })} options={plOpts} size="sm" />
        <input className="inp sm qs-q" type="search" placeholder="Find a limit, volume or VM" value={u.lq} onChange={(e) => set({ lq: e.target.value })} aria-label="Find a limit" />
      </div>
      {l.Rows.length ? (
        <div className="qs-scroll">
          <table className="fixed qs-rows">
            <thead><tr><th>State</th><th>Where</th><th>On</th><th className="r" title="IOPS (MB/s below)">Limit</th><th className="r" title="IOPS, last 15 minutes">Now</th><th className="r">Use</th><th className="r" title="Highest in 24 h against the limit">Day peak</th><th className="r" title="PowerMax: % of time over the limit. NetApp: ms each I/O waits in QoS">Held</th><th className="r">VMs</th><th>Why</th></tr></thead>
            <tbody>{l.Rows.slice(0, n).map((r) => (
              <tr key={r.ID}>
                <td><span className={`tag ${stTag[r.State]}`}>{stWord[r.State] ?? r.State}</span></td>
                <td>{plWord[r.Platform]}<small className="qs-sub">{r.System}</small></td>
                <td className="mono">
                  <span className="qs-kind">{r.Kind}</span> {r.Href ? <Link to={r.Href}>{r.Object}</Link> : r.Object}
                  {r.Policy && r.Platform !== "powermax" && <small className="qs-sub">{r.Policy}{r.Shared && (r.Members?.length ?? 0) + (r.MoreMembers ?? 0) > 1 ? " (shared)" : ""}</small>}
                  {r.Platform === "powermax" && r.Policy && <small className="qs-sub">service level {r.Policy}</small>}
                  {r.Members && r.Members.length > 1 && <small className="qs-sub">{r.Members.slice(0, 3).map((m, i) => <span key={m.Name}>{i > 0 && ", "}{m.Href ? <Link to={m.Href}>{m.Name}</Link> : m.Name}</span>)}{(r.Members.length > 3 || r.MoreMembers) ? ` and ${num(r.Members.length - 3 + (r.MoreMembers ?? 0))} more` : ""}</small>}
                  {r.Members && r.Members.length === 1 && r.Platform !== "ontap" && <small className="qs-sub">{r.Members[0].Href ? <Link to={r.Members[0].Href}>{r.Members[0].Name}</Link> : r.Members[0].Name}</small>}
                </td>
                <td className="r">{limText(r)}</td>
                <td className="r">{r.IOPS >= 0 ? num(Math.round(r.IOPS)) : "–"}{r.MBs > 0 && r.MaxMBs ? <small className="qs-sub">{num(Math.round(r.MBs))} MB/s</small> : null}</td>
                <td className="r"><UseBar u={r.Use} /></td>
                <td className="r">{pct(r.PeakUse)}</td>
                <td className={`r${r.State === "held" && r.Held > 0 ? " crit" : ""}`}>{r.Held >= 0 ? (r.HeldUnit === "%" ? `${Math.round(r.Held)}%` : `${r.Held.toFixed(1)} ms`) : "–"}</td>
                <td className="r" title={r.TopVMs?.map((v) => v.Name).join(", ")}>{r.VMs ? num(r.VMs) : "–"}{r.VCs.length > 0 && <small className="qs-sub">{r.VCs.length === 1 ? r.VCs[0] : `${r.VCs.length} vCenters`}</small>}</td>
                <td className="note qs-why" title={`${r.Why}${r.Note ? ` ${r.Note}` : ""}${r.Adaptive ? ` NetApp ${r.Adaptive}.` : ""}`}><span className="qs-1l">{r.Why}{r.Note ? ` ${r.Note}` : ""}{r.Adaptive ? ` NetApp ${r.Adaptive}.` : ""}</span></td>
              </tr>
            ))}</tbody>
          </table>
        </div>
      ) : <p className="empty">{c.Limits ? "No limit matches." : l.Gaps.length ? "No limit read: see above for what SANset cannot see." : "No IOPS limit is set anywhere in this scope."}</p>}
      {l.Rows.length > n && <p className="note qs-pager">First {num(n)} of {num(l.Rows.length)}. <button type="button" className="more" onClick={() => setN(n + STEP * 5)}>Show more</button></p>}
      {l.Total > l.Rows.length && <p className="note">Showing {num(l.Rows.length)} of {num(l.Total)}: narrow it with the filters.</p>}
    </div>
  );
}

function limText(r: Row): ReactNode {
  const parts: string[] = [];
  if (r.MaxIOPS) parts.push(num(Math.round(r.MaxIOPS)));
  if (r.MaxMBs) parts.push(`${num(Math.round(r.MaxMBs))} MB/s`);
  if (!parts.length) return r.PerTB ? <span title="Per TB of space">per TB</span> : "–";
  return <>{parts[0]}{parts[1] && <small className="qs-sub">{parts[1]}</small>}{r.MinIOPS ? <small className="qs-sub">min {num(Math.round(r.MinIOPS))}</small> : null}</>;
}

function UseBar({ u }: { u: number }) {
  if (u < 0) return <>–</>;
  return (
    <span className="qs-use" title={`${Math.round(100 * u)}% of the limit`}>
      <span className="qs-ub" aria-hidden="true"><i className={u >= 0.95 ? "hi" : u >= 0.8 ? "mid" : ""} style={{ width: `${Math.min(100, 100 * u)}%` }} /></span>{Math.round(100 * u)}%
    </span>
  );
}

// ---- roll-ups ----

function TierCells({ g, n }: { g?: Group; n: number }) {
  return <>{Array.from({ length: n }, (_, i) => <td key={i} className="r">{g && g.ByTier[i] ? num(g.ByTier[i]) : "–"}</td>)}</>;
}

function ByVC({ p: plan, l, set }: { p?: Plan; l?: Limits; set: SetU }) {
  const p = plan && plan.InScope > 0 ? plan : undefined; // no IOPS history yet: no tier or look columns
  const nT = p?.Tiers.length ?? 0;
  const pl = new Map((p?.ByVC ?? []).map((g) => [g.Key, g]));
  const vcs = uniq([...(l?.VCenters ?? []).map((v) => v.VC), ...pl.keys()]);
  const lv = new Map((l?.VCenters ?? []).map((v) => [v.VC, v]));
  if (!vcs.length) return <p className="empty">No vCenter in this scope.</p>;
  const rows = vcs.map((vc) => ({ vc, g: pl.get(vc), v: lv.get(vc) })).sort((a, b) => (b.v?.HeldVMs ?? 0) - (a.v?.HeldVMs ?? 0) || (b.g?.Looks ?? 0) - (a.g?.Looks ?? 0) || a.vc.localeCompare(b.vc));
  return (
    <div className="qs-scroll">
      <table className="fixed qs-roll">
        <thead><tr><th>vCenter</th><th className="r">VMs</th>{p?.Tiers.map((t) => <th key={t.No} className="r" title={`${num(t.Limit)} IOPS`}>T{t.No}</th>)}{p && <th className="r" title="VMs that need a look in the plan">Look</th>}<th className="r" title="VMs behind a limit in place">Behind a limit</th><th className="r" title="VMs behind a limit holding back now">Held now</th><th className="r" title="VM disks with an IOPS limit in vCenter">Disk limits</th><th className="r">Limited twice</th></tr></thead>
        <tbody>{rows.map(({ vc, g, v }) => (
          <tr key={vc}>
            <td><button type="button" className="linkish" onClick={() => set({ vc, cluster: "", sec: "plan" })}>{vc}</button>{v?.Site && <small className="qs-sub">{v.Site}</small>}</td>
            <td className="r">{num(v?.VMs ?? g?.VMs ?? 0)}</td>
            <TierCells g={g} n={nT} />
            {p && <td className="r">{g?.Looks ? <button type="button" className="linkish" onClick={() => set({ vc, look: "any", sec: "plan" })}>{num(g.Looks)}</button> : "–"}</td>}
            <td className="r">{v?.Behind ? num(v.Behind) : "–"}</td>
            <td className={`r${v?.HeldVMs ? " crit" : ""}`}>{v?.HeldVMs ? <button type="button" className="linkish" onClick={() => set({ vc, state: "held", sec: "limits" })}>{num(v.HeldVMs)}</button> : "–"}</td>
            <td className="r">{v?.DiskLimitsRead || v?.DiskLimits ? num(v.DiskLimits) : <span className="note" title="Needs a direct vCenter source">not read</span>}</td>
            <td className="r">{v?.Twice ? num(v.Twice) : "–"}</td>
          </tr>
        ))}</tbody>
      </table>
      {p && p.ByCluster.length > 0 && <Clusters p={p} set={set} />}
    </div>
  );
}

function Clusters({ p, set }: { p: Plan; set: SetU }) {
  const [all, setAll] = useState(false);
  const rows = all ? p.ByCluster : p.ByCluster.slice(0, 15);
  return (
    <section className="qs-sub-sec" aria-label="Clusters">
      <h3>Clusters<span className="count">{num(p.ByCluster.length)}</span></h3>
      <table className="fixed qs-roll">
        <thead><tr><th>Cluster</th><th>vCenter</th><th className="r">VMs</th>{p.Tiers.map((t) => <th key={t.No} className="r">T{t.No}</th>)}<th className="r" title="VMs that need a look in the plan">Look</th><th className="r" title="What the VMs may push together under their tier limits, against what they use at their usual day high">Oversub.</th></tr></thead>
        <tbody>{rows.map((g) => {
          const vc = g.Key.slice(0, g.Key.length - g.Label.length - 1);
          return (
            <tr key={g.Key}>
              <td><button type="button" className="linkish" onClick={() => set({ vc, cluster: g.Label, sec: "plan" })}>{g.Label}</button></td>
              <td><span className="qs-1l" title={vc}>{vc}</span></td>
              <td className="r">{num(g.VMs)}</td>
              <TierCells g={g} n={p.Tiers.length} />
              <td className="r">{g.Looks ? num(g.Looks) : "–"}</td>
              <td className="r">{g.Oversub ? ratio(g.Oversub) : "–"}</td>
            </tr>
          );
        })}</tbody>
      </table>
      {p.ByCluster.length > 15 && <button type="button" className="more" onClick={() => setAll(!all)}>{all ? "Show fewer" : `Show all ${num(p.ByCluster.length)}`}</button>}
    </section>
  );
}

function BySystem({ p: plan, l, set }: { p?: Plan; l?: Limits; set: SetU }) {
  const p = plan && plan.InScope > 0 ? plan : undefined;
  const nT = p?.Tiers.length ?? 0;
  const pg = new Map((p?.BySystem ?? []).map((g) => [g.Key, g]));
  const ls = new Map((l?.Systems ?? []).map((x) => [`${x.Platform}|${x.System}`, x]));
  const keys = uniq([...pg.keys(), ...ls.keys()]);
  if (!keys.length) return <p className="empty">No storage system in this scope.</p>;
  const rows = keys.map((k) => ({ k, g: pg.get(k), x: ls.get(k) })).sort((a, b) => (b.x?.Held ?? 0) - (a.x?.Held ?? 0) || (b.g?.VMs ?? 0) - (a.g?.VMs ?? 0) || a.k.localeCompare(b.k));
  return (
    <div className="qs-scroll">
      <table className="fixed qs-roll">
        <thead><tr><th>Storage</th><th className="r">VMs</th>{p?.Tiers.map((t) => <th key={t.No} className="r" title={`${num(t.Limit)} IOPS`}>T{t.No}</th>)}{p && <th className="r" title="What its VMs may push together under their tier limits, against what they use at their usual day high: how far the plan oversubscribes this system">Oversub.</th>}<th className="r">Limits in place</th><th className="r">Holding back</th><th className="r">Near</th></tr></thead>
        <tbody>{rows.map(({ k, g, x }) => {
          const [pl, name] = k.split("|");
          return (
            <tr key={k}>
              <td><button type="button" className="linkish" onClick={() => set({ sys: k, sec: "plan" })}>{plWord[pl] ?? pl} {pl === "powermax" ? name : name}</button></td>
              <td className="r">{num(g?.VMs ?? x?.VMs ?? 0)}</td>
              <TierCells g={g} n={nT} />
              {p && <td className="r">{g?.Oversub ? ratio(g.Oversub) : "–"}</td>}
              <td className="r">{x?.Limits ? <button type="button" className="linkish" onClick={() => set({ sys: k, state: "", sec: "limits" })}>{num(x.Limits)}</button> : "–"}</td>
              <td className={`r${x?.Held ? " crit" : ""}`}>{x?.Held ? num(x.Held) : "–"}</td>
              <td className="r">{x?.Near ? num(x.Near) : "–"}</td>
            </tr>
          );
        })}</tbody>
      </table>
      {p && <p className="note">Oversub.: the sum of the tier limits of the VMs on that storage, against the sum of their usual day highs. A high ratio means the limits alone would not keep the system out of trouble on a busy day.</p>}
    </div>
  );
}

function Levels({ l, set }: { l: Limits; set: SetU }) {
  return (
    <div className="qs-scroll">
      <table className="fixed qs-roll">
        <thead><tr><th>Array</th><th>Service level</th><th className="r">Storage groups</th><th className="r" title="Of them, with a host I/O limit too">With a host I/O limit</th></tr></thead>
        <tbody>{l.Levels.map((x) => (
          <tr key={x.Array + x.Level}>
            <td><button type="button" className="linkish" onClick={() => set({ sys: `powermax|${x.Array}`, sec: "limits" })}>{arrayLabel(x.Array)}</button></td>
            <td>{x.Level}</td>
            <td className="r">{num(x.Groups)}</td>
            <td className="r">{x.Limited ? num(x.Limited) : "–"}</td>
          </tr>
        ))}</tbody>
      </table>
      <p className="note">PowerMax service levels set a response-time target per storage group, not a hard cap. Host I/O limits are the hard caps (Limits in place).</p>
    </div>
  );
}
