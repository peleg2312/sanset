import { SlowShared } from "../components/Analysis";
import { RankCauses } from "../components/RankCauses";
import { useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { createColumnHelper, type ColumnDef } from "@tanstack/react-table";
import { slowListFilteredQ, slowListPath, slowListQ } from "../queries";
import { api, arrayLabel, enc, fmtTime, ms, num, platformName, platformOf, qs, ratio, shortNAA, slowCount, type Estate, type HostESXi, type HostRow, type Summary, type VMRow } from "../api";
import { objLink } from "../api";
import { PagedTable, rowStat, useFillTop, useWide } from "../components/PagedTable";
import { FilterInput } from "../components/FilterInput";
import { SortMark } from "../components/SortTh";
import { Select } from "../components/Select";
import { MoreFilters, useArrayOpts, useClusterOpts, useVcOpts } from "../components/ListFilters";
import { loadStats, StatIOPS, StatMBps, StatLine, StatRead, StatWrite } from "../components/Stats";
import { Causes, causeName } from "../components/Causes";
import { Failed } from "../components/Status";
import { Purpose } from "../components/Purpose";
import { ExportCSV } from "../components/ExportCSV";
import { has } from "../components/present";
import { href } from "../base";
import "./vm.css";
import { setFilters } from "../components/urlState";
import { parseSlowSort, slowShown, slowSortParam, type SlowKey } from "../slowsort";
import { TeamViews } from "../components/TeamViews";

const fabricCell = (r: VMRow) =>
  // No path is no fault when the VM is on NFS or vSAN (no SAN device), and not a finding when the export names no host for it.
  r.Paths === 0 ? (!r.DatastoreNAA ? <span className="muted" title="Its datastore is not a SAN device (NFS, vSAN or vVols)">not on SAN</span>
    : !r.Host ? <span className="muted" title="The inventory names no host for this VM (powered off, or the host is missing from the export)">host not known</span>
      : <span className="warn">no path</span>)
    : r.BlindPaths > 0 ? <span className="crit" title="The LUN is zoned and masked to this host, but the host does not see it on these paths">{r.BlindPaths} path{r.BlindPaths > 1 ? "s" : ""} blind<span className="sub">host does not see LUN</span></span>
      : r.Fabrics === 1 ? <span className="warn" title="All paths go through one SAN fabric: if it fails, the VM loses its disks">one fabric<span className="sub">no redundancy</span></span>
        : r.Fabrics === 2 ? <span title="Paths on both SAN fabrics (A and B): one can fail and the VM keeps its disks">A + B</span>
          : <span className="muted" title="No switch or UCS data for this host's HBAs">not known</span>;

const vmCol = createColumnHelper<VMRow>();
/** VM numbers are keyed by vCenter and name: names repeat across vCenters. */
const vmStatKey = (v: { VC: string; Name: string }) => `${v.VC}/${v.Name}`;
export const vmStatRef = (v: VMRow) => ["vm", vmStatKey(v)] as const;

export const vmColumns = [
  vmCol.accessor("Name", { id: "name", header: "VM", size: 150, cell: (c) => (
    <span><a href={href(`/vms/${enc(c.row.original.VC)}/${enc(c.getValue())}`)}><b>{c.getValue()}</b></a></span>
  ) }),
  vmCol.accessor("Cluster", { id: "cluster", header: "Cluster and host", size: 135, cell: (c) => (
    <span>{c.getValue() ? <a className="vml-cl" href={href(`/vms${qs({ vc: c.row.original.VC, cluster: c.getValue() })}`)} title="List only this cluster's VMs">{c.getValue()}</a> : <span className="muted">no host</span>}<a className="sub" href={href(`/hosts/${enc(c.row.original.VC)}/${enc(c.row.original.Host)}`)}>{c.row.original.Host}</a></span>
  ) }),
  vmCol.display({ id: "lat", header: "Write latency", size: 135, meta: { num: true }, cell: (c) => <StatWrite s={rowStat(c)} /> }),
  vmCol.display({ id: "rlat", header: "Read latency", size: 132, meta: { num: true }, cell: (c) => <StatRead s={rowStat(c)} /> }),
  vmCol.display({ id: "spark", header: "24 h", size: 80, meta: { title: "Write latency over the last 24 hours" }, cell: (c) => <StatLine s={rowStat(c)} /> }),
  vmCol.display({ id: "iops", header: "IOPS", size: 80, meta: { num: true, title: "Read + write IOPS: 15-minute average, max below (Aria's worst 20 s where it keeps peaks, else the highest 5-min average). Sort by the max in the sort menu" }, cell: (c) => <StatIOPS s={rowStat(c)} /> }),
  vmCol.display({ id: "mbps", header: "MB/s", size: 78, meta: { num: true, title: "Read + write throughput: 15-minute average, max below (Aria's worst 20 s where it keeps peaks, else the highest 5-min average). Hover a number for the read / write split" }, cell: (c) => <StatMBps s={rowStat(c)} /> }),
  vmCol.accessor("Datastore", { id: "datastore", header: "Datastore and LUN", size: 155, cell: (c) => (
    <span>{c.getValue() ? <a href={href(objLink("datastore", { vc: c.row.original.VC, name: c.getValue() as string }))} title="Open the datastore">{c.getValue()}</a> : <span className="muted">none</span>}
      {c.row.original.DatastoreNAA && <a className="sub mono" href={href(`/luns/${enc(c.row.original.DatastoreNAA)}`)}>{platformOf(c.row.original.DatastoreNAA) && platformOf(c.row.original.DatastoreNAA) !== "powermax" ? `${platformName[platformOf(c.row.original.DatastoreNAA)]} ` : ""}{shortNAA(c.row.original.DatastoreNAA)}</a>}</span>
  ) }),
  vmCol.accessor("RDMs", { header: "RDMs", size: 62, meta: { num: true, title: "Raw device mappings: LUNs the VM uses directly, not through a datastore" }, cell: (c) => <span title="Raw device mappings: LUNs the VM uses directly, not through a datastore">{c.getValue() ? num(c.getValue() as number) : <span className="muted">0</span>}</span> }),
  vmCol.accessor("Fabrics", { header: "Fabrics", size: 110, meta: { title: "The two SAN networks (A and B) the VM's disk paths go through: both means one can fail" }, cell: (c) => fabricCell(c.row.original) }),
  vmCol.accessor("VC", { id: "vc", header: "vCenter and site", size: 150, cell: (c) => <span><a href={href(objLink("vcenter", { name: c.getValue() as string }))}>{c.getValue()}</a>{c.row.original.Site && <span className="sub" title="Site of the vCenter">site {c.row.original.Site}</span>}</span> }),
] as never[];
// The full set needs ~1,110 px of table: a 1440 px screen (VM_WIDE_PX). Narrower: no Read latency or
// vCenter column; the vCenter goes under the VM name instead (names repeat across vCenters).
export const VM_WIDE_PX = 1440;
const colKey = (c: { id?: string; accessorKey?: string }) => c.id ?? c.accessorKey ?? "";
const vmNarrowSize: Record<string, number> = { lat: 142, spark: 86, iops: 72, mbps: 70, datastore: 140, RDMs: 56, Fabrics: 88 };
export const vmNarrow = [
  vmCol.accessor("Name", { id: "name", header: "VM", size: 172, cell: (c) => (
    <span><a href={href(`/vms/${enc(c.row.original.VC)}/${enc(c.getValue())}`)}><b>{c.getValue()}</b></a><span className="sub">{c.row.original.VC}{c.row.original.Site ? ` · site ${c.row.original.Site}` : ""}</span></span>
  ) }),
  ...vmColumns
    .filter((c: { id?: string }) => c.id !== "name" && c.id !== "rlat" && c.id !== "vc")
    // At 1180 px: Fabrics and RDMs give room to the VM name and Write ("12.8 ms ×7.6" was cut).
    .map((c: { id?: string; accessorKey?: string }) => { const w = vmNarrowSize[colKey(c)]; return w ? { ...c, size: w } : c; }),
] as never[];
// No Aria: no latency or IOPS columns (they would all read "not known").
// No switch or UCS: no Fabrics column (every row would read "not known").
const ariaCols = ["lat", "rlat", "spark", "iops", "mbps"];
const colSets = new Map<string, typeof vmColumns>();
const vmCols = (wide: boolean, aria: boolean, fabric: boolean) => {
  const k = `${wide}${aria}${fabric}`;
  if (!colSets.has(k)) colSets.set(k, (wide ? vmColumns : vmNarrow).filter((c) => (aria || !ariaCols.includes(colKey(c))) && (fabric || colKey(c) !== "Fabrics")));
  return colSets.get(k)!;
};

/** /api/hosts adds each host's path health (HostPaths in internal/topology/query.go). */
type HostPaths = { State: "ok" | "one" | "none" | "degraded" | "unknown"; LoggedIn: number; Up: number; Fabrics: string[] };
type HostListRow = HostRow & { Paths?: HostPaths };

/** The Hosts list's ESXi cell: release, build, and a LUN or path maximum note. */
function esxiCell(x?: HostESXi | null) {
  if (!x || !x.Release) return <span className="muted" title="The ESXi version is not in this vCenter's export">not read</span>;
  const lim = `${num(x.LUNs)} of ${num(x.MaxLUNs)} LUNs, ${x.Paths == null ? "paths not read" : `${num(x.Paths)} of ${num(x.MaxPaths)} paths`}`;
  return (
    <span title={x.Build ? `${x.Release} build ${x.Build}` : x.Version}>
      {x.Release}
      {x.State !== "ok" ? <span className={`sub ${x.State === "over" ? "crit" : "warn"}`} title={lim}>{x.State === "over" ? "over the maximum" : "near the maximum"}</span> : x.Build && <span className="sub">build {x.Build}</span>}
    </span>
  );
}

/** One short word for a host's storage paths, with the plain-word reason in title=. Same rules as the host page. */
function hostPathsCell(r: HostListRow) {
  const p = r.Paths;
  const fabs = p?.Fabrics ?? [];
  const hbas = `${p?.Up ?? 0} of ${r.HBAs} HBA${r.HBAs === 1 ? "" : "s"} logged in and zoned`;
  switch (p?.State) {
    case "ok":
      return <span title={`${hbas}, on fabric A and B: either fabric can fail and the host keeps its storage`}>A + B</span>;
    case "degraded":
      return <span className="warn" title={`${hbas}. Both fabrics still work, but with fewer paths: open the host to see which HBA`}>{r.HBAs - p.Up} HBA{r.HBAs - p.Up > 1 ? "s" : ""} down</span>;
    case "one": {
      const lost = ["A", "B"].filter((f) => !fabs.includes(f));
      // The other fabric's HBA logged in but in no active zone carries no I/O either: say which it is.
      const unzoned = p.LoggedIn > p.Up;
      return <span className="crit" title={`${hbas}: storage runs on fabric ${fabs.join("")} only. Losing it, or rebooting one of its switches, cuts this host off its storage. ${unzoned ? `Zone the fabric ${lost.join(" and ")} HBA to the array` : `Bring the fabric ${lost.join(" and ")} HBA back`} first`}>{lost.join(" + ")} {unzoned ? "no zone" : "down"}</span>;
    }
    case "none":
      return <span className="crit" title={`None of the ${r.HBAs} HBAs is logged in and zoned: the host reaches no storage over Fibre Channel`}>no paths</span>;
    default:
      return r.HBAs === 0
        ? <span className="muted" title="The vCenter export lists no Fibre Channel HBA for this host">no HBA</span>
        : <span className="muted" title="A switch is unread or only one fabric is polled, so SANset cannot tell which HBAs work">not known</span>;
  }
}

const hostCol = createColumnHelper<HostListRow>();
const hostColumns = [
  hostCol.accessor("Name", { id: "name", header: "ESXi host", size: 160, cell: (c) => <a href={href(`/hosts/${enc(c.row.original.VC)}/${enc(c.getValue())}`)}><b>{c.getValue()}</b></a> }),
  hostCol.accessor("Cluster", { id: "cluster", header: "Cluster", size: 150, cell: (c) => c.getValue() ? <a className="vml-cl" href={href(`/vms${qs({ view: "hosts", vc: c.row.original.VC, cluster: c.getValue() })}`)} title="List only this cluster's hosts">{c.getValue()}</a> : <span className="muted">none</span> }),
  hostCol.accessor("VC", { id: "vc", header: "vCenter and site", size: 150, cell: (c) => <span><a href={href(objLink("vcenter", { name: c.getValue() as string }))}>{c.getValue()}</a>{c.row.original.Site && <span className="sub" title="Site of the vCenter">site {c.row.original.Site}</span>}</span> }),
  hostCol.display({ id: "paths", header: "Paths", size: 100, meta: { title: "Storage paths: a host needs a working HBA (logged in and zoned) on each fabric, A and B" }, cell: (c) => hostPathsCell(c.row.original) }),
  hostCol.accessor("FI", { header: "Fabric interconnect", size: 170, meta: { title: "The UCS fabric interconnect pair the host's HBAs go through" }, cell: (c) => c.getValue() ? <span title="The UCS fabric interconnect pair the host's HBAs go through">{c.getValue()}</span> : <span className="muted">none</span> }),
  hostCol.accessor("HBAs", { header: "HBAs", size: 70, meta: { num: true, title: "Fibre Channel cards (host bus adapters): one per fabric is the minimum. Which are up: the Paths column" } }),
  hostCol.accessor("LUNs", { header: "LUNs seen", size: 100, meta: { num: true, title: "LUNs masked to the host: all it can reach. The host page says how many its VMs use" }, cell: (c) => num(c.getValue() as number) }),
  hostCol.display({ id: "esxi", header: "ESXi", size: 130, meta: { title: "ESXi release and build (from the vCenter export), and whether the host is near its LUN or path maximum" }, cell: (c) => esxiCell(c.row.original.ESXi) }),
  hostCol.accessor("VMs", { header: "VMs", size: 80, meta: { num: true }, cell: (c) => num(c.getValue() as number) }),
] as ColumnDef<HostListRow, unknown>[];
// Under VM_WIDE_PX: the host name keeps its width ("esx0001.corp.local" was cut), the short columns give way.
const hostNarrowSize: Record<string, number> = { name: 190, cluster: 112, vc: 124, paths: 96, FI: 120, HBAs: 56, LUNs: 76, esxi: 112, VMs: 56 };
const hostNarrow = hostColumns.map((c) => { const w = hostNarrowSize[colKey(c as { id?: string; accessorKey?: string })]; return w ? { ...c, size: w } : c; });

export type Cluster = { VC: string; Name: string; Hosts: number; VMs: number; Site?: string };

const vmSorts: [string, string][] = [
  ["-lat", "Write latency, slowest first"],
  ["-rlat", "Read latency, slowest first"],
  ["-iops", "IOPS, busiest first"],
  ["-mbps", "MB/s, busiest first"],
  ["-iopsmax", "IOPS max, busiest first"],
  ["-mbpsmax", "MB/s max, busiest first"],
  ["cluster", "Cluster and host"],
  ["name", "Name"],
  ["datastore", "Datastore"],
  ["-rdms", "Most RDMs first"],
  ["fabrics", "Fewest fabrics first"],
  ["vc", "vCenter"],
];
const hostSorts: [string, string][] = [
  ["name", "Name"],
  ["paths", "Path problems first"],
  ["cluster", "Cluster"],
  ["-vms", "Most VMs first"],
  ["-luns", "Most LUNs first"],
  ["hbas", "Fewest HBAs first"],
  ["vc", "vCenter"],
];

/** A filter that is on or off: a pill with its count, filled when on. */
function Toggle({ on, onChange, label, count, title }: { on: boolean; onChange: (v: boolean) => void; label: string; count?: number | null; title?: string }) {
  return (
    <button type="button" className="tog" aria-pressed={on} onClick={() => onChange(!on)} title={title}>
      {label}{count != null && <small>{num(count)}</small>}
    </button>
  );
}

/** A filter set from elsewhere (a host, a cause): a filled pill that only removes itself. */
/** "Storage group SG_DB on PowerMax 000120000001", or "12 storage groups on PowerMax …" (an RDF group's). */
function groupLabel(g: string): string {
  const l = g.split(",").filter(Boolean).map((x) => x.split("/"));
  const arrays = [...new Set(l.map(([a]) => a))];
  const on = arrays.length === 1 ? ` on ${arrayLabel(arrays[0])}` : "";
  return l.length === 1 ? `Storage group ${l[0].slice(1).join("/")}${on}` : `${num(l.length)} storage groups${on}`;
}

function directorLabel(d: string): string {
  const [a, ...dir] = d.split("/");
  return `FE director ${dir.join("/")} on ${arrayLabel(a)}`;
}

function Remove({ label, onRemove }: { label: string; onRemove: () => void }) {
  return (
    <button type="button" className="tog st-x" aria-pressed aria-label={`Remove filter: ${label}`} title="Remove this filter" onClick={onRemove}>
      {label}<span aria-hidden="true">×</span>
    </button>
  );
}

// A short window (a 1280x720 laptop): the causes panel shows two causes, so the list starts on the first screen.
const shortMq = typeof window !== "undefined" ? window.matchMedia("(max-height: 760px)") : undefined;
const useShort = () => useSyncExternalStore((cb) => { shortMq?.addEventListener("change", cb); return () => shortMq?.removeEventListener("change", cb); }, () => !!shortMq?.matches);

export function VmList() {
  const [sp, setSp] = useSearchParams();
  const isWide = useWide(VM_WIDE_PX);
  const barWide = useWide(1320);
  const view = sp.get("view") === "hosts" ? "hosts" : "vms";
  const update = (kv: Record<string, string>) => {
    const n = new URLSearchParams(sp);
    for (const [k, v] of Object.entries(kv)) {
      if (v) n.set(k, v);
      else n.delete(k);
    }
    setFilters(setSp, sp, n);
  };
  const set = (k: string, v: string) => update({ [k]: v });
  const q = sp.get("q") ?? "";
  const show = sp.get("slow") === "1" ? "slow" : sp.get("problems") === "1" ? "problems" : "";
  // One cause from "Slow VMs by cause": the slow list keeps only its VMs.
  const cause = show === "slow" ? sp.get("cause") ?? "" : "";
  // array and minlat come from Ask ("VMs on array X slower than 10 ms"): pills that only remove themselves.
  const f = { q, vc: sp.get("vc") ?? "", cluster: sp.get("cluster") ?? "", host: sp.get("host") ?? "", rdm: sp.get("rdm") === "1", problems: show === "problems",
    array: sp.get("array") ?? "", minlat: sp.get("minlat") ?? "",
    // group (array/sg, comma-separated) and director (array/dir) come from an incident's "+N more" VMs.
    group: sp.get("group") ?? "", director: sp.get("director") ?? "",
    // The tile clicked narrows the path problems to its own kind, so the list counts what the tile counts.
    tile: show === "problems" ? sp.get("tile") ?? "" : "" };
  // Hosts tab: only the hosts with no path, one fabric only, or an HBA down.
  const paths = view === "hosts" && sp.get("paths") === "problem" ? "problem" : "";
  const pr = useQuery({ queryKey: ["summary"], queryFn: ({ signal }) => api<Summary>("/api/summary", signal) }).data?.Present;
  const aria = has(pr, ["Aria"]), mds = has(pr, ["MDS"]);
  const sort = sp.get("sort") ?? (view === "vms" && aria ? "-lat" : "name");
  const vmUrl = useMemo(() => (offset: number, limit: number) => `/api/vms${qs({ ...f, sort, offset, limit })}`, [JSON.stringify(f), sort]);
  const hostUrl = useMemo(() => (offset: number, limit: number) => `/api/hosts${qs({ q: f.q, vc: f.vc, cluster: f.cluster, paths, sort, offset, limit })}`, [JSON.stringify(f), paths, sort]);
  // The chip's count: hosts with a path problem under the name, vCenter and cluster filters.
  const pathProbs = useQuery({
    queryKey: ["hosts-pathprobs", f.q, f.vc, f.cluster], enabled: view === "hosts" && mds, staleTime: 60_000,
    queryFn: ({ signal }) => api<{ Total: number }>(`/api/hosts${qs({ q: f.q, vc: f.vc, cluster: f.cluster, paths: "problem", offset: 0, limit: 1 })}`, signal),
  }).data?.Total;
  const sum = useQuery({ queryKey: ["summary"], queryFn: ({ signal }) => api<Summary>("/api/summary", signal) });
  const est = useQuery({ queryKey: ["estate"], queryFn: ({ signal }) => api<Estate>("/api/estate", signal), retry: false });
  // The slow VMs without root causes: fast, so the list does not wait on the whole estate.
  const slowQ = useQuery({ ...slowListQ(), enabled: view === "vms" });
  // Options cascade (/api/facets): each dropdown counts under the other filters, so picking vCenter vc03
  // leaves only the arrays its hosts use, and an array leaves only the vCenters and clusters on it.
  // The hosts list has no array filter: its options ignore one left in the URL.
  const of = view === "vms" ? "VMs" : "Hosts";
  const ff = { vc: f.vc, cluster: f.cluster, array: view === "vms" ? f.array : "" };
  const vcOpts = useVcOpts(ff, of);
  const clusterOpts = useClusterOpts(ff, of);
  const arrayOpts = useArrayOpts(ff, "VMs");
  const s = sum.data?.Summary;
  const iss = s?.Issues ?? {};
  // A tile that filters the list: keeps the name, vCenter and cluster filters; on when its filter is, and a click then turns it off.
  // Two tiles share the path-problems filter: `tile` names the one clicked, so only it reads as on.
  const tile = sp.get("tile") ?? "";
  const tileOn = (k: "slow" | "problems", t = "") => show === k && tile === t;
  const kpiTo = (k: "slow" | "problems", t = "") => {
    const n = new URLSearchParams();
    for (const x of ["q", "vc", "cluster"]) { const v = sp.get(x); if (v) n.set(x, v); }
    if (!tileOn(k, t)) { n.set(k, "1"); if (t) n.set("tile", t); }
    const str = n.toString();
    return `/vms${str ? `?${str}` : ""}`;
  };
  const kpi = (n: number | undefined, label: string, to: string, cls: string, title?: string, on = false, plus = false) => (
    <Link className={`vml-kpi ${n ? cls : ""}`} to={to} title={on ? "Show all VMs" : title} aria-current={on || undefined}><b>{n == null ? "–" : `${num(n)}${plus ? "+" : ""}`}</b><span>{label}</span></Link>
  );
  // Switching tabs keeps the name, vCenter and cluster filters; sort and the VM-only filters reset.
  const tab = (hosts: boolean) => {
    const n = new URLSearchParams();
    if (hosts) n.set("view", "hosts");
    for (const k of ["q", "vc", "cluster"]) { const v = sp.get(k); if (v) n.set(k, v); }
    setSp(n);
  };
  // Clear keeps the tab and the sort (it dropped ?view=hosts: Clear on the hosts tab jumped to VMs); `keepQ` keeps the name.
  const clear = (keepQ = false) => {
    const n = new URLSearchParams();
    for (const k of ["view", "sort", ...(keepQ ? ["q"] : [])]) { const v = sp.get(k); if (v) n.set(k, v); }
    setFilters(setSp, sp, n);
  };
  const active = !!(q || f.vc || f.cluster || f.host || f.rdm || show || f.array || f.minlat || f.group || f.director || paths);
  // The causes panel is the estate at a glance: shown on the plain list and the slow list, not while a filter
  // narrows the list to a name, cluster or path problem (it would push the rows looked for below the fold).
  const narrowed = !!(q || f.vc || f.cluster || f.host || f.rdm || f.array || f.minlat || f.group || f.director || show === "problems");
  const showCauses = view === "vms" && aria && !narrowed;
  // The slow list reads only the name, vCenter, cluster and cause: "Slow now" drops the other filters, so none
  // stays in the URL looking applied while the list ignores it (an array or "Has RDMs" kept, every slow VM shown).
  const slowDrops = { array: "", rdm: "", host: "", minlat: "", group: "", director: "" };
  const short = useShort();
  const causeN = short ? 2 : 3;
  // A name typed in the wrong tab (a host name under VMs): say how many of the other kind match, one click away.
  const other = useQuery({
    queryKey: ["vml-other", view, q, f.vc, f.cluster], enabled: q.length >= 2, staleTime: 60_000, retry: false,
    queryFn: ({ signal }) => api<{ Total: number }>(`/api/${view === "vms" ? "hosts" : "vms"}${qs({ q, vc: f.vc, cluster: f.cluster, offset: 0, limit: 1 })}`, signal),
  });
  const otherN = other.data?.Total ?? 0;
  const causeRow = cause ? (est.data?.Causes ?? []).find((c) => c.Key === cause) : undefined;
  const causeLabel = causeRow ? causeName(causeRow).join(", ") : cause;
  const sorts = view === "vms" ? vmSorts.filter(([k]) => (aria || !["-lat", "-rlat", "-iops", "-mbps", "-iopsmax", "-mbpsmax"].includes(k)) && (k !== "fabrics" || mds || has(pr, ["UCS"]))) : hostSorts;
  // A column header can sort the other way round than the select offers: name it, never a wrong label.
  const sortExact = sorts.some(([k]) => k === sort);
  // Nothing matched: say what was searched, and the next thing to try (the other tab, part of the name, Clear).
  const others = !!(f.vc || f.cluster || paths || (view === "vms" && (f.host || f.rdm || show || f.array || f.minlat || f.group || f.director)));
  const emptyFor = (what: string, otherTab: string) => (
    <>
      No {what}{q ? <> with “<b>{q}</b>” in the name</> : " match"}{q && others ? " and the filters set" : ""}.{" "}
      {q && !otherN && (other.isSuccess ? <>No {otherTab.replace(/s$/, "")} has it either. Try part of the name. </>
        : <>Try part of the name, or the <button type="button" className="linkish" onClick={() => tab(view === "vms")}>{otherTab}</button> tab. </>)}
      {others && <button type="button" className="linkish" onClick={() => clear(!!q)}>{q ? "Clear the other filters" : "Clear filters"}</button>}
      {q && !others && <button type="button" className="linkish" onClick={() => clear()}>Clear the search</button>}
    </>
  );
  const sortFlip = sorts.find(([k]) => k.replace(/^-/, "") === sort.replace(/^-/, ""))?.[1].split(",")[0];

  // Below 1320 px the filter bar keeps one row: vCenter, Cluster, Array and Has RDMs fold into "More filters".
  const placeSels = (
    <>
      <Select size="sm" label="vCenter" prefix="vCenter" value={f.vc} onChange={(v) => update({ vc: v, cluster: "", host: "" })}
        options={[{ value: "", label: "All" }, ...vcOpts, ...(f.vc && !vcOpts.some((o) => o.value === f.vc) ? [{ value: f.vc, label: f.vc, count: 0 }] : [])]} />
      <Select size="sm" label="Cluster" prefix="Cluster" value={f.cluster ? `${f.vc}|${f.cluster}` : ""} onChange={(v) => { const [vc, cl] = v.split("|"); update({ vc: v ? vc : f.vc, cluster: cl ?? "", host: "" }); }}
        options={[{ value: "", label: "All" }, ...clusterOpts, ...(f.cluster && !clusterOpts.some((o) => o.value === `${f.vc}|${f.cluster}`) ? [{ value: `${f.vc}|${f.cluster}`, label: f.cluster, count: 0 }] : [])]} />
      {view === "vms" && show !== "slow" && (arrayOpts.length > 0 || f.array) && (
        <Select size="sm" label="Array" prefix="Array" value={f.array} onChange={(v) => set("array", v)}
          options={[{ value: "", label: "All" }, ...arrayOpts, ...(f.array && !arrayOpts.some((o) => o.value === f.array) ? [{ value: f.array, label: arrayLabel(f.array), count: 0 }] : [])]} />
      )}
    </>
  );
  const rdmTog = view === "vms" && show !== "slow" && <Toggle on={f.rdm} onChange={(v) => set("rdm", v ? "1" : "")} label="Has RDMs" />;
  return (
    <>
      <div className="vml-head">
        <div><h1>Hosts and VMs</h1><Purpose /></div>
        <div className="tabs" role="tablist" aria-label="Show">
          <button type="button" role="tab" aria-selected={view === "vms"} onClick={() => tab(false)}>VMs<small>{s ? num(s.VMs) : ""}</small></button>
          <button type="button" role="tab" aria-selected={view === "hosts"} onClick={() => tab(true)}>ESXi hosts<small>{s ? num(s.Hosts) : ""}</small></button>
        </div>
      </div>

      {view === "vms" && (
        <nav className="vml-kpis" aria-label="At a glance">
          {aria && kpi(slowQ.data?.SlowTotal ?? est.data?.SlowTotal, "VMs slow now", kpiTo("slow"), "crit", (slowQ.data ?? est.data)?.SlowCapped ? "Only the worst VMs were checked against their normal, so there may be more. List the slow VMs" : "List the slow VMs", show === "slow", !!(slowQ.data ?? est.data)?.SlowCapped)}
          {mds && kpi(iss.single_fabric, "VMs on one fabric", kpiTo("problems", "fabric"), "warn", "List VMs with path problems: one fabric only, or blind paths", tileOn("problems", "fabric"))}
          {mds && kpi(s ? (iss.hba_not_logged_in ?? 0) + (iss.hba_not_zoned ?? 0) : undefined, "HBAs down or unzoned", "/vms?view=hosts&paths=problem&sort=paths", "warn", "HBAs not logged in to a switch, or in no zone. Opens the hosts with a path problem, worst first")}
          {mds && kpi(iss.path_host_blind, "Paths the host can't see", kpiTo("problems", "blind"), "crit", "List VMs with path problems: the LUN is zoned and masked, but the host does not see it", tileOn("problems", "blind"))}
        </nav>
      )}
      {showCauses && est.data && <Causes e={est.data} limit={causeN} />}
      {/* While the estate loads, hold the causes panel's place (its usual three rows), so the filters and table
          do not drop by ~180 px when it arrives (CLS 0.07 on a narrow window). */}
      {showCauses && est.isPending && (
        <section className="pn vml-causes" aria-hidden="true">
          <div className="ph"><h2><span className="skel" style={{ width: 170, height: 24 }} /></h2></div>
          <ol className="vml-clist">
            {[0, 1, 2].slice(0, causeN).map((i) => <li key={i}><span /><span className="skel" style={{ width: `${[60, 48, 54][i]}%` }} /><span /><span className="btn xs" style={{ visibility: "hidden" }}>Open</span></li>)}
          </ol>
        </section>
      )}

      <section className={`pn vml-filters${show !== "slow" && (f.host || (f.array && !arrayOpts.length) || f.group || f.director || f.minlat) || cause ? "" : " one-row"}`} aria-label="Filters">
        <FilterInput className="inp search" value={q} aria-label="Name" placeholder={view === "vms" ? "VM name" : "Host name or HBA WWPN"} onCommit={(v) => set("q", v)} />
        {barWide && placeSels}
        {!(view === "vms" && show === "slow") && (
          <Select size="sm" className="pt-sortsel" label="Sort by" prefix="Sort" value={sort} onChange={(v) => set("sort", v)}
            options={[...sorts.map(([k, label]) => ({ value: k, label })), ...(!sortExact ? [{ value: sort, label: sortFlip ? `${sortFlip}, reversed` : "column" }] : [])]} />
        )}
        {view === "vms" && (
          <div className="seg" role="group" aria-label="Show only">
            {/* Counts are in the strip above; the buttons stay short. */}
            <button type="button" aria-pressed={show === ""} onClick={() => update({ slow: "", problems: "", cause: "", tile: "" })}>All</button>
            {aria && <button type="button" aria-pressed={show === "slow"} onClick={() => update({ slow: "1", problems: "", cause: "", tile: "", ...slowDrops })}>Slow now</button>}
            <button type="button" aria-pressed={show === "problems"} onClick={() => update({ problems: "1", slow: "", cause: "", tile: "" })}>Path problems</button>
          </div>
        )}
        {view === "hosts" && (mds || paths) && (
          <Toggle on={!!paths} onChange={(v) => set("paths", v ? "problem" : "")} label="Path problems" count={pathProbs}
            title="Only hosts with no working path, storage on one fabric only, or an HBA down (not logged in to a switch, or in no zone)" />
        )}
        {barWide && rdmTog}
        {f.host && show !== "slow" && <Remove label={`Host ${f.host}`} onRemove={() => set("host", "")} />}
        {f.array && !arrayOpts.length && show !== "slow" && <Remove label={`On ${arrayLabel(f.array)}`} onRemove={() => set("array", "")} />}
        {f.group && show !== "slow" && <Remove label={groupLabel(f.group)} onRemove={() => set("group", "")} />}
        {f.director && show !== "slow" && <Remove label={directorLabel(f.director)} onRemove={() => set("director", "")} />}
        {f.minlat && show !== "slow" && <Remove label={`Writes ≥ ${f.minlat} ms`} onRemove={() => set("minlat", "")} />}
        {cause && <Remove label={causeLabel} onRemove={() => set("cause", "")} />}
        {active && <button type="button" className="linkish" onClick={() => clear()}>Clear</button>}
        {!barWide && (
          <MoreFilters className="vml-more" on={(f.vc ? 1 : 0) + (f.cluster ? 1 : 0) + (f.array && show !== "slow" ? 1 : 0) + (f.rdm && show !== "slow" ? 1 : 0)}>
            {placeSels}
            {rdmTog}
          </MoreFilters>
        )}
        <TeamViews />
        {view === "vms" && show === "slow"
          ? <ExportCSV path={slowListPath({ q, vc: f.vc, cluster: f.cluster, cause, sort: parseSlowSort(sp.get("ssort")).key, desc: parseSlowSort(sp.get("ssort")).desc }, { all: 1 })} what="slow VMs" />
          : <ExportCSV path={view === "vms" ? vmUrl : hostUrl} what={view === "vms" ? "VMs" : "ESXi hosts"} />}
      </section>

      {otherN > 0 && (
        <p className="note vml-other">
          {num(otherN)} {view === "vms" ? `ESXi host${otherN === 1 ? "" : "s"}` : `VM${otherN === 1 ? "" : "s"}`} match “{q}”.{" "}
          <button type="button" className="linkish" onClick={() => tab(view === "vms")}>Show {otherN === 1 ? "it" : "them"}</button>
        </p>
      )}
      <section className="pn pb vml-table st-1l">
        {view === "vms" && show === "slow" ? <SlowTable wide={isWide} est={est.data} q={q} vc={f.vc} cluster={f.cluster} cause={cause} onClear={active ? () => clear() : undefined} /> : view === "vms" ? (
          <PagedTable<VMRow>
            key="vms"
            queryKey={["vms", f, sort]}
            url={vmUrl}
            columns={vmCols(isWide, aria, mds || has(pr, ["UCS"]))}
            sort={sort}
            onSort={(s) => set("sort", s)}
            sortable={{ name: "name", vc: "vc", cluster: "cluster", datastore: "datastore", lat: "-lat", rlat: "-rlat", iops: "-iops", mbps: "-mbps", RDMs: "-rdms", Fabrics: "fabrics" }}
            label="VMs"
            note={aria ? "Latency, IOPS and MB/s: Aria, 15-minute average" : "No Aria configured: no VM latency, IOPS or MB/s."}
            onClear={active ? () => clear() : undefined}
            empty={emptyFor("VMs", "ESXi hosts")}
            rowHeight={46}
            fit
            uniform
            stats={vmStatRef}
          />
        ) : (
          <PagedTable<HostListRow>
            key="hosts"
            queryKey={["hosts", f.q, f.vc, f.cluster, paths, sort]}
            url={hostUrl}
            columns={isWide ? hostColumns : hostNarrow}
            sort={sort}
            onSort={(s) => set("sort", s)}
            sortable={{ name: "name", vc: "vc", cluster: "cluster", paths: "paths", FI: "fi", HBAs: "hbas", LUNs: "-luns", VMs: "-vms" }}
            label="ESXi hosts"
            onClear={active ? () => clear() : undefined}
            empty={emptyFor("ESXi hosts", "VMs")}
            rowHeight={36}
            fit
            uniform
          />
        )}
      </section>
    </>
  );
}


// The slow VMs, filtered and sorted by the API (/api/estate/slow?q=&sort=...): the page only draws them.
// Causes come with the estate, later; their names are joined here (38 causes, 200 VMs at most).
function SlowTable({ wide, est, q, vc, cluster, cause, onClear }: { wide: boolean; est?: Estate; q: string; vc: string; cluster: string; cause: string; onClear?: () => void }) {
  const [sp, setSp] = useSearchParams();
  const { key: sk, desc } = parseSlowSort(sp.get("ssort"));
  const sortBy = (k: SlowKey, d: boolean) => {
    const n = new URLSearchParams(sp);
    const v = slowSortParam(k, d);
    if (v) n.set("ssort", v);
    else n.delete("ssort");
    setFilters(setSp, sp, n);
  };
  const box = useRef<HTMLDivElement>(null);
  const top = useFillTop(box);
  // Every slow VM can be paged to, 200 at a time (not only the slowest 200).
  const [off, setOff] = useState(0);
  useEffect(() => setOff(0), [q, vc, cluster, cause, sk, desc]);
  const sq = useQuery(slowListFilteredQ({ q, vc, cluster, cause, sort: sk, desc, offset: off }) as ReturnType<typeof slowListQ>);
  const e = sq.data;
  const rows = e?.Slow ?? [];
  // The 24 h lines of every listed VM: one call, not one per row.
  const names = useMemo(() => rows.map(vmStatKey), [rows]);
  const lines = useQuery({ queryKey: ["rowstats-slow", names], queryFn: ({ signal }) => loadStats(names.map((n) => ["vm", n] as const), signal), enabled: names.length > 0, staleTime: 60_000, retry: false });
  const causeOf = useMemo(() => new Map((est?.Slow ?? []).map((v) => [`${v.VC}/${v.Name}`, v.Cause])), [est]);
  const causes = useMemo(() => new Map((est?.Causes ?? []).map((c) => [c.Key, c])), [est]);
  // The estate summary failed: say so, never a skeleton that loads for ever.
  if (!e && sq.isError) return <Failed error={sq.error} onRetry={() => sq.refetch()} />;
  if (!e) return (
    <div className="pt" aria-busy="true">
      <p className="note pt-count" aria-live="polite">Loading slow VMs…</p>
      <table><tbody>{Array.from({ length: 8 }, (_, i) => <tr key={i} className="pt-sk" style={{ height: 46 }}>{[0, 1, 2, 3, 4, 5, 6, 7].map((j) => <td key={j}><span className="skel" style={{ width: `${[70, 45, 60, 35, 55][(i + j) % 5]}%` }} /></td>)}</tr>)}</tbody></table>
    </div>
  );
  const listed = e.Listed ?? rows.length;
  const th = (k: SlowKey, label: string, n = true) => {
    const on = sk === k;
    return (
      <th className={n ? "n" : undefined} aria-sort={on ? (desc ? "descending" : "ascending") : undefined}>
        <button type="button" className={on ? "on" : undefined} onClick={() => sortBy(k, on ? !desc : k !== "name")}>
          {label}<SortMark on={on} desc={desc} />
        </button>
      </th>
    );
  };
  return (
    <div>
      {!onClear && <SlowShared />}
      {!onClear && <RankCauses />}
      <p className="note pt-count">{slowCount(e)} slow VMs: write ≥ {e.SlowMs} ms and ≥ ×{e.SlowRatio} their 4-week normal{slowShown(e.SlowTotal, listed, rows.length, e.Matched)}
        {!!e.SlowOutside && <span className="warn" title="Aria reports them, but no vCenter export has a VM of that vCenter and name (an export not read, or a name written otherwise)"> · {num(e.SlowOutside)} more in Aria only</span>}
        {(e.VMsAsOf || e.VMsUnknown) && <span className="warn"> · {e.StaleVCs?.length ? `${e.StaleVCs.join(", ")}: ` : ""}{e.VMsUnknown ? "not known" : `as of ${fmtTime(e.VMsAsOf!)}`}, Aria down</span>}
        {sq.isPlaceholderData && <span className="pt-upd">updating…</span>}</p>
      <div ref={box} className={`scroll pt-box${sq.isPlaceholderData ? " pt-busy" : ""}`} tabIndex={0} aria-label="Slow VMs table" style={{ maxHeight: `max(360px, calc(100dvh - ${top}px - 16px))` }}>
        {/* Fixed columns, like the paged lists: long names end in an ellipsis, never a sideways scroll at 1180 px
            (there the Normal column gives way; ×normal still says how far off it is). */}
        <table className="fixed" style={{ minWidth: wide ? 880 : 700 }}>
          <colgroup>{(wide ? [15, 13, 11, 9, 9, 11, 18, 14] : [17, 15, 13, 10, 12, 19, 14]).map((w, i) => <col key={i} style={{ width: `${w}%` }} />)}</colgroup>
          <thead><tr>{th("name", "VM", false)}<th>Cluster and host</th>{th("now", "Write latency")}{wide && th("normal", "Normal")}{th("ratio", "×normal")}<th title="Write latency over the last 24 hours">24 h</th><th>Cause</th><th>Fabrics</th></tr></thead>
          <tbody>
            {rows.map((v, i) => {
              const c = causes.get(v.Cause || causeOf.get(`${v.VC}/${v.Name}`) || "");
              return (
                <tr key={`${v.VC}/${v.Name}`} className={i === 0 && sk === "now" && desc ? "hot" : undefined}>
                  <td><Link to={`/vms/${enc(v.VC)}/${enc(v.Name)}`}><b>{v.Name}</b></Link></td>
                  <td>{v.Cluster ? <Link className="vml-cl" to={`/vms${qs({ slow: "1", vc: v.VC, cluster: v.Cluster })}`} title="Only this cluster's slow VMs">{v.Cluster}</Link> : <span className="muted">no host</span>}<Link className="sub" to={`/hosts/${enc(v.VC)}/${enc(v.Host)}`}>{v.Host}</Link></td>
                  <td className="n crit">{ms(v.Now)}</td>
                  {wide && <td className="n">{ms(v.Normal)}</td>}
                  <td className="n" title={v.Normal ? `Normal ${ms(v.Normal)}, 4-week median` : undefined}>{v.Normal && v.Now ? <b>{ratio(v.Now / v.Normal)}</b> : <span className="muted">–</span>}</td>
                  <td><StatLine s={lines.isPending ? undefined : lines.data?.[`vm|${vmStatKey(v)}`] ?? null} /></td>
                  <td>{c ? <><Link className="vml-cl" to={`/vms${qs({ slow: "1", cause: c.Key })}`} title="Only the slow VMs with this cause">{causeName(c)[0]}</Link><span className="sub">{causeName(c)[1]}</span></> : !est ? <span className="skel" style={{ width: "60%" }} /> : ""}</td>
                  <td>{v.Fabrics === 1 ? <span className="warn" title="no redundancy">one fabric</span> : v.Fabrics === 2 ? "A + B" : <span className="muted">not known</span>}</td>
                </tr>
              );
            })}
          </tbody>
        </table>
        {(() => {
          const all = e.Matched ?? e.SlowTotal, from = (e.Offset ?? 0) + 1, to = (e.Offset ?? 0) + rows.length;
          if (all <= rows.length && !off) return null;
          return (
            <div className="st-foot" aria-label="Slow VM pages">
              <span>{num(all)} slow VMs; {rows.length ? `${num(from)}–${num(to)} shown` : "none on this page"}</span>
              <span>
                <button type="button" className="more" disabled={off === 0} onClick={() => setOff(Math.max(0, off - 200))}>Previous 200</button>{" "}
                <button type="button" className="more" disabled={to >= all} onClick={() => setOff(off + 200)}>Next 200</button>
              </span>
            </div>
          );
        })()}
        {rows.length === 0 && <div className="empty pt-empty">No slow VMs match.{onClear && <> <button type="button" className="linkish" onClick={onClear}>Clear filters</button></>}</div>}
      </div>
    </div>
  );
}
