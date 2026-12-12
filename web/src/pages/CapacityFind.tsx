import "./storage.css";
import { ErrText } from "../components/ErrText";
import { useMemo, useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { createColumnHelper } from "@tanstack/react-table";
import { api, arrayHref, arrayLabel, bytes, enc, num, qs, type CapFind, type CapKind, type CapOverview, type CapRow, type Capacity } from "../api";
import { PagedTable } from "../components/PagedTable";
import { ListFilters, useVcOpts } from "../components/ListFilters";
import { Select } from "../components/Select";
import { Chips } from "../components/Chips";
import { trendNote } from "../captrend";
import { ArrayLink } from "../components/ArrayLink";
import { EstateTrend } from "./CapacityTrend";
import { hasPlatform, usePresent } from "../components/present";
import { ExportCSV } from "../components/ExportCSV";
import { ErrLine, Failed, Loading } from "../components/Status";
import { objectHref } from "../links";

// Capacity overview and search: one list over arrays, pools, storage groups, owners,
// datastores and datastore clusters (GET /api/capacity/find), filtered, sorted and paged on the server.

const kinds: [CapKind, string, string][] = [
  ["array", "Arrays", "array"], ["pool", "Pools", "pool"], ["group", "Storage groups", "storage group"],
  ["owner", "Owners", "owner"], ["datastore", "Datastores", "datastore"], ["dscluster", "Datastore clusters", "datastore cluster"],
  ["volume", "NetApp LUN volumes filling", "LUN volume"], ["quota", "VAST quotas near limit", "VAST quota"],
];
const kindWord = Object.fromEntries(kinds.map(([k, , w]) => [k, w])) as Record<CapKind, string>;
const platformName: Record<string, string> = { powermax: "PowerMax", ontap: "NetApp", powerflex: "PowerFlex" };
const poolWord: Record<string, string> = { powermax: "SRP", ontap: "aggregate", powerflex: "pool" };
const statuses: [string, string][] = [["", "Any state"], ["soon", "Full soon"], ["full", "90% or more used"], ["growing", "Growing"], ["shrinking", "Shrinking"],
  ["overcommit", "Thin overcommitted (datastores)"]];
const warns = [30, 60, 90, 180];
const windows = ["30d", "90d", "180d"];

/** Where a row's array lives, in words: "PowerMax 000120000560", "NetApp na-c01". */
function where(r: CapRow): string {
  if (!r.Array) return "";
  return r.Platform === "powermax" ? arrayLabel(r.Array) : `${platformName[r.Platform] ?? ""} ${r.Array}`.trim();
}

/** The page a row opens: its LUNs, its forecast, its groups, or this list narrowed to it. */
export function capLink(r: CapRow): string {
  switch (r.Kind) {
    case "array": return arrayHref(r.Array, "capacity", r.Platform);
    case "pool": return `/capacity${qs({ view: "pools", platform: r.Platform, pool: `${r.Platform}/${r.Array}/${r.Name}` })}`;
    case "group": return r.Platform === "powermax" ? objectHref("sg", { array: r.Array, sg: r.Name }) : `/capacity${qs({ view: "groups", array: r.Array, q: r.Name })}`;
    case "owner": return `/capacity${qs({ view: "groups", owner: r.Name })}`;
    case "datastore": return objectHref("datastore", { vc: r.VC ?? "", name: r.Name }) || (r.NAA ? `/luns/${enc(r.NAA)}` : `/capacity${qs({ kind: "datastore", q: r.Name })}`);
    case "dscluster": return `/capacity${qs({ kind: "datastore", vc: r.VC ?? "", parent: r.Name })}`;
    case "volume": return objectHref("volume", { cluster: r.Array, svm: r.Parent ?? "", volume: r.Name });
    case "quota": return arrayHref(r.Array, "capacity", "vast");
  }
}

/** The array a row sits on, linked to its own page. */
function On({ r }: { r: CapRow }) {
  const w = where(r);
  return w ? <ArrayLink name={r.Array} tab="capacity">{w}</ArrayLink> : null;
}

function Sub({ r }: { r: CapRow }) {
  switch (r.Kind) {
    case "array": return <><ArrayLink name={r.Array} tab="capacity">{platformName[r.Platform] ?? ""} array</ArrayLink>, {num(r.Count)} {poolWord[r.Platform] ?? "pool"}{r.Count === 1 ? "" : "s"}</>;
    case "pool": return <>{platformName[r.Platform] ?? ""} {poolWord[r.Platform] ?? "pool"} on <On r={r} /></>;
    case "group": return r.Platform === "powermax" ? <>Storage group on <On r={r} />{r.Parent ? `, owner ${r.Parent}` : ""}</> : <>PowerFlex pool on <ArrayLink name={r.Array} tab="capacity" /></>;
    case "owner": return <>Owner, {num(r.Count)} group{r.Count === 1 ? "" : "s"}</>;
    case "datastore": return <>Datastore, {r.VC}{r.Parent ? `, in ${r.Parent}` : ""}{r.Array ? <>, on <On r={r} /></> : null}<DsThin r={r} /></>;
    case "dscluster": return <>Datastore cluster, {r.VC}, {num(r.Count)} datastore{r.Count === 1 ? "" : "s"}{r.Array ? <> on <On r={r} /></> : null}<DsThin r={r} /></>;
    case "volume": return <><span className={r.Tone}>{r.Tone === "crit" ? "Fills: " : "Filling: "}</span>{r.Note} · SVM {r.Parent} on <On r={r} /></>;
    case "quota": return <><span className={r.Tone}>VAST quota</span>, {r.Note}, on {r.Array}</>;
  }
}

/** A datastore's thin provisioning and what the array holds, when vSphere's numbers are read. */
function DsThin({ r }: { r: CapRow }) {
  if (r.UsedBy !== "vsphere") return null;
  const oc = r.Overcommit != null ? Math.round(r.Overcommit * 100) : null;
  const dead = r.ArrayUsed != null && r.Used != null ? r.ArrayUsed - r.Used : null;
  return (
    <>
      {oc != null && <>, <span className={oc > 150 ? "warn" : undefined} title={`Provisioned ${bytes(r.Provisioned ?? 0) || "0"}: what its thin disks may grow to`}>{oc}% provisioned</span></>}
      {r.ArrayUsed != null && <>, <span className={dead != null && dead > Math.max(0.1 * r.Size, 50 * 2 ** 30) ? "warn" : undefined} title="Written on the array for its LUN. Much more than VMFS uses: freed space UNMAP has not given back">array holds {bytes(r.ArrayUsed) || "0"}</span></>}
    </>
  );
}

function Days({ d, warn, trend }: { d: number | null; warn: number; trend?: string }) {
  if (d === null && trend === "new") return <span className="muted" title="Under 7 days of history: no forecast yet">no trend yet</span>;
  if (d === null && trend === "stale") return <span className="warn" title="No numbers since before yesterday: last known shown">old data</span>;
  if (d === null) return <span className="muted">–</span>;
  const cls = d < warn ? "crit" : d < 2 * warn ? "warn" : undefined;
  return <b className={cls}>{d > 3650 ? "10 y+" : `${num(Math.round(d))} d`}</b>;
}

function UsedBar({ r }: { r: CapRow }) {
  if (r.Used === null) return <span className="muted" title={r.Kind === "owner" || r.Kind === "group" ? "Written space is read for PowerMax storage groups only" : "Not reported"}>{bytes(r.Size) || "0"} <span className="muted">size</span></span>;
  const p = r.Pct !== null ? Math.round(r.Pct * 100) : null;
  return (
    <span style={{ display: "inline-flex", alignItems: "center", justifyContent: "flex-end", gap: 6 }}>
      {p !== null && <span className="dbar" style={{ width: 60 }}><span className={`dfill ${p >= 90 ? "crit" : p >= 80 ? "warn" : ""}`} style={{ width: `${Math.min(100, p)}%` }} /></span>}
      <span>{bytes(r.Used) || "0"} <span className="muted">of {bytes(r.Size) || "0"}</span></span>
    </span>
  );
}

function Growth({ g }: { g: number | null }) {
  if (g === null) return <span className="muted">–</span>;
  if (Math.abs(g) < 2 ** 30) return <span className="muted">flat</span>;
  return <>{g > 0 ? "+" : "−"}{bytes(Math.abs(g))}</>;
}

function columns(warn: number) {
  const c = createColumnHelper<CapRow>();
  return [
    c.accessor("Name", {
      id: "name", header: "Name", size: 300,
      cell: (x) => {
        const r = x.row.original;
        return <><Link to={capLink(r)}><b>{r.Kind === "array" ? where(r) : r.Name}</b></Link><span className="sub"><Sub r={r} /></span></>;
      },
    }),
    c.display({
      id: "used", header: "Used", size: 210, meta: { num: true },
      cell: (x) => <span title={x.row.original.UsedBy === "array" ? "Written on the array for this datastore's LUN (vSphere free space is not read: needs a vCenter source)" : x.row.original.UsedBy === "vsphere" ? "Used as vSphere sees it: capacity minus free space" : undefined}><UsedBar r={x.row.original} /></span>,
    }),
    c.accessor("Free", { id: "free", header: "Free", size: 90, meta: { num: true }, cell: (x) => (x.getValue() === null ? <span className="muted">–</span> : bytes(x.getValue()!) || "0") }),
    c.accessor("Growth", { id: "growth", header: "30 days", size: 90, meta: { num: true }, cell: (x) => <Growth g={x.getValue()} /> }),
    c.accessor("DaysLeft", {
      id: "days", header: "Full in", size: 124, meta: { num: true, title: "Days until full at the trend. Arrays: until their first pool is full (the others may still have room)" },
      cell: (x) => {
        const r = x.row.original;
        const d = <Days d={x.getValue()} warn={warn} trend={r.Trend} />;
        // An array is "full" when its first pool is: say which, so 30 d does not read as the whole array (review O10).
        if (r.Kind !== "array" || x.getValue() === null || r.Count <= 1) return d;
        const pool = r.FirstPool ? `first full: ${r.FirstPool}` : `first ${poolWord[r.Platform] ?? "pool"} to fill`;
        return <span title={`The first of its ${r.Count} pools to fill${r.FirstPool ? ` is ${r.FirstPool}` : ""}; ${bytes(r.Free ?? 0) || "0"} free on the array in all`}>{d}<span className="sub">{pool}</span></span>;
      },
    }),
    c.display({
      id: "count", header: "Holds", size: 110, meta: { num: true },
      cell: (x) => {
        const r = x.row.original;
        if (r.Kind === "datastore" || r.Kind === "dscluster") return <>{num(r.VMs ?? 0)} <span className="muted">VMs</span></>;
        if (r.Kind === "group") return <>{num(r.Count)} <span className="muted">LUNs</span></>;
        if (r.Kind === "volume") return <>{num(r.Count)} <span className="muted">LUNs</span></>;
        return <span className="muted">–</span>;
      },
    }),
  ] as never[];
}

function useParams() {
  const [sp, setSp] = useSearchParams();
  const update = (kv: Record<string, string>) => {
    const n = new URLSearchParams(sp);
    for (const [k, v] of Object.entries(kv)) {
      if (v) n.set(k, v);
      else n.delete(k);
    }
    setSp(n, { replace: true });
  };
  return [sp, update] as const;
}

/** The overview strip: total used and free, what fills soon, what grows fastest. */
function Overview({ win, warn, platform, array, vc, onStatus }: { win: string; warn: number; platform: string; array: string; vc: string; onStatus: (s: string) => void }) {
  // Five rows each, so the full list below starts on the first screen; the rest one click away.
  const [moreSoon, setMoreSoon] = useState(false);
  const [moreGrow, setMoreGrow] = useState(false);
  const q = useQuery({ queryKey: ["capoverview", win, warn, platform, array, vc], queryFn: ({ signal }) => api<CapOverview>(`/api/capacity/overview${qs({ window: win, warn, platform, array, vc })}`, signal), placeholderData: keepPreviousData, staleTime: 60_000 });
  // The same cached answer as Home and the Pools tab: which platforms have no pool numbers at all,
  // so "52 PB, 18 arrays" does not read as the whole estate when PowerMax is not in yet.
  const cq = useQuery({ queryKey: ["capacity", win], queryFn: ({ signal }) => api<Capacity>(`/api/capacity${qs({ window: win })}`, signal), retry: false, staleTime: 60_000 });
  if (q.isPending) return <Loading what="capacity" />;
  if (q.isError) return <Failed error={q.error} />;
  const o = q.data;
  // No pool at all and the pool queries failed or have no series: "not readable" / "not in yet", never "0 used of 0".
  const unread = o.Pools === 0 && (!!o.Errors?.length || !!cq.data?.Errors?.length || cq.isError || !!cq.data?.NoData?.length);
  const unreadHead = o.Errors?.length || cq.data?.Errors?.length || cq.isError ? "not readable" : "not in yet";
  const pctUsed = o.Total > 0 ? Math.round((o.Used / o.Total) * 100) : 0;
  const soonN = o.SoonN ?? o.Soon.length;
  const topGrow = o.Growers[0]?.Growth ?? 1;
  const soon = moreSoon ? o.Soon : o.Soon.slice(0, TOP);
  const growers = moreGrow ? o.Growers : o.Growers.slice(0, TOP);
  return (
    <>
      {o.Errors?.length ? <ErrLine onRetry={() => void q.refetch()}>Could not read <ErrText list={o.Errors} sep=", " />.</ErrLine> : null}
      {cq.data?.NoData?.map((e) => <div key={e} className="note cap-nodata" role="status">{e}</div>)}
      {unread ? (
        <div className="st-kpis" role="group" aria-label="Capacity totals">
          <div className="kpi"><b>?</b><div><span>pool space {unreadHead}</span><small>{unreadHead === "not readable" ? "the metrics store does not answer" : "the first array pulls land within minutes of a start"}</small></div></div>
          <div className="kpi"><b>{num(o.Datastores)}</b><div><span>datastores</span><small>{bytes(o.DatastoreBytes) || "0"}</small></div></div>
        </div>
      ) : (
      <div className="st-kpis" role="group" aria-label="Capacity totals">
        <div className="kpi"><b>{bytes(o.Used) || "0"}</b><div><span>used of {bytes(o.Total) || "0"}</span><small title={`${pctUsed}% used across ${num(o.Pools)} pools on ${num(o.Arrays)} arrays`}>{pctUsed}% · {num(o.Pools)} pools, {num(o.Arrays)} arrays{o.NotRead ? `, ${num(o.NotRead)} array${o.NotRead === 1 ? "" : "s"} not read` : ""}</small></div></div>
        <div className="kpi"><b>{bytes(o.Free) || "0"}</b><div><span>free in pools</span><small>{num(o.Datastores)} datastores, {bytes(o.DatastoreBytes) || "0"}</small></div></div>
        <button type="button" className="kpi" onClick={() => onStatus("soon")}><b className={soonN ? "crit" : undefined}>{num(soonN)}</b><div><span>{soonN === 1 ? "pool" : "pools"} full within {warn} days</span><small>{trendNote(o)}</small></div></button>
        <button type="button" className="kpi" onClick={() => onStatus("full")}><b className={o.Full ? "warn" : undefined}>{num(o.Full)}</b><div><span>{o.Full === 1 ? "pool" : "pools"} 90% or more used</span><small>{num(o.Shrinkers)} getting emptier</small></div></button>
      </div>
      )}
      {!unread && cq.data && <EstateTrend win={win} pools={(cq.data.Pools ?? []).filter((p) => (!platform || p.Platform === platform) && (!array || p.Array === array))} />}
      {(o.Soon.length > 0 || o.Growers.length > 0) && (
        <div className="cols cap-ov">
          <section className="pn" aria-labelledby="h-soon">
            <div className="ph"><h2 id="h-soon">Filling soon<span className="count">full within {warn} days</span></h2></div>
            {o.Soon.length === 0 ? <div className="pb note">No pool fills within {warn} days at its trend.</div> : (
              <ul className="st-grow">
                {soon.map((r) => (
                  <li key={r.Platform + r.Array + r.Name}>
                    <span title={`${r.Name}, ${where(r)}`}><Link to={capLink(r)}><b>{r.Name}</b></Link> <span className="muted">{where(r)}</span></span>
                    <span className="dbar"><span className={`dfill ${(r.Pct ?? 0) >= 0.9 ? "crit" : "warn"}`} style={{ width: `${Math.min(100, (r.Pct ?? 0) * 100)}%` }} /></span>
                    <span><Days d={r.DaysLeft} warn={warn} /> <span className="muted">{Math.round((r.Pct ?? 0) * 100)}% used</span></span>
                  </li>
                ))}
              </ul>
            )}
            <More n={o.Soon.length} open={moreSoon} set={setMoreSoon} />
          </section>
          <section className="pn" aria-labelledby="h-grow">
            <div className="ph"><h2 id="h-grow">Growing fastest<span className="count">last 30 days</span></h2></div>
            {o.Growers.length === 0 ? <div className="pb note">Nothing grew more than 1 GiB in 30 days.</div> : (
              <ul className="st-grow">
                {growers.map((r) => (
                  <li key={r.Kind + r.Platform + r.Array + r.Name}>
                    <span title={`${r.Name}, ${where(r)}`}><Link to={capLink(r)}><b>{r.Name}</b></Link> <span className="muted">{r.Kind === "group" ? "group" : poolWord[r.Platform] ?? "pool"}, {where(r)}</span></span>
                    <span className="dbar"><span className="dfill" style={{ width: `${Math.min(100, ((r.Growth ?? 0) / topGrow) * 100)}%`, background: "#463c55" }} /></span>
                    <span>+{bytes(r.Growth ?? 0)}{r.DaysLeft !== null && <span className="muted"> full in {Math.round(r.DaysLeft)} d</span>}</span>
                  </li>
                ))}
              </ul>
            )}
            <More n={o.Growers.length} open={moreGrow} set={setMoreGrow} />
          </section>
        </div>
      )}
    </>
  );
}

const TOP = 5;
function More({ n, open, set }: { n: number; open: boolean; set: (v: boolean) => void }) {
  if (n <= TOP) return null;
  return (
    <div className="cap-more">
      <button type="button" className="linkish" aria-expanded={open} onClick={() => set(!open)}>{open ? "Show fewer" : `Show all ${num(n)}`}</button>
    </div>
  );
}

export function FindView() {
  const present = usePresent();
  const [sp, update] = useParams();
  const g = (k: string) => sp.get(k) ?? "";
  const q = g("q"), kind = g("kind"), platform = g("platform"), status = g("status"), array = g("array"), vc = g("vc"), parent = g("parent"), sort = g("sort");
  const win = windows.includes(g("window")) ? g("window") : "90d";
  const warn = Number(g("warn")) || 90;
  const filter = { q, platform, status, array, vc, parent, warn: status === "soon" ? String(warn) : "", window: win === "90d" ? "" : win };
  // Kind counts for the chips: the same filter without the kind (limit 1: the server counts all).
  const counts = useQuery({
    queryKey: ["capfindk", filter],
    queryFn: ({ signal }) => api<CapFind>(`/api/capacity/find${qs({ ...filter, limit: 1 })}`, signal),
    staleTime: 60_000, placeholderData: (p) => p,
  });
  const url = useMemo(() => (offset: number, limit: number) => `/api/capacity/find${qs({ ...filter, kind, sort, offset, limit })}`,
    [q, kind, platform, status, array, vc, parent, sort, warn, win]);
  const k = counts.data?.Kinds ?? {};
  // The "All" list shows an array with one pool once (the server drops its pool row), so count what it lists.
  const all = counts.data?.Total ?? Object.values(k).reduce((a, b) => a + (b ?? 0), 0);
  // Array choices: every array with pools (PowerMax, PowerFlex, NetApp), from the same search.
  const arrq = useQuery({ queryKey: ["capfind-arrays"], queryFn: ({ signal }) => api<CapFind>(`/api/capacity/find${qs({ kind: "array", sort: "name", limit: 500 })}`, signal), staleTime: 5 * 60_000 });
  const arrayOpts = useMemo(() => (arrq.data?.Rows ?? []).map((r) => ({ value: r.Array, label: where(r), count: r.Count })), [arrq.data]);
  const vcOpts = useVcOpts();
  return (
    <>
      <Overview win={win} warn={warn} platform={platform} array={array} vc={vc} onStatus={(s) => update({ status: s, kind: "pool" })} />
      <section className="pn pb st-1l" aria-label="Find capacity">
        <ListFilters f={{ q, array, vc }} set={(kv) => update(kv as Record<string, string>)} placeholder="Find array, pool, group, owner, datastore"
          arrays={arrayOpts} vcs={vcOpts} clear={[]}>
          <Select size="sm" label="Platform" prefix="Platform" value={platform} onChange={(v) => update({ platform: v })}
            options={[{ value: "", label: "All" }, ...Object.entries(platformName).filter(([v]) => hasPlatform(present, v)).map(([v, l]) => ({ value: v, label: l }))]} />
          <Select size="sm" label="State" prefix="State" value={status} onChange={(v) => update({ status: v })}
            options={statuses.map(([v, l]) => ({ value: v, label: v === "soon" ? `Full within ${warn} days` : v ? l : "Any" }))} />
          <Select size="sm" label="Warn below" prefix="Warn" value={String(warn)} onChange={(v) => update({ warn: v === "90" ? "" : v })}
            options={warns.map((w) => ({ value: String(w), label: `${w} days` }))} />
          <Select size="sm" label="Trend from" prefix="Trend" value={win} onChange={(v) => update({ window: v === "90d" ? "" : v })}
            options={windows.map((w) => ({ value: w, label: w.replace("d", " days") }))} />
        </ListFilters>
        <div className="st-bar" style={{ padding: "8px 0" }}>
          <Chips label="Kind" value={kind} onChange={(v) => update({ kind: v })}
            options={kinds.filter(([v]) => (k[v] ?? 0) > 0 || kind === v).map(([v, l]) => ({ value: v, label: l, count: k[v] ?? 0 }))} />
          {kind && <span className="note">{num(all)} of all kinds</span>}
          {parent && <Remove label={`In ${parent}`} onRemove={() => update({ parent: "" })} />}
          {array && <ArrayLink className="linkish st-push" name={array} tab="capacity">Open {arrayLabel(array)}</ArrayLink>}
          <ExportCSV path={url} what={kind ? `${kindWord[kind as CapKind] ?? "item"}s` : "items"} />
        </div>
        {counts.data?.Errors?.length ? <ErrLine onRetry={() => void counts.refetch()}>Could not read <ErrText list={counts.data.Errors} sep=", " />.</ErrLine> : null}
        <PagedTable<CapRow>
          queryKey={["capfind", filter, kind, sort]}
          url={url}
          columns={columns(warn)}
          sort={sort || (q ? "" : "days")}
          onSort={(v) => update({ sort: v === "days" ? "" : v })}
          sortable={{ name: "name", used: "-pct", free: "-free", growth: "-growth", days: "days", count: "-holds" }}
          label={kind ? `${kindWord[kind as CapKind] ?? "item"}s` : "items"}
          onClear={q || status || platform || array || vc || parent || kind ? () => update({ q: "", status: "", platform: "", array: "", vc: "", parent: "", kind: "" }) : undefined}
          height={600}
          rowHeight={46}
          fit
          uniform
        />
        <p className="note" style={{ margin: "6px 0 0", fontSize: 12.5 }}>
          Pools and arrays: used of usable, trend over {win.replace("d", " days")}. Groups and owners: written of given (PowerMax). Datastores: used as vSphere sees it where a vCenter source reads it, else written on the array for their LUN.
        </p>
      </section>
    </>
  );
}

function Remove({ label, onRemove }: { label: string; onRemove: () => void }) {
  return (
    <button type="button" className="tog st-x" aria-pressed aria-label={`Remove filter: ${label}`} title="Remove this filter" onClick={onRemove}>
      {label}<span aria-hidden="true">×</span>
    </button>
  );
}
