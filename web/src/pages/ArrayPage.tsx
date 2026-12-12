import { dellPoolHref, dellUnitHref, pflexSDCHref, pflexSDSHref, pmaxDirHref, pmaxPortHref } from "../dellLinks";
import "./storage.css";
import { naLIFHref } from "../data/objects";
import { ErrText } from "../components/ErrText";
import { Term } from "../components/Term";
import { useMemo, useState, type KeyboardEvent, type ReactNode } from "react";
import { Link, useParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import {
  api, arrayHealthKind, arrayHref, arrayLabel, arrayPlatformName, notReadShort, notReadWord, bytes, enc, fmtTime, fmtWhen, iopsShort, latState, ms, num, qs, ratio,
  type ArrayPageResp, type ArrayPlatform, type ArraySDC, type ArrayRow, type ArraysResp, type HealthDeduction, type ReplItem,
  objLink, type ObjPageResp, type ObjRow, type ObjTable,
} from "../api";
import { MemberCharts, ObjTableView, ObjTotals } from "./ObjectPage";
import { RangePicker, useChartRange } from "../components/RangePicker";
import { fmtDays } from "../format";
import { useUrlState } from "../components/urlState";
import { Failed, Loading } from "../components/Status";
import { HealthBadge } from "../components/HealthBadge";
import { NetAppBox } from "./ArrayNetApp";
import type { HealthKindName } from "../data/health";
import { PathChanges } from "../components/ChangeList";
import { StaleNote } from "../components/Stale";
import { Purpose } from "../components/Purpose";
import { ExportCSV } from "../components/ExportCSV";
import { SortTh, sortRows } from "../components/SortTh";
import { FilterInput } from "../components/FilterInput";
import { Select } from "../components/Select";
import { facetOpts, type RowFilters } from "../components/listFilter";
import { unitLunsHref } from "./infraLinks";
import { NetAppPressure } from "../components/NetAppPressure";
import { objectHref } from "../links";
import { DellCapacity, PflexState, PmaxAlerts, SloCompliance, SloList } from "../components/Dell";

// Front-end director % busy that is a warning and a problem (server: lim().DirBusyWarn / DirBusyBad defaults).
const BUSY_WARN = 50, BUSY_BAD = 70;

const busyTone = (v: number | null | undefined) => (v == null ? "" : v >= BUSY_BAD ? "crit" : v >= BUSY_WARN ? "warn" : "");
const pct = (v: number | null | undefined) => (v == null ? "–" : `${Math.round(v)}%`);
const usedShare = (r: { Used: number; Total: number }) => (r.Total > 0 ? r.Used / r.Total : null);
const shareTone = (s: number | null) => (s == null ? "" : s >= 0.95 ? "crit" : s >= 0.85 ? "warn" : "");
const daysTone = (d: number | null | undefined) => (d == null ? "" : d < 30 ? "crit" : d < 90 ? "warn" : "");
const latTone = (now: number | null | undefined, normal: number | null | undefined) => {
  const st = now == null ? "" : latState(now, normal ?? null);
  return st === "crit" ? "crit" : st === "warn" ? "warn" : "";
};
const worse = (...t: string[]) => (t.includes("crit") ? "crit" : t.includes("warn") ? "warn" : "");
const healthTone: Record<string, string> = { good: "ok", fair: "warn", poor: "crit" };

/** What an array's groups are called on its platform. */
const unitWord: Record<ArrayPlatform, [string, string]> = { powermax: ["storage group", "Storage groups"], powerflex: ["volume", "Volumes"], ontap: ["volume", "Volumes"], vast: ["volume or view", "Volumes and views"] };
const sOf = (n: number, w: string) => `${num(n)} ${w}${n === 1 ? "" : "s"}`;
/** The full name with its platform: "PowerMax 000120000001", "PowerFlex pflex-01", "NetApp ntap-01". */
const title = (a: { Platform: ArrayPlatform; Name: string; Label?: string }) => a.Label || (a.Platform === "powermax" ? arrayLabel(a.Name) : `${arrayPlatformName[a.Platform]} ${a.Name}`);
const sysWord = (p: ArrayPlatform) => (p === "powermax" ? "array" : p === "ontap" || p === "vast" ? "cluster" : "system");
/** Where its numbers come from, for people: "unisphere-1", "Harvest". */
const srcName = (s: string) => (s === "harvest" ? "Harvest" : s);
/** SRDF or SnapMirror rows that stopped (not just lagging). */
const stopped = (r: ReplItem) => /suspend|fail|partition|split|broken|invalid|quiesc/i.test(`${r.Problem} ${r.State}`);

/** Used share with a thin bar; red past 95 %, amber past 85 %. */
function UsedBar({ used, total, of = true }: { used: number; total: number; of?: boolean }) {
  if (!(total > 0)) return <span className="muted">–</span>;
  const s = used / total;
  const tone = shareTone(s);
  return (
    <span className="ar-used" title={`${bytes(used)} of ${bytes(total)}`}>
      <span className={`ar-bar ${tone}`}><i style={{ width: `${Math.min(100, s * 100)}%` }} /></span>
      <b className={tone}>{Math.round(s * 100)}%</b>{of && <span className="sub">of {bytes(total)}</span>}
    </span>
  );
}

/** Latency now and against its normal. */
function Lat({ now, normal }: { now: number | null; normal: number | null }) {
  if (now == null) return <span className="muted">–</span>;
  const t = latTone(now, normal);
  return (
    <>
      <b className={t || undefined}>{ms(now)}</b>
      {normal != null && normal > 0 && <span className="sub">{ratio(now / Math.max(normal, 0.5))} normal {ms(normal)}</span>}
    </>
  );
}

/** Days to full for a table cell: muted words when it is not a date to act on. */
function Days({ d, young }: { d: number | null | undefined; young?: boolean }) {
  // No date because the pools are under 7 days old: no trend yet, not "not growing" (as on Capacity).
  if (d == null && young) return <span className="muted" title="Under 7 days of history: no forecast yet">no trend yet</span>;
  // Past a year it is not a date to act on: "over a year", not "1,959 days" (narrower at 1180, too).
  if (d != null && d > 365 && d <= 3650) return <span className="muted" title={`${fmtDays(d)} at the 90-day trend`}>over a year</span>;
  const t = fmtDays(d);
  return d == null || d > 3650 ? <span className="muted">{t}</span> : <>{t}</>;
}

// ArrayList: every array, PowerFlex system and NetApp cluster in one table, worst first (or by any column).
export function ArrayList() {
  const [{ platform, q, sort }, set] = useUrlState({ platform: "", q: "", sort: "" });
  const lq = useQuery({ queryKey: ["arrays"], queryFn: ({ signal }) => api<ArraysResp>("/api/arrays", signal), refetchInterval: 60_000 });
  // The platform options count under the search (and the search under the platform), so "east" shows its platforms only.
  const filters = useMemo<RowFilters<ArrayRow>>(() => {
    const t = q.trim().toLowerCase();
    return {
      platform: platform && ((a) => a.Platform === platform),
      q: t && ((a) => `${a.Name} ${a.Label} ${arrayLabel(a.Name)} ${a.Site ?? ""} ${a.Model ?? ""} ${a.Source}`.toLowerCase().includes(t)),
    };
  }, [platform, q]);
  const platOpts = useMemo(() => facetOpts(lq.data?.Arrays ?? [], filters, "platform", (a) => a.Platform,
    { label: (k) => arrayPlatformName[k as ArrayPlatform] ?? k, all: "All", selected: platform, byName: true }), [lq.data, filters, platform]);
  const rows = useMemo(() => {
    const r = (lq.data?.Arrays ?? []).filter((a) => Object.values(filters).every((t) => !t || t(a)));
    return sortRows(r, sort, {
      name: (a) => title(a).toLowerCase(), health: (a) => a.Score, used: (a) => usedShare(a) ?? undefined, days: (a) => a.DaysLeft ?? undefined,
      iops: (a) => a.IOPS ?? undefined, slow: (a) => (a.Measured ? a.Slow : undefined), lat: (a) => a.WorstNow ?? undefined,
      busy: (a) => a.Busy ?? undefined, hosts: (a) => a.Hosts || undefined, repl: (a) => (a.Repl ? (a.ReplCrit * 1000 + a.ReplWarn) * 1000 + a.Repl : undefined),
    });
  }, [lq.data, filters, sort]);
  const notRead = (lq.data?.Arrays ?? []).filter((a) => a.NotRead).length;
  const bad = (lq.data?.Arrays ?? []).filter((a) => a.Color === "poor" || a.Slow > 0).length;
  const th = (id: string, label: string, first: "" | "-" = "-", cls = "n", tip?: string) =>
    <SortTh id={id} sort={sort} onSort={(v) => set({ sort: v })} first={first} className={cls || undefined} title={tip}>{label}</SortTh>;
  return (
    <div className="ar">
      <div className="st-head">
        <div>
          <h1>Arrays<small>{lq.data ? `${num(lq.data.Total)}${bad ? `, ${num(bad)} to look at` : ""}${notRead ? `, ${num(notRead)} not read` : ""}` : ""}</small></h1>
          <Purpose text="Every PowerMax array, PowerFlex system, NetApp cluster and VAST cluster, worst first. Open one for its groups, capacity, front end, replication and hosts." />
        </div>
        <div className="ar-acts"><Link className="btn sm" to="/migrations" title="Old and new arrays of a migration: who moved, who is left, who got slower">Migrations</Link></div>
      </div>
      <StaleNote types={["unisphere", "powerflex"]} />
      <section className="pn">
        <div className="st-bar">
          <FilterInput className="inp st-q" type="search" placeholder="Name, serial, site or model" aria-label="Find an array" value={q} onCommit={(v) => set({ q: v })} />
          <Select size="sm" label="Platform" prefix="Platform" value={platform} onChange={(v) => set({ platform: v })} options={platOpts} />
          {sort && <button type="button" className="lnk" onClick={() => set({ sort: "" })}>Worst first</button>}
          {lq.data && <span className="note st-push">{num(rows.length)} shown · as of {fmtTime(lq.data.At)}</span>}
          {lq.data && <ExportCSV path={`/api/arrays${qs({ platform, q, sort })}`} total={rows.length} what="arrays" />}
        </div>
        {lq.isPending ? <Loading what="arrays" /> : lq.isError ? <Failed error={lq.error} onRetry={() => lq.refetch()} /> : (
          <div className="scroll">
            <table className="st-tbl st-1l ar-list">
              <thead>
                <tr>
                  {th("name", "Array", "", "")}{th("health", "Health", "", "")}{th("used", "Used", "-", "")}
                  {th("days", "Full in", "", "n", "Days until the soonest pool is full, from its 90-day trend")}
                  {th("slow", "Slow now", "-", "n", "Storage groups or volumes slow now (write latency over the limit and its normal)")}
                  {th("lat", "Worst latency", "-", "n", "Write latency of its slow group or volume furthest above its own normal, last 15 minutes (another can be slower in ms but nearer its normal)")}
                  {th("iops", "IOPS")}
                  {th("busy", "FE busy", "-", "n", "Busiest front-end director, last 15 minutes (PowerMax)")}
                  {th("hosts", "Hosts", "-", "n", "ESXi hosts that see its LUNs; for PowerFlex, its SDCs (ESXi hosts, OpenShift nodes and other hosts)")}
                  {th("repl", "Replication", "-", "n", "SRDF groups or SnapMirror relationships in trouble, of all")}
                </tr>
              </thead>
              <tbody>
                {rows.map((a) => <ArrayListRow key={`${a.Platform}/${a.Name}`} a={a} />)}
                {rows.length === 0 && <tr><td colSpan={10} className="note">No array matches.</td></tr>}
              </tbody>
            </table>
          </div>
        )}
        {(lq.data?.Errors ?? []).length > 0 && <div className="st-foot"><span className="warn">Partly read: <ErrText list={lq.data!.Errors} /></span></div>}
      </section>
    </div>
  );
}

function ArrayListRow({ a }: { a: ArrayRow }) {
  const href = arrayHref(a.Name, undefined, a.Platform);
  if (a.NotRead) {
    // Listed by a source but not read: no number is shown (none is known, none is zero).
    const u = a.NotRead;
    return (
      <tr className="ar-unread">
        <td><Link to={href} className="ar-name">{title(a)}</Link>
          <span className="sub">{[a.Site, srcName(u.Source)].filter(Boolean).join(" · ")}</span></td>
        <td colSpan={9}><span className="tag warn" title={u.Reason}>not read</span> <span className="note">not read: {notReadShort(u)}{u.Since ? `, since ${fmtWhen(u.Since)}` : ""}</span></td>
      </tr>
    );
  }
  const word = unitWord[a.Platform][0];
  const sub = [a.Model, a.Site, a.Source && srcName(a.Source)].filter(Boolean).join(" · ");
  return (
    <tr className={a.Color === "poor" ? "ar-hot" : undefined}>
      <td>
        <Link to={href} className="ar-name">{title(a)}</Link>
        {sub && <span className="sub">{sub}</span>}
      </td>
      <td>{a.Score != null ? <Link className={`tag ${healthTone[a.Color ?? ""] ?? "info"}`} to={`/health?kind=${arrayHealthKind[a.Platform]}&q=${enc(a.Name)}&open=${enc(a.Name)}`}
        title={`${a.Top || "No open issue"}${a.Uncertain ? "\n? = uncertain: part of its data was not read" : ""}`}>{a.Score}{a.Uncertain ? "?" : ""}</Link> : <span className="muted" title="Health score not computed yet">–</span>}</td>
      <td><UsedBar used={a.Used} total={a.Total} of={false} /></td>
      <td className={`n ${daysTone(a.DaysLeft)}`} title={a.SoonestPool ? `Pool ${a.SoonestPool}` : undefined}>{a.Total > 0 ? <Days d={a.DaysLeft} young={!!a.NoTrend} /> : <span className="muted">–</span>}</td>
      <td className="n">{a.Measured ? <Link to={arrayHref(a.Name, "groups", a.Platform)} className={a.Slow ? "crit" : "muted"}>{a.Slow ? num(a.Slow) : "none"}</Link> : <span className="muted">–</span>}
        <span className="sub" title={a.Measured ? `of ${sOf(a.UnitCount || a.Measured, word)}${a.UnitCount && a.UnitCount !== a.Measured ? `; ${num(a.Measured)} with a latency now` : ""}` : undefined}>{a.Measured ? `of ${num(a.UnitCount || a.Measured)}` : ""}</span></td>
      <td className="n">{a.WorstNow != null ? <Lat now={a.WorstNow} normal={a.WorstNormal} /> : <span className="muted">–</span>}</td>
      <td className="n">{a.IOPS != null ? iopsShort(a.IOPS) : <span className="muted">–</span>}</td>
      <td className={`n ${busyTone(a.Busy)}`}>{a.Busy != null ? <Link to={arrayHref(a.Name, "frontend", a.Platform)} className={busyTone(a.Busy) || undefined}>{pct(a.Busy)}</Link> : <span className="muted">–</span>}</td>
      <td className="n">{a.Hosts ? <Link to={arrayHref(a.Name, "hosts", a.Platform)}>{num(a.Hosts)}</Link> : <span className="muted" title={a.NoNAA ? "Not known: Harvest gives its LUNs no serial" : undefined}>{a.NoNAA ? "?" : "–"}</span>}</td>
      <td className="n">{a.ReplCrit + a.ReplWarn > 0
        ? <Link to={arrayHref(a.Name, "replication", a.Platform)} className={a.ReplCrit ? "crit" : "warn"}>{num(a.ReplCrit + a.ReplWarn)} of {num(a.Repl)}</Link>
        : a.Repl ? <span className="muted">{num(a.Repl)} ok</span> : <span className="muted">–</span>}</td>
    </tr>
  );
}

/** Tabs keyboard (WAI-ARIA): arrow keys, Home and End pick a tab. */
function tabKeys(keys: string[], cur: string, go: (k: string) => void) {
  return (e: KeyboardEvent) => {
    const i = keys.indexOf(cur), n = keys.length;
    const j = e.key === "ArrowRight" ? (i + 1) % n : e.key === "ArrowLeft" ? (i - 1 + n) % n : e.key === "Home" ? 0 : e.key === "End" ? n - 1 : -1;
    if (j < 0 || j === i) return;
    e.preventDefault();
    go(keys[j]);
    requestAnimationFrame(() => document.getElementById(`ar-tab-${keys[j]}`)?.focus());
  };
}

/** One summary tile: what it is about, the number that matters, one or two lines under it. Opens its tab. */
function Tile({ head, v, sub, sub2, tone = "", go, on, title }: { head: string; v: ReactNode; sub?: ReactNode; sub2?: ReactNode; tone?: string; go?: () => void; on?: boolean; title?: string }) {
  const body = <><small className="ar-kh">{head}</small><b>{v}</b>{sub != null && <span>{sub}</span>}{sub2 != null && <span>{sub2}</span>}</>;
  return go
    ? <button type="button" className={`kpi ${tone}`} aria-pressed={on} onClick={go} title={title}>{body}</button>
    : <div className={`kpi ${tone}`} title={title}>{body}</div>;
}

/** The tab a health deduction belongs to, so its reason opens the right part of this page. */
function reasonTab(x: HealthDeduction, p: ArrayPlatform): string {
  if (/^ontap_(spares|disk|aggr|raid|ha)$/.test(x.Rule)) return "nodes"; // components (ArrayNetApp.tsx)
  const t = `${x.Title} ${x.Detail}`;
  if (/^stress_(aggr|pool|srp)$|^na_headroom$/.test(x.Rule) && !/^node /.test(x.Detail)) return "capacity"; // busy aggregates and pools are marked there
  if (/^na_(headroom|cp)$/.test(x.Rule)) return p === "ontap" ? "nodes" : "";
  if (/^stress_(port|director|lif)$/.test(x.Rule)) return "frontend";
  if (/srdf|snapmirror|replicat|remote copy/i.test(t)) return "replication";
  if (x.Category === "capacity" || /full|capacity|subscri/i.test(t)) return "capacity";
  if (/director|FE |front.end|\bport\b|sds|lif/i.test(t) && (p !== "ontap" || /\blif\b|FC port/i.test(t))) return "frontend";
  if (/slow|latency/i.test(t)) return "groups";
  return "";
}

const TABS = ["groups", "capacity", "frontend", "replication", "hosts", "changes"] as const;
const UNITS_SHOWN = 15;

// ArrayPage: everything about one array. A one-screen summary (name, source, health with its reasons,
// five tiles), then the same tabs in the same order on every platform; a tab that does not apply says why.
export function ArrayPage() {
  const { name = "" } = useParams();
  const [{ tab, platform, port: pickPort }, set] = useUrlState({ tab: "groups", platform: "", port: "" });
  const q = useQuery({ queryKey: ["array", name, platform], queryFn: ({ signal }) => api<ArrayPageResp>(`/api/arrays/${enc(name)}${platform ? `?platform=${enc(platform)}` : ""}`, signal), refetchInterval: 60_000 });
  // How busy its pools and front-end ports are (internal/api/obj_arrayload.go): the Capacity and Front end tabs.
  const lp = q.data?.Platform;
  const load = useQuery({
    queryKey: ["array-load", name, lp], enabled: lp === "ontap" || lp === "powermax" || lp === "powerflex",
    queryFn: ({ signal }) => api<ObjPageResp>(`/api/obj/array-load${qs({ array: name, platform: lp })}`, signal), refetchInterval: 120_000, retry: false,
  });
  if (q.isPending) return <Loading what={arrayLabel(name)} />;
  if (q.isError) return <Failed error={q.error} onRetry={() => q.refetch()} />;
  const d = q.data;
  if (d.NotRead) return <UnreadArrayPage d={d} tab={tab} go={(k) => set({ tab: k })} />;
  const pm = d.Platform === "powermax", pf = d.Platform === "powerflex";
  const [uw, Uw] = unitWord[d.Platform];
  const label: Record<string, string> = { groups: Uw, capacity: "Capacity", frontend: pf ? "Storage servers" : "Front end", nodes: "Nodes and aggregates", replication: "Replication", hosts: "Hosts", changes: "Changes" };
  // ONTAP: its nodes and aggregates get a tab of their own (headroom, latency, consistency points, each linked).
  const tabs: readonly string[] = d.Platform === "ontap" ? [...TABS.slice(0, 3), "nodes", ...TABS.slice(3)] : TABS;
  const cur = tabs.includes(tab) ? tab : "groups";
  const go = (k: string) => set({ tab: k });
  const share = usedShare(d);
  const soon = d.PoolList.filter((p) => p.DaysLeft != null && p.DaysLeft < 90).length;
  const sdsBad = pf ? d.FEPorts.filter((p) => p.State && !/normal|connected/i.test(p.State)).length : 0;
  const feBad = pm ? d.Directors.filter((x) => (x.Busy ?? 0) >= BUSY_WARN).length : sdsBad;
  const replBad = d.ReplCrit + d.ReplWarn;
  const ld = loadOf(load.data);
  const fullPools = d.PoolList.filter((p) => p.Total > 0 && p.Used / p.Total >= 0.9 && !(p.DaysLeft != null && p.DaysLeft < 90)).length;
  const counts: Record<string, number> = { groups: d.Slow, capacity: soon + fullPools + ld.busyPools.length, frontend: feBad + ld.hotPorts, replication: replBad };
  const critTab: Record<string, boolean> = { groups: d.Slow > 0, capacity: ld.busyPools.some((r) => r.Tone === "crit") || d.PoolList.some((p) => daysTone(p.DaysLeft) === "crit"), frontend: ld.hotCrit, replication: d.ReplCrit > 0 };
  const meta = [d.Model, d.Code && `${d.Platform === "ontap" ? "ONTAP" : d.Platform === "powerflex" ? "PowerFlex" : "code"} ${d.Code}`, d.Source && `from ${srcName(d.Source)}`, d.Site && `site ${d.Site}`].filter(Boolean).join(" · ");
  return (
    <div className="ar">
      <Link className="ar-back" to="/arrays">‹ Arrays</Link>
      {d.Same && d.Same.length > 1 && <p className="note ar-same">Also named {d.Name}: {d.Same.filter((x) => x.Platform !== d.Platform || (x.Site ?? "") !== (d.Site ?? "")).map((x, i) => <span key={`${x.Platform}/${x.Site ?? ""}`}>{i ? ", " : ""}<Link to={arrayHref(x.Name, tab === "groups" ? undefined : tab, x.Platform)}>{arrayPlatformName[x.Platform]}{x.Site ? ` (${x.Site})` : ""}</Link></span>)}</p>}
      <div className="ar-head">
        <h1>{title(d)}</h1>
        {d.Platform !== "vast" && <HealthBadge kind={arrayHealthKind[d.Platform] as HealthKindName} name={d.Name} />}
        {meta && <span className="note" title={meta}>{meta}</span>}
        <div className="ar-acts">
          <Link className="btn sm" to={`/luns${qs({ array: d.Name, platform: d.Platform })}`}>LUNs</Link>
          <Link className="btn sm" to={`/heatmap${qs({ array: d.Name, platform: pm ? undefined : d.Platform })}`}>Heatmap</Link>
          {pm && <Link className="btn sm" to={`/impact${qs({ kind: "array", value: d.Name })}`} title="What stops if this whole array goes down: every VM with a LUN on it">Impact if down</Link>}
          <Link className="btn sm" to={`/arrays/${enc(d.Name)}/decommission${qs({ platform: d.Platform })}`} title="Can it be switched off? Everything that still uses it, by owner">Decommission check</Link>
        </div>
        <Reasons d={d} go={go} />
      </div>
      <StaleNote types={pm ? ["unisphere"] : pf ? ["powerflex"] : d.Platform === "vast" ? ["vast"] : []} arrays={pm ? [d.Name] : undefined} systems={pf ? [d.Name] : undefined} />
      {pm && <PmaxAlerts array={d.Name} />}
      <div className="st-kpis ar-kpis">
        <Tile head="Capacity" v={share == null ? "–" : `${Math.round(share * 100)}% used`} tone={worse(shareTone(share), daysTone(d.DaysLeft))}
          sub={d.Total > 0 ? `${bytes(d.Total - d.Used)} free of ${bytes(d.Total)}` : "no pool capacity read"}
          sub2={d.Total > 0 ? (d.DaysLeft == null && d.NoTrend ? "no trend yet" : d.DaysLeft == null || d.DaysLeft > 3650 ? fmtDays(d.DaysLeft) : `full in ${fmtDays(d.DaysLeft)}${d.SoonestPool ? ` (${d.SoonestPool})` : ""}`) : undefined}
          title={d.DaysLeft == null ? (d.NoTrend ? "Under 7 days of history: no forecast yet" : "No pool is growing") : undefined} go={() => go("capacity")} on={cur === "capacity"} />
        <Tile head="Performance" v={d.WorstNow != null ? ms(d.WorstNow) : "–"} tone={worse(latTone(d.WorstNow, d.WorstNormal), d.Slow ? "crit" : "")}
          sub={d.WorstNow == null ? "no latency read" : d.WorstNormal ? `write, ${ratio(d.WorstNow / Math.max(d.WorstNormal, 0.5))} normal (most off)` : "worst write latency"}
          sub2={d.Measured ? <>{d.Slow ? <em className="crit" title={sOf(d.Slow, `slow ${uw}`)}>{num(d.Slow)} slow</em> : `none slow`}{d.IOPS != null ? ` · ${iopsShort(d.IOPS)} IOPS` : ""}</> : undefined}
          title={d.Worst ? `Worst ${uw}: ${d.Worst}` : undefined} go={() => go("groups")} on={cur === "groups"} />
        {pm ? <Tile head="Front end" v={d.Busy != null ? `${pct(d.Busy)} busy` : "–"} tone={busyTone(d.Busy)}
          sub={d.Directors[0]?.Busy != null ? `busiest ${d.Directors[0].ID}` : "no director numbers"} sub2={(d.Directors[0]?.Queue ?? null) != null ? `queue ${pct(d.Directors[0].Queue!)}` : undefined}
          title={`Busiest front-end director and its own queue use, last 15 minutes${d.Queue != null ? `. Highest queue on any director: ${pct(d.Queue)}` : ""}`} go={() => go("frontend")} on={cur === "frontend"} />
          : d.Platform === "vast" ? <Tile head="Nodes" v={num(d.Ports)} tone={vastDown(d) ? "crit" : ""} sub={vastDown(d) ? `${num(vastDown(d))} not active` : d.Ports ? "CNodes and DNodes active" : "none known"}
            go={() => go("frontend")} on={cur === "frontend"} />
          : pf ? <Tile head="Storage servers" v={num(d.Ports)} tone={sdsBad ? "crit" : ""} sub={sdsBad ? `${num(sdsBad)} not normal` : d.Ports ? "all normal" : "none known"}
            go={() => go("frontend")} on={cur === "frontend"} />
          : <Tile head="Front end" v={`${num(d.Ports)} FC LIFs`} sub={d.FEPorts.length ? `${num(d.FEPorts.filter((p) => p.Switch).length)} seen on the fabric` : "LIFs not read"}
            go={() => go("frontend")} on={cur === "frontend"} />}
        {pf || d.Platform === "vast" ? <Tile head="Replication" v="–" sub={`not read for ${arrayPlatformName[d.Platform]}`} go={() => go("replication")} on={cur === "replication"} />
          : <Tile head="Replication" v={replBad ? `${num(replBad)} of ${num(d.Repl.length)}` : d.Repl.length ? `${num(d.Repl.length)} ok` : "–"} tone={d.ReplCrit ? "crit" : d.ReplWarn ? "warn" : ""}
            sub={replBad ? replWords(d) : d.Repl.length ? (pm ? "SRDF groups replicating" : "SnapMirror healthy") : pm ? "no SRDF group" : "no SnapMirror"}
            go={() => go("replication")} on={cur === "replication"} />}
        {pf ? <Tile head="Hosts (SDCs)" v={d.SDCs?.length ? num(d.SDCs.length) : "–"} sub={sdcSummary(d.SDCs ?? [])}
          sub2={d.LUNs || d.Snapshots ? `${num(d.LUNs)} LUNs${snapWord(d)}` : undefined} go={() => go("hosts")} on={cur === "hosts"} />
        : <Tile head="Hosts" v={d.HostsTotal ? num(d.HostsTotal) : "–"} sub={d.HostsTotal ? `ESXi in ${sOf(d.Clusters.length, "cluster")}${d.NoNAA ? " or more" : ""}` : d.NoNAA ? "hosts not known" : "no ESXi host sees it"}
          sub2={d.NoNAA ? `${num(d.NoNAA)} LUNs without a serial` : d.LUNs || d.Snapshots ? `${num(d.LUNs)} LUNs${snapWord(d)}` : undefined} go={() => go("hosts")} on={cur === "hosts"} />}
      </div>

      {(pm || pf || d.Platform === "ontap") && <ArrayPerf name={d.Name} platform={d.Platform} />}

      <section className="pn ar-tabs" aria-label={`About ${title(d)}`}>
        <div className="ph tabbed">
          <div className="tabs" role="tablist" aria-label={`About ${title(d)}`} onKeyDown={tabKeys([...tabs], cur, go)}>
            {tabs.map((k) => (
              <button key={k} id={`ar-tab-${k}`} role="tab" type="button" aria-selected={cur === k} aria-controls="ar-panel" tabIndex={cur === k ? 0 : -1} onClick={() => go(k)}>
                {label[k]}{counts[k] ? <span className={`ar-badge ${critTab[k] ? "b-crit" : "b-warn"}`} title={critTab[k] ? "in trouble" : "to watch"}>{num(counts[k])}</span> : null}
              </button>
            ))}
          </div>
        </div>
        <div id="ar-panel" role="tabpanel" aria-labelledby={`ar-tab-${cur}`} className="fadein" key={cur}>
          <TabProblems d={d} tab={cur} ld={ld} />
          {cur === "groups" && <UnitsTab d={d} go={go} />}
          {cur === "capacity" && <CapacityTab d={d} ld={ld} />}
          {cur === "capacity" && (pm || pf) && <DellCapacity array={d.Name} />}
          {cur === "groups" && pm && <><SloList array={d.Name} /><SloCompliance array={d.Name} /></>}
          {cur === "frontend" && pf && <PflexState system={d.Name} />}
          {cur === "frontend" && <><PortLoad ld={ld} platform={d.Platform} />{d.Platform !== "ontap" || ld.ports == null ? <FrontEndTab d={d} pick={pickPort} /> : <details className="ar-conn" open={!!pickPort}><summary>Where each LIF logs in to the fabric ({num(d.FEPorts.length)})</summary><FrontEndTab d={d} pick={pickPort} /></details>}</>}
          {cur === "nodes" && d.NetApp && <NetAppBox h={d.NetApp} cluster={d.Name} />}
          {cur === "nodes" && <NetAppPressure cluster={d.Name} />}
          {cur === "replication" && <ReplTab d={d} />}
          {cur === "hosts" && <HostsTab d={d} />}
          {cur === "changes" && <ChangesTab d={d} />}
        </div>
      </section>
      {d.Errors.length > 0 && <p className="note warn">Partly read: <ErrText list={d.Errors} /></p>}
    </div>
  );
}

/** VAST CNodes and DNodes whose state is not a working one. */
const vastDown = (d: ArrayPageResp) => d.FEPorts.filter((p) => !!p.State && !/^(active|activating|running|online|ok|healthy|up|enabled)$/i.test(p.State)).length;

/** " · 2 snapshots": PowerFlex snapshots are restore points, counted apart from the LUNs. */
export const snapWord = (d: { Snapshots?: number }) => (d.Snapshots ? ` · ${num(d.Snapshots)} snapshot${d.Snapshots === 1 ? "" : "s"}` : "");

/** "2 suspended", "1 lagging", "2 suspended, 1 lagging". */
/** The array's own load over time (audit F30): total IOPS, MB/s and read/write latency weighted by I/O,
 *  with the usual range shaded (GET /api/obj/array, internal/api/obj_totals.go). */
function ArrayPerf({ name, platform }: { name: string; platform: string }) {
  const [rng, setRng] = useChartRange();
  return <ObjTotals kind="array" params={{ platform, name }} range={rng} title="Performance"
    note={platform === "powermax" ? "Every storage group together: reads, writes, MB/s, and response time weighted by each group's I/O. Shaded: the usual range of the 7 days before."
      : platform === "ontap" ? "Every volume together: IOPS, MB/s, and latency weighted by each volume's IOPS. Shaded: the usual range of the 7 days before."
      : "Every pool together: IOPS, and MB/s and latency of its volumes weighted by their IOPS. Shaded: the usual range of the 7 days before."}
    tools={<RangePicker value={rng} onChange={setRng} />} />;
}

function replWords(d: ArrayPageResp): string {
  const bad = d.Repl.filter((r) => r.Severity !== "ok");
  const st = bad.filter(stopped).length, lag = bad.length - st;
  return [st && `${num(st)} ${d.Platform === "ontap" ? "broken" : "suspended"}`, lag && `${num(lag)} lagging`].filter(Boolean).join(", ") || "in trouble";
}

/** Health in one line: its top reasons, each opening the tab (or page) that shows it. */
function Reasons({ d, go }: { d: ArrayPageResp; go: (k: string) => void }) {
  const ds = [...(d.Health?.Deductions ?? [])].sort((a, b) => b.Points - a.Points);
  type R = { text: string; tone: string; tab?: string; href?: string };
  let rs: R[] = ds.slice(0, 3).map((x) => {
    const t = reasonTab(x, d.Platform);
    return { text: x.Title, tone: x.Severity === "info" ? "" : x.Severity, tab: t || undefined, href: t ? undefined : x.Link || undefined };
  });
  if (!d.Health) {
    // No score yet: say what the page itself sees.
    rs = ([
      d.Slow ? { text: sOf(d.Slow, `slow ${unitWord[d.Platform][0]}`), tone: "crit", tab: "groups" } : null,
      d.ReplCrit + d.ReplWarn ? { text: `replication: ${replWords(d)}`, tone: d.ReplCrit ? "crit" : "warn", tab: "replication" } : null,
      d.DaysLeft != null && d.DaysLeft < 90 ? { text: `full in ${fmtDays(d.DaysLeft)}`, tone: daysTone(d.DaysLeft), tab: "capacity" } : null,
    ] as (R | null)[]).filter((x): x is R => !!x);
  }
  const more = ds.length - rs.length;
  return (
    <p className="ar-why">
      {rs.length === 0 ? <span className="muted">{d.Health ? "No open issue." : "Health score not computed yet; nothing slow, stopped or filling up."}</span> : (
        <>
          <span className="muted">Why:</span>
          {rs.map((r, i) => (
            <span key={i} className="ar-reason">
              {r.tab ? <button type="button" className={`linkish ${r.tone}`} onClick={() => go(r.tab!)}>{r.text}</button>
                : r.href ? <Link className={r.tone || undefined} to={r.href}>{r.text}</Link> : <span className={r.tone || undefined}>{r.text}</span>}
            </span>
          ))}
          {more > 0 && <Link className="more" to={`/health?kind=${arrayHealthKind[d.Platform]}&q=${enc(d.Name)}&open=${enc(d.Name)}`}>{num(more)} more</Link>}
        </>
      )}
    </p>
  );
}

/** One line in a tab that does not apply to this platform, so every array has the same tabs. */
const NotHere = ({ children }: { children: ReactNode }) => <div className="pb note ar-na">{children}</div>;

/** Trident names a FlexVol after its PV: trident_pvc_<uuid with _> holds PV pvc-<uuid>. */
function tridentPV(id: string): string {
  const m = /trident_(pvc_[0-9a-f]{8}_[0-9a-f]{4}_[0-9a-f]{4}_[0-9a-f]{4}_[0-9a-f]{12})/i.exec(id);
  return m ? m[1].replace(/_/g, "-") : "";
}

function UnitsTab({ d, go }: { d: ArrayPageResp; go: (k: string) => void }) {
  const [uw, Uw] = unitWord[d.Platform];
  const [{ uq, usort }, set] = useUrlState({ uq: "", usort: "" });
  const [all, setAll] = useState(false);
  const rows = useMemo(() => {
    const t = uq.trim().toLowerCase();
    const r = t ? d.Units.filter((u) => `${u.ID} ${u.Pool ?? ""}`.toLowerCase().includes(t)) : d.Units;
    return sortRows(r, usort, {
      id: (u) => u.ID.toLowerCase(), pool: (u) => u.Pool || undefined, luns: (u) => u.Volumes || undefined, size: (u) => u.Bytes || undefined,
      hosts: (u) => u.Hosts || undefined, lat: (u) => u.Now ?? undefined, iops: (u) => u.IOPS ?? undefined,
    });
  }, [d.Units, uq, usort]);
  if (d.UnitsTotal === 0) return <NotHere>No {uw}s known on this {sysWord(d.Platform)}.</NotHere>;
  // A system the metrics know and the topology does not (NetApp without Harvest's labels): latency only.
  const inv = d.Units.some((u) => u.Bytes || u.Hosts || u.Pool);
  const pool = !inv ? "" : d.Platform === "powerflex" ? "Pool" : d.Platform === "ontap" ? "Aggregate" : d.Platform === "vast" ? "View / protocols" : "";
  const lunCol = inv && d.Platform !== "powerflex";
  const shown = all ? rows : rows.slice(0, UNITS_SHOWN);
  const pvs = d.Platform === "ontap" && d.Units.some((u) => tridentPV(u.ID));
  const th = (id: string, label: string, first: "" | "-" = "-", cls = "n") => <SortTh id={id} sort={usort} onSort={(v) => set({ usort: v })} first={first} className={cls || undefined}>{label}</SortTh>;
  return (
    <>
      {!inv && (
        <div className="pb note ar-inv">
          {Uw} from metrics only: no size, {d.Platform === "ontap" ? "aggregate" : "pool"} or hosts until the {arrayPlatformName[d.Platform]} inventory is read. <Link className="more" to="/sources">Sources</Link>
        </div>
      )}
      <div className="st-bar ar-ubar">
        <FilterInput className="inp st-q" type="search" placeholder={`Find a ${uw}${pool ? ` or ${pool.toLowerCase()}` : ""}${pvs ? " (pvc id too)" : ""}`} aria-label={`Find a ${uw}`} value={uq} onCommit={(v) => set({ uq: v })} />
        {usort && <button type="button" className="lnk" onClick={() => set({ usort: "" })}>Slow first</button>}
        <span className="note st-push">{uq ? `${num(rows.length)} match` : `${num(d.UnitsTotal)} ${uw}s${snapWord(d)}`}{d.Units.length < d.UnitsTotal ? `, first ${num(d.Units.length)} searched` : ""}</span>
      </div>
      <div className="scroll">
        <table className="st-tbl st-1l ar-units">
          <thead>
            <tr>
              {th("id", Uw.replace(/s$/, ""), "", "")}{pool && th("pool", pool, "", "")}
              {lunCol && th("luns", "LUNs")}
              {inv && <>{th("size", d.Platform === "powermax" ? "Provisioned" : "Size")}{th("hosts", d.Platform === "powerflex" ? "SDCs" : "Hosts")}</>}{th("lat", "Write latency now")}{th("iops", "IOPS")}
            </tr>
          </thead>
          <tbody>
            {shown.map((u) => {
              const pv = d.Platform === "ontap" ? tridentPV(u.ID) : "";
              return (
                <tr key={u.ID} className={u.Slow ? "ar-hot" : undefined}>
                  <td className="mono" title={u.ID}>
                    {d.Platform === "ontap" && u.ID.includes("/")
                      ? <Link to={objLink("netapp-volume", { cluster: d.Name, svm: u.ID.split("/")[0], volume: u.ID.split("/").slice(1).join("/") })} title={`Open volume ${u.ID}: QoS, numbers, its LUNs, datastores and VMs`}>{u.ID}</Link>
                      : <Link to={dellUnitHref(d.Platform, d.Name, u.ID, d.Platform === "vast" && u.Volumes === 0) || unitLunsHref(d.Platform, d.Name, u.ID)} title={dellUnitHref(d.Platform, d.Name, u.ID) ? `Open ${u.ID}` : `LUNs in ${u.ID}`}>{u.ID}</Link>}
                    {u.Slow && <span className="tag crit ar-tag">slow</span>}
                    {pv && <Link className="more ar-pv" to={`/ocp${qs({ backend: "ontap", q: pv })}`} title={`OpenShift PV ${pv}`}>PVC</Link>}
                    {u.NClaims ? <Link className="more ar-pv" to={`/ocp${qs({ backend: "vast", q: (u.Claims?.[0] ?? "").split("/").pop() ?? "" })}`}
                      title={`OpenShift ${u.NClaims > 1 ? `claims (${u.NClaims})` : "claim"}: ${(u.Claims ?? []).join(", ")}${u.NClaims > 3 ? ", …" : ""}`}>{u.NClaims > 1 ? `${u.NClaims} PVCs` : "PVC"}</Link> : null}
                  </td>
                  {pool && <td>{u.Pool && d.Platform === "ontap" ? <Link to={objLink("netapp-aggr", { cluster: d.Name, aggr: u.Pool })} title={`Open aggregate ${u.Pool}`}>{u.Pool}</Link> : u.Pool ? (dellPoolHref(d.Platform, d.Name, u.Pool) ? <Link to={dellPoolHref(d.Platform, d.Name, u.Pool)}>{u.Pool}</Link> : u.Pool) : <span className="muted">–</span>}</td>}
                  {lunCol && <td className="n">{u.Volumes ? num(u.Volumes) : <span className="muted">–</span>}</td>}
                  {inv && <><td className="n">{bytes(u.Bytes) || <span className="muted">–</span>}</td>
                  <td className="n">{u.Hosts ? <button type="button" className="linkish ar-num" onClick={() => go("hosts")} title={d.Platform === "powerflex" ? "SDCs this volume is mapped to" : "Hosts that use this array"}>{num(u.Hosts)}</button> : <span className="muted" title={d.NoNAA ? "Not known: Harvest gives these LUNs no serial" : d.Platform === "powerflex" ? "Mapped to no SDC" : undefined}>{d.NoNAA ? "?" : "–"}</span>}</td></>}
                  <td className="n"><Lat now={u.Now} normal={u.Normal} /></td>
                  <td className="n">{u.IOPS != null ? iopsShort(u.IOPS) : <span className="muted">–</span>}</td>
                </tr>
              );
            })}
            {shown.length === 0 && <tr><td colSpan={7} className="note">No {uw} matches.</td></tr>}
          </tbody>
          {rows.length > 1 && (() => {
            // Over every matching row, not only the ones shown.
            const sum = (f: (u: (typeof rows)[number]) => number | null | undefined) => rows.reduce((a, u) => a + (f(u) ?? 0), 0);
            const worst = rows.reduce<number | null>((a, u) => (u.Now != null && (a == null || u.Now > a) ? u.Now : a), null);
            const cascade = d.Platform === "powermax" ? "Sum of the rows: a device in a parent and a child group counts in both. The SRP page (Capacity) totals each device once, against its subscribed capacity." : "Sum of the rows";
            return (
              <tfoot>
                <tr className="ob-total">
                  <td><b>Total, all {num(rows.length)}</b></td>{pool && <td />}
                  {lunCol && <td className="n"><b>{num(sum((u) => u.Volumes))}</b></td>}
                  {inv && <><td className="n" title={cascade}><b>{bytes(sum((u) => u.Bytes))}</b></td><td /></>}
                  <td className="n" title="The slowest row, not a sum"><small className="muted">max </small><b>{worst != null ? ms(worst) : "–"}</b></td>
                  <td className="n" title={d.Platform === "powermax" ? "Sum of the rows: a parent group's IOPS include its children's, so cascaded groups count twice" : "Sum of the rows"}><b>{iopsShort(sum((u) => u.IOPS))}</b></td>
                </tr>
              </tfoot>
            );
          })()}
        </table>
      </div>
      <div className="st-foot">
        <span>{num(shown.length)} of {num(uq ? rows.length : d.UnitsTotal)} {uw}s{usort ? "" : ", slow first, then furthest from normal"}{d.Units.some((u) => u.Normal != null) ? "" : "; no 4-week normal yet, so slow means over the latency limit"}</span>
        {!all && rows.length > shown.length && <button type="button" className="btn xs" onClick={() => setAll(true)}>Show {num(rows.length)}</button>}
      </div>
    </>
  );
}

function CapacityTab({ d, ld }: { d: ArrayPageResp; ld: Load }) {
  if (d.PoolList.length === 0 && !ld.pools?.Rows?.length) return <NotHere>No pool capacity read for this {sysWord(d.Platform)}.</NotHere>;
  const word = d.Platform === "powermax" ? "SRP" : d.Platform === "ontap" ? "Aggregate" : d.Platform === "vast" ? "Space" : "Pool";
  return (
    <>
      <div className="scroll">
        <table className="st-tbl st-1l">
          <thead><tr><th>{word}</th><th>Used</th><th className="n">Free</th>{d.Platform === "powermax" && <th className="n">Subscribed</th>}<th className="n">Growth / day</th><th className="n">Full in</th><th>How busy</th><th /></tr></thead>
          <tbody>
            {d.PoolList.map((p) => (
              <tr key={p.Name} className={ld.byPool.get(p.Name)?.Tone === "crit" || daysTone(p.DaysLeft) === "crit" ? "ar-hot" : undefined}>
                <td className="mono">{d.Platform === "ontap" ? <Link to={objLink("netapp-aggr", { cluster: d.Name, aggr: p.Name })} title={`Open aggregate ${p.Name}: how busy it is, its volumes and who is noisy`}>{p.Name}</Link> : dellPoolHref(d.Platform, p.Array, p.Name) ? <Link to={dellPoolHref(d.Platform, p.Array, p.Name)}>{p.Name}</Link> : p.Name}</td>
                <td><UsedBar used={p.Used} total={p.Total} /></td>
                <td className="n">{p.Total > 0 ? bytes(p.Total - p.Used) : "–"}</td>
                {d.Platform === "powermax" && <td className="n">{p.Subscribed && p.Total ? `${Math.round((p.Subscribed / p.Total) * 100)}%` : p.Subscribed == null ? "not read" : "–"}</td>}
                <td className="n">{p.New || p.Stale ? <span className="muted">–</span> : p.GrowthPerDay > 0 ? bytes(p.GrowthPerDay) : <span className="muted">flat</span>}</td>
                <td className={`n ${daysTone(p.DaysLeft)}`}><Days d={p.DaysLeft} young={p.New || p.Stale} /></td>
                <td><PoolBusy r={ld.byPool.get(p.Name)} /></td>
                <td className="n ar-poolacts">
                  <Link className="more" to={`/capacity${qs({ platform: p.Platform, pool: `${p.Platform}/${p.Array}/${p.Name}` })}`} title="Used per day and the date it is full">Forecast</Link>
                  <Link className="more" to={d.Platform === "powermax" ? `/capacity${qs({ view: "groups", array: p.Array })}` : `${arrayHref(p.Array, "groups")}&${qs({ uq: p.Name, usort: "-size" }).slice(1)}`}
                    title={d.Platform === "powermax" ? "What fills it: the storage groups on this array, biggest first" : `What fills it: the volumes on ${p.Name}, largest first`}>What fills it</Link>
                  <Link className="more" to={`/reclaim${qs({ where: p.Array })}`} title={`Reclaim candidates on this ${sysWord(d.Platform)}: unused LUNs, empty datastores, unmapped volumes`}>Reclaim</Link>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <div className="st-foot"><span>Used: space written in the pool (daily high over 90 days); the date is a straight-line fit and needs 7 days of history.{d.Platform === "powermax" ? " Subscribed: space given to LUNs, as a share of the pool (over 100% is thin overcommit)." : ""} 1 TB = 1024 GB.</span><Link className="more" to={`/capacity${qs({ platform: d.Platform })}`}>Capacity page</Link></div>
    </>
  );
}

/** The MDS switch port a front-end port logs in to, linking to that port on the switch page. */
function SwitchPortLink({ sw, port, fabric }: { sw?: string; port?: string; fabric?: string }) {
  if (!sw) return <span className="muted" title="No fabric login seen for this WWPN on a polled switch">not logged in</span>;
  return (
    <>
      <Link to={`/fabric/${enc(sw)}${qs({ port })}`} title={`Port ${port} on ${sw}`}>{sw} <span className="mono">{port}</span></Link>
      {fabric && <span className={`ar-fab ${fabric === "B" ? "lane-b" : "lane-a"}`}>{fabric}</span>}
    </>
  );
}

function FrontEndTab({ d, pick = "" }: { d: ArrayPageResp; pick?: string }) {
  if (d.Platform === "vast") {
    return d.FEPorts.length === 0 ? <NotHere>No CNodes or DNodes known on this cluster.</NotHere> : (
      <div className="scroll">
        <table className="st-tbl st-1l">
          <thead><tr><th>Node</th><th>Kind and box</th><th>State</th></tr></thead>
          <tbody>
            {d.FEPorts.map((p) => {
              const bad = !!p.State && !/^(active|activating|running|online|ok|healthy|up|enabled)$/i.test(p.State);
              return (
                <tr key={`${p.Director}/${p.Port}`} className={bad ? "ar-hot" : undefined}>
                  <td className="mono">{p.Port}</td>
                  <td>{p.Director || <span className="muted">–</span>}</td>
                  <td>{p.State ? <span className={bad ? "tag crit" : "muted"}>{p.State}</span> : <span className="muted">–</span>}</td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
    );
  }
  if (d.Platform === "powerflex") {
    return d.FEPorts.length === 0 ? <NotHere>No storage servers (SDS) known on this system.</NotHere> : (
      <div className="scroll">
        <table className="st-tbl st-1l">
          <thead><tr><th>Storage server (SDS)</th><th>State</th><th>Protection domain</th><th /></tr></thead>
          <tbody>
            {d.FEPorts.map((p) => {
              const bad = !!p.State && !/normal|connected/i.test(p.State);
              return (
                <tr key={p.Port} className={bad ? "ar-hot" : undefined}>
                  <td className="mono"><Link to={pflexSDSHref(d.Name, p.Port)}>{p.Port}</Link></td>
                  <td>{p.State ? <span className={bad ? "tag crit" : "muted"}>{p.State}</span> : <span className="muted">–</span>}</td>
                  <td>{p.Director ? <Link to={objectHref("pd", { system: d.Name, pd: p.Director })}>{p.Director}</Link> : <span className="muted">–</span>}</td>
                  <td className="n"><Link className="more" to={`/impact${qs({ kind: "sds", value: `${d.Name}/${p.Port}` })}`}>Impact if down</Link></td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
    );
  }
  if (d.FEPorts.length === 0) {
    return <NotHere>{d.Platform === "ontap" ? "No FC LIFs known for this cluster (Harvest's fc_lif labels not read)." : "No front-end ports known for this array."}</NotHere>;
  }
  const logged = d.FEPorts.filter((p) => p.Switch).length;
  return (
    <>
      {d.Platform === "powermax" && d.Directors.length > 0 && (
        <div className="pb ar-dirs">
          {d.Directors.map((x) => (
            <div key={x.ID} className={`ar-dir ${busyTone(x.Busy)}`} title={`${x.ID}: ${pct(x.Busy)} busy, queue ${pct(x.Queue)}, ${sOf(x.Ports, "port")}`}>
              <Link className="mono" to={pmaxDirHref(d.Name, x.ID)} title={`Director ${x.ID}: its ports, load and the groups it serves`}>{x.ID}</Link>
              <span className="ar-bar"><i style={{ width: `${Math.min(100, x.Busy ?? 0)}%` }} /></span>
              <b>{pct(x.Busy)}</b><small>queue {pct(x.Queue)}</small>
            </div>
          ))}
        </div>
      )}
      <div className="scroll">
        <table className="st-tbl st-1l ar-fe">
          <thead>
            <tr>
              <th>{d.Platform === "ontap" ? "LIF" : "Port"}</th><th>{d.Platform === "ontap" ? "Home node" : "Director"}</th>
              {d.Platform === "powermax" ? <th className="n">Busy</th> : <th>State</th>}
              <th>Logs in to (MDS port)</th><th>WWPN</th>{d.Platform === "powermax" && <th />}
            </tr>
          </thead>
          <tbody>
            {d.FEPorts.map((p, i) => (
              // ?port=FA-3D:4 (a link that names one port): that row is marked and scrolled to.
              <tr key={`${p.Port}|${p.Switch}|${p.SwPort}|${i}`} className={[busyTone(p.Busy) === "crit" ? "ar-hot" : "", pick && pick === p.Port ? "ar-pick" : ""].filter(Boolean).join(" ") || undefined}
                ref={pick && pick === p.Port ? (el) => el?.scrollIntoView({ block: "center" }) : undefined} aria-current={pick && pick === p.Port ? "true" : undefined}>
                <td className="mono">{d.Platform === "powermax" ? <Link to={pmaxPortHref(d.Name, p.Port)}>{p.Port}</Link> : d.Platform === "ontap" && p.WWPN ? <Link to={naLIFHref(p.WWPN)}>{p.Port}</Link> : p.Port}</td>
                <td className="mono">{d.Platform === "powermax" && p.Director ? <Link to={pmaxDirHref(d.Name, p.Director)}>{p.Director}</Link> : p.Director && d.Platform === "ontap" ? <Link to={objLink("netapp-node", { cluster: d.Name, node: p.Director })} title={`Open node ${p.Director}`}>{p.Director}</Link> : p.Director || <span className="muted">–</span>}</td>
                {d.Platform === "powermax" ? <td className={`n ${busyTone(p.Busy)}`}>{pct(p.Busy)}</td> : <td>{p.State || <span className="muted">–</span>}</td>}
                <td><SwitchPortLink sw={p.Switch} port={p.SwPort} fabric={p.Fabric} /></td>
                <td className="mono muted">{p.WWPN}</td>
                {d.Platform === "powermax" && <td className="n"><Link className="more" to={`/impact${qs({ kind: "arrayport", value: `${d.Name}/${p.Port}` })}`}>Impact if down</Link></td>}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <div className="st-foot"><span>{num(logged)} of {num(d.FEPorts.length)} {d.Platform === "ontap" ? "LIFs" : "ports"} seen logged in to a polled MDS switch; busy is the last 15 minutes.</span></div>
    </>
  );
}

const replTag: Record<ReplItem["Severity"], string> = { crit: "crit", warn: "warn", ok: "ok" };

/** Lag for people: seconds, minutes or hours; a stopped pair says since when instead of "–". */
function lagText(r: ReplItem, since?: number): ReactNode {
  if (r.Severity !== "ok" && stopped(r)) {
    const what = (r.State || r.Problem || "stopped").toLowerCase();
    return since ? <span className={r.Severity} title="First sample in this state in the last 7 days">{what} since {fmtWhen(since * 1000)}</span> : <span className={r.Severity}>{what}</span>;
  }
  if (r.LagSec == null) return <span className="muted">–</span>;
  const s = r.LagSec;
  return s < 120 ? `${num(Math.round(s))} s` : s < 7200 ? `${num(Math.round(s / 60))} min` : `${(s / 3600).toFixed(1)} h`;
}

function ReplTab({ d }: { d: ArrayPageResp }) {
  if (d.Platform === "vast") {
    return <NotHere>VAST replication is not read: SANset reads the cluster, its views, quotas, block volumes and hosts.</NotHere>;
  }
  if (d.Platform === "powerflex") {
    return <NotHere>PowerFlex replication is not read: SANset polls the PowerFlex gateway for volumes, pools and storage servers only.</NotHere>;
  }
  const rows = [...d.Repl].sort((a, b) => ["crit", "warn", "ok"].indexOf(a.Severity) - ["crit", "warn", "ok"].indexOf(b.Severity));
  if (rows.length === 0) return <NotHere>No {d.Platform === "ontap" ? "SnapMirror relationship" : "SRDF group"} on this {sysWord(d.Platform)}.</NotHere>;
  return (
    <>
      <div className="scroll">
        <table className="st-tbl st-1l ar-repl">
          <thead><tr><th>State</th><th>{d.Platform === "ontap" ? "Destination" : "Storage group"}</th><th>{d.Platform === "ontap" ? "Source" : "Other side"}</th><th>Mode</th><th className="n">Lag</th><th>What</th></tr></thead>
          <tbody>
            {rows.map((r, i) => {
              const local = r.System === d.Name;
              const other = r.Kind === "srdf" ? (local ? r.Remote : r.System) : r.Source;
              return (
                <tr key={`${r.System}|${r.Object}|${r.Group}|${i}`} className={r.Severity === "crit" ? "ar-hot" : undefined}>
                  <td><span className={`tag ${replTag[r.Severity]}`}>{r.Problem || "ok"}</span></td>
                  <td className="mono">{r.Kind === "srdf" ? <Link to={objectHref("sg", { array: r.System, sg: r.Object })}>{r.Object}</Link> : r.Object}
                    {r.Kind === "srdf" && <span className="sub">{local ? "R1 here" : "R2 here"}{r.Group ? ` · RDF group ${r.Group}` : ""}</span>}</td>
                  <td>{r.Kind === "srdf" && other ? <Link to={arrayHref(other, undefined, "powermax")}>{arrayLabel(other)}</Link> : other || <span className="muted">–</span>}</td>
                  <td>{r.Mode || r.Schedule || <span className="muted">–</span>}</td>
                  <td className="n">{lagText(r, d.ReplSince?.[r.Object])}</td>
                  <td className="ar-what"><span title={r.Text}>{r.Text}</span></td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
      <div className="st-foot"><span>{num(rows.length)} {d.Platform === "ontap" ? "relationships" : "replicated groups"}, problems first</span><Link className="more" to={`/replication${qs({ q: d.Name, show: "all" })}`}>Replication page</Link></div>
    </>
  );
}

const HOSTS_SHOWN = 25;

function HostsTab({ d }: { d: ArrayPageResp }) {
  // PowerFlex: its hosts are its SDCs (an SDC is an ESXi host, an OpenShift node or another host).
  if (d.Platform === "powerflex") return d.SDCs?.length ? <SDCList sdcs={d.SDCs} system={d.Name} /> : <NotHere>No SDC is mapped to this PowerFlex system, or its SDC list was not read.</NotHere>;
  return <>{d.Platform === "powermax" && d.MaskingViews?.length ? <MaskingViews d={d} /> : null}<HostsLists d={d} /></>;
}

/** PowerMax: initiator groups and their masking views, each name opening its page (PG: the masking view lists its ports). */
function MaskingViews({ d }: { d: ArrayPageResp }) {
  const [all, setAll] = useState(false);
  const mv = d.MaskingViews ?? [];
  const shown = all ? mv : mv.slice(0, HOSTS_SHOWN);
  return (
    <div className="ar-sdcs">
      <div className="ar-sub"><h3>Initiator groups and masking views</h3><span className="note">{num(new Set(mv.map((x) => x.IG)).size)} initiator groups, {num(mv.length)} masking views</span></div>
      <div className="scroll">
        <table className="st-tbl st-1l">
          <thead><tr><th>Initiator group</th><th>Masking view</th><th>Storage group</th><th>Port group</th></tr></thead>
          <tbody>
            {shown.map((x) => (
              <tr key={x.Name}>
                <td>{objectHref("ig", { array: d.Name, ig: x.IG }) ? <Link to={objectHref("ig", { array: d.Name, ig: x.IG })}>{x.IG}</Link> : <span className="muted">–</span>}</td>
                <td><Link to={objectHref("mview", { array: d.Name, name: x.Name })}>{x.Name}</Link></td>
                <td>{objectHref("sg", { array: d.Name, sg: x.SG }) ? <Link to={objectHref("sg", { array: d.Name, sg: x.SG })}>{x.SG}</Link> : <span className="muted">–</span>}</td>
                <td title="Its ports are listed on the masking view's page">{x.PG || <span className="muted">–</span>}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {!all && mv.length > shown.length && <div className="st-foot"><span>{num(shown.length)} of {num(mv.length)}</span><button type="button" className="btn xs" onClick={() => setAll(true)}>Show all {num(mv.length)}</button></div>}
    </div>
  );
}

/** "12 ESXi, 30 OpenShift, 2 not matched", for the Hosts tile. */
function sdcSummary(sdcs: ArraySDC[]): string {
  if (!sdcs.length) return "no SDC mapped";
  const esx = sdcs.filter((s) => s.Host).length, ocp = sdcs.filter((s) => !s.Host && s.OCPNode).length, other = sdcs.length - esx - ocp;
  return [esx && `${num(esx)} ESXi`, ocp && `${num(ocp)} OpenShift`, other && `${num(other)} other`].filter(Boolean).join(", ");
}

const sdcOk = (s: string) => !s || /^connected$/i.test(s);

/** PowerFlex: every SDC (the PowerFlex driver on a host) and the ESXi host or OpenShift node it is. */
function SDCList({ sdcs, system }: { sdcs: ArraySDC[]; system: string }) {
  const [all, setAll] = useState(false);
  const shown = all ? sdcs : sdcs.slice(0, HOSTS_SHOWN);
  const none = sdcs.filter((s) => !s.Host && !s.OCPNode).length;
  const down = sdcs.filter((s) => !sdcOk(s.State)).length;
  return (
    <div className="ar-sdcs">
      <div className="ar-sub"><h3><Term k="sdc">SDCs</Term> connected</h3>
        <span className="note">{num(sdcs.length)}{down ? `, ${num(down)} not connected` : ""}{none ? `, ${num(none)} not matched to an ESXi host or OpenShift node` : ""}</span></div>
      <div className="scroll">
        <table className="st-tbl st-1l">
          <thead><tr><th>SDC</th><th>Host or node</th><th>IP</th><th>State</th><th>Version</th><th className="n" title="Volumes mapped to this SDC">Volumes</th></tr></thead>
          <tbody>
            {shown.map((s) => (
              <tr key={s.ID}>
                <td title={s.GUID ? `GUID ${s.GUID}, id ${s.ID}` : `id ${s.ID}`}>{s.Name ? <Link to={pflexSDCHref(system, s.Name)}>{s.Name}</Link> : s.ID}{s.OS && <span className="muted"> {s.OS}</span>}</td>
                <td>{s.Host ? <><Link to={`/hosts/${enc(s.VC)}/${enc(s.Host)}`}>{s.Host}</Link> <span className="muted" title={`matched by ${s.How}`}>{s.VC}</span></>
                  : s.OCPNode ? <><Link to={`/ocp${qs({ cluster: s.OCPCluster })}`} title={`OpenShift node, matched by ${s.How}`}>{s.OCPNode}</Link> <span className="muted">OpenShift {s.OCPCluster}</span></>
                  : <span className="muted" title="Not matched to an ESXi host or OpenShift node SANset reads (control device, name, IP, CSI node id or mapped volumes): another host">other host</span>}</td>
                <td>{s.IPs || <span className="muted">–</span>}</td>
                <td className={sdcOk(s.State) ? undefined : "crit"}>{s.State || <span className="muted">–</span>}</td>
                <td>{s.Version || <span className="muted">–</span>}</td>
                <td className="n">{num(s.Volumes)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {!all && sdcs.length > shown.length && <div className="st-foot"><span>{num(shown.length)} of {num(sdcs.length)}</span><button type="button" className="btn xs" onClick={() => setAll(true)}>Show all {num(sdcs.length)}</button></div>}
      <p className="note">PowerFlex reports no I/O per SDC through its REST API here; volume and pool numbers are on the other tabs.</p>
    </div>
  );
}

function HostsLists({ d }: { d: ArrayPageResp }) {
  const [all, setAll] = useState(false);
  if (d.HostsTotal === 0 && d.NoNAA) return <NotHere>Hosts not known: Harvest gives {num(d.NoNAA)} of this cluster's LUNs no serial, so SANset cannot match them to ESXi devices. Add sanset_lun_serial.yaml (docs/vendor/harvest.md).</NotHere>;
  if (d.HostsTotal === 0) return <NotHere>No ESXi host sees a LUN of this {sysWord(d.Platform)}.</NotHere>;
  const hosts = all ? d.Hosts : d.Hosts.slice(0, HOSTS_SHOWN);
  return (
    <div className="ar-hosts">
      <div>
        <div className="ar-sub"><h3>Clusters</h3><span className="note">{sOf(d.Clusters.length, "cluster")}</span></div>
        <div className="scroll">
          <table className="st-tbl st-1l">
            <thead><tr><th>Cluster</th><th className="n">Hosts</th><th className="n" title="LUNs of this array the cluster's busiest host sees">LUNs</th></tr></thead>
            <tbody>
              {d.Clusters.map((c) => (
                <tr key={`${c.VC ?? ""}/${c.Cluster}`}>
                  <td>{c.Cluster ? <Link to={`/vms${qs({ vc: c.VC, cluster: c.Cluster })}`}>{c.Cluster}</Link> : <span className="muted">no cluster</span>}{c.VC && <span className="muted"> {c.VC}</span>}</td>
                  <td className="n">{num(c.Hosts)}</td><td className="n">{num(c.LUNs)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>
      <div>
        <div className="ar-sub"><h3>ESXi hosts</h3><span className="note">{num(d.HostsTotal)}, most LUNs first</span></div>
        <div className="scroll">
          <table className="st-tbl st-1l">
            <thead><tr><th>Host</th><th>Cluster</th><th className="n">LUNs here</th></tr></thead>
            <tbody>
              {hosts.map((h) => (
                <tr key={`${h.VC}/${h.Host}`}>
                  <td><Link to={`/hosts/${enc(h.VC)}/${enc(h.Host)}`}>{h.Host}</Link> <span className="muted">{h.VC}</span></td>
                  <td>{h.Cluster || <span className="muted">–</span>}</td>
                  <td className="n">{num(h.LUNs)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        {!all && d.Hosts.length > hosts.length && <div className="st-foot"><span>{num(hosts.length)} of {num(d.HostsTotal)}</span><button type="button" className="btn xs" onClick={() => setAll(true)}>Show {num(d.Hosts.length)}</button></div>}
      </div>
    </div>
  );
}

/** Changes: PowerMax config and LUN changes, NetApp events (EMS); PowerFlex records changes per volume. */
function ChangesTab({ d }: { d: ArrayPageResp }) {
  if (d.Platform === "vast") {
    return <NotHere>VAST changes are recorded per volume: <Link className="more" to={`/history${qs({ q: d.Name, since: "30d" })}`}>changes on {d.Name}</Link></NotHere>;
  }
  if (d.Platform === "powerflex") {
    return <NotHere>PowerFlex changes are recorded per volume, not per system: <Link className="more" to={`/history${qs({ kind: "powerflex", q: d.Name, since: "30d" })}`}>changes on {d.Name}</Link></NotHere>;
  }
  return <div className="ar-chg"><PathChanges related={`${d.Platform === "ontap" ? "ontap" : "array"}:${d.Name}`} what={title(d)} /></div>;
}

/** The page of an array or cluster a source lists but SANset could not read: why, since when, and what ESXi and OpenShift know of it. */
export function UnreadArrayPage({ d, tab, go }: { d: ArrayPageResp; tab: string; go: (k: string) => void }) {
  const u = d.NotRead!;
  const word = notReadWord(u);
  const cur = (TABS as readonly string[]).includes(tab) && tab !== "changes" ? tab : "hosts";
  const [, Uw] = unitWord[d.Platform];
  const label: Record<string, string> = { groups: Uw, capacity: "Capacity", frontend: d.Platform === "powerflex" ? "Storage servers" : d.Platform === "vast" ? "Nodes" : "Front end", replication: "Replication", hosts: "Hosts", changes: "Changes" };
  const none = (what: string) => <NotHere>{title(d)} is not read, so its {what} are not known (not none).</NotHere>;
  return (
    <div className="ar">
      <Link className="ar-back" to="/arrays">‹ Arrays</Link>
      <div className="ar-head">
        <h1>{title(d)}</h1>
        <span className="tag warn">not read</span>
        {d.Site && <span className="note">site {d.Site}</span>}
        <div className="ar-acts"><Link className="btn sm" to={`/luns${qs({ array: d.Name })}`}>LUNs</Link></div>
        <Link className="btn sm" to={`/arrays/${enc(d.Name)}/decommission${qs({ platform: d.Platform })}`}>Decommission check</Link>
      </div>
      <div className="pn pb ar-unreadbanner" role="status">
        <p><b>This {word} is not read.</b> {srcName(u.Source)} lists it, but SANset has no data from it: {u.Reason || notReadShort(u)}.</p>
        <p className="note">State: {u.State.replace(/_/g, " ")} · source {srcName(u.Source)}{u.Since ? ` · since ${fmtWhen(u.Since)}` : ""}.
          Its capacity, latency, groups, front end and replication are unknown, not zero. Below is what ESXi and OpenShift know of it.</p>
      </div>
      <section className="pn ar-tabs" aria-label={`About ${title(d)}`}>
        <div className="ph tabbed">
          <div className="tabs" role="tablist" aria-label={`About ${title(d)}`} onKeyDown={tabKeys(["groups", "capacity", "frontend", "replication", "hosts"], cur, go)}>
            {["groups", "capacity", "frontend", "replication", "hosts"].map((k) => (
              <button key={k} id={`ar-tab-${k}`} role="tab" type="button" aria-selected={cur === k} aria-controls="ar-panel" tabIndex={cur === k ? 0 : -1} onClick={() => go(k)}>{label[k]}</button>
            ))}
          </div>
        </div>
        <div id="ar-panel" role="tabpanel" aria-labelledby={`ar-tab-${cur}`} className="fadein" key={cur}>
          {cur === "groups" && none(unitWord[d.Platform][0] + "s")}
          {cur === "capacity" && none("pools and capacity")}
          {cur === "frontend" && none("front-end ports and directors")}
          {cur === "replication" && none("replication groups")}
          {cur === "hosts" && <UnreadKnown d={d} />}
        </div>
      </section>
    </div>
  );
}

/** What ESXi and OpenShift know: the devices that point at the unread array, and the hosts using them. */
function UnreadKnown({ d }: { d: ArrayPageResp }) {
  const luns = d.UnreadLUNs ?? [];
  const total = d.UnreadLUNsTotal ?? luns.length;
  return (
    <>
      <div className="pb note">{total ? `${sOf(total, "device")} seen by ESXi or OpenShift point at this ${notReadWord(d.NotRead!)}${d.HostsTotal ? `, used by ${sOf(d.HostsTotal, "ESXi host")}` : ""}.` : `No ESXi host or OpenShift volume points at this ${notReadWord(d.NotRead!)}.`}</div>
      {luns.length > 0 && (
        <div className="scroll">
          <table className="st-tbl st-1l ar-units">
            <thead><tr><th>Device</th><th>Used by</th><th className="n">Size</th><th className="n">Hosts</th></tr></thead>
            <tbody>
              {luns.map((l) => (
                <tr key={l.NAA}>
                  <td className="mono"><Link to={`/luns/${enc(l.NAA)}`}>{l.NAA}</Link></td>
                  <td>{l.DatastoreNames || l.Kind}</td>
                  <td className="n">{l.SizeBytes ? bytes(l.SizeBytes) : <span className="muted">–</span>}</td>
                  <td className="n">{l.Hosts ? num(l.Hosts) : <span className="muted">–</span>}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {total > luns.length && <div className="st-foot"><span>{num(luns.length)} of {num(total)} devices, most hosts first. <Link className="more" to={`/luns${qs({ array: d.Name })}`}>All in the LUN list</Link></span></div>}
      {d.HostsTotal > 0 && <HostsTab d={d} />}
    </>
  );
}

/** The array-load answer, ready for the tabs: busy pools by name, the ports table and heatmap. */
type Load = { pools?: ObjTable; ports?: ObjTable;
  byPool: Map<string, ObjRow>; busyPools: ObjRow[]; hotPorts: number; hotCrit: boolean; resp?: ObjPageResp };

function loadOf(r?: ObjPageResp): Load {
  const pools = r?.Tables?.find((t) => t.Key === "pools"), ports = r?.Tables?.find((t) => t.Key === "ports");
  const byPool = new Map<string, ObjRow>();
  for (const row of pools?.Rows ?? []) byPool.set(row.Cells[0]?.Text ?? "", row);
  const marked = (row: ObjRow) => row.Tone === "crit" || row.Cells.some((c) => c.Tone === "warn" || c.Tone === "crit");
  const busyPools = (pools?.Rows ?? []).filter(marked);
  // Hot physical ports and directors (a NetApp LIF shows its port's busy: not counted twice).
  const portRows = (ports?.Rows ?? []).filter((row) => !row.Cells.some((c) => c.Text === "NetApp FC LIF"));
  const hot = portRows.filter((row) => row.Cells.some((c, i) => ports!.Cols[i]?.Key === "busy" && (c.Tone === "warn" || c.Tone === "crit")));
  return { pools, ports, byPool, busyPools, hotPorts: hot.length, hotCrit: hot.some((row) => row.Tone === "crit"), resp: r };
}

/** A pool's load in one cell: why it is marked (headroom, disks, latency), or its numbers when calm. */
function PoolBusy({ r }: { r?: ObjRow }) {
  if (!r) return <span className="muted">–</span>;
  const [, head, disk, lat] = r.Cells;
  const why = r.Cells[r.Cells.length - 1];
  const href = r.Cells[0]?.Href;
  const calm = [head?.Num != null ? `headroom ${Math.round(head.Num)}%` : "", disk?.Num != null ? `disks ${Math.round(disk.Num)}%` : "", lat?.Num != null ? `worst ${ms(lat.Num)}` : ""].filter(Boolean).join(", ");
  const body = why?.Text ? <span className={why.Tone === "crit" ? "crit" : "warn"}><b>{why.Tone === "crit" ? "Busy" : "Watch"}:</b> {why.Text}</span> : <span className="muted">{calm || "–"}</span>;
  return href ? <Link to={href} title="Open it: how busy it is, its volumes and who is noisy" className="ar-plink">{body}</Link> : body;
}

/** The problems a tab shows, at its top: health reasons that belong to it, busy pools, hot ports. */
function TabProblems({ d, tab, ld }: { d: ArrayPageResp; tab: string; ld: Load }) {
  type L = { tone: string; text: string; href?: string };
  const lines: L[] = [];
  for (const x of d.Health?.Deductions ?? []) {
    if (reasonTab(x, d.Platform) !== tab || x.Severity === "info") continue;
    if (tab === "capacity" && ld.busyPools.length && /^stress_|^na_headroom$/.test(x.Rule)) continue; // the pool lines below say it with numbers
    if (tab === "frontend" && ld.hotPorts && /^stress_(port|director)$/.test(x.Rule)) continue;
    lines.push({ tone: x.Severity, text: x.Detail ? `${x.Title}: ${x.Detail}` : x.Title });
  }
  if (tab === "capacity") {
    for (const r of ld.busyPools.slice(0, 8)) {
      const why = r.Cells[r.Cells.length - 1];
      lines.push({ tone: r.Tone === "crit" ? "crit" : "warn", text: why?.Text ? `${r.Cells[0].Text} is busy: ${why.Text}` : `${r.Cells[0].Text}: off normal, see its numbers`, href: r.Cells[0].Href });
    }
    for (const p of d.PoolList) {
      if (p.Total > 0 && p.Used / p.Total >= 0.9 && !(d.Health?.Deductions ?? []).some((x) => x.Title.includes(p.Name)))
        lines.push({ tone: p.Used / p.Total >= 0.95 ? "crit" : "warn", text: `${p.Name} is ${Math.round((p.Used / p.Total) * 100)}% full`, href: d.Platform === "ontap" ? objLink("netapp-aggr", { cluster: d.Name, aggr: p.Name }) : dellPoolHref(d.Platform, p.Array, p.Name) || undefined });
    }
  }
  if (tab === "frontend") for (const p of ld.resp?.Problems ?? []) lines.push({ tone: p.Tone ?? "warn", text: p.Text, href: p.Href });
  if (!lines.length) return null;
  lines.sort((a, b) => (a.tone === "crit" ? 0 : 1) - (b.tone === "crit" ? 0 : 1));
  return (
    <ul className="ar-tprobs" aria-label="Problems on this tab">
      {lines.map((l, i) => (
        <li key={i} className={l.tone}><span className={`ar-dot ${l.tone}`} aria-hidden="true" />{l.text}{l.href && <> <Link to={l.href}>Open</Link></>}</li>
      ))}
    </ul>
  );
}

/** Front-end load: how busy every port is now and hour by hour over the last 24 hours. */
function PortLoad({ ld, platform }: { ld: Load; platform: ArrayPlatform }) {
  if (platform !== "ontap" && platform !== "powermax") return null;
  if (!ld.ports) return null;
  const heat = (ld.resp?.Series ?? []).filter((x) => x.Key === "heat");
  return (
    <div className="ar-pload">
      <MemberCharts sets={heat} />
      {(ld.ports.Rows?.length ?? 0) > 0 && <ObjTableView t={{ ...ld.ports, Title: platform === "ontap" ? "FC ports and LIFs, busiest first" : "Front-end ports and directors, busiest first" }} />}
    </div>
  );
}
