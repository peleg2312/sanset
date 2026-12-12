import "./storage.css";
import { useMemo, type ReactNode } from "react";
import { useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { createColumnHelper } from "@tanstack/react-table";
import { api, arrayHref, arrayLabel, bytes, enc, ioMixText, notReadName, num, platformName, platformOf, qs, type Estate, type LUNRow, type Summary } from "../api";
import { PagedTable, rowStat, useWide } from "../components/PagedTable";
import type { RowStat } from "../components/Stats";
import { unusedLabel, unusedState } from "../lunuse";
import { ExportCSV } from "../components/ExportCSV";
import { FilterInput } from "../components/FilterInput";
import { Select } from "../components/Select";
import { MoreFilters, useArrayOpts, useVcOpts } from "../components/ListFilters";
import { StatIOPS, StatLine, StatMBps, StatRead, StatWrite, useStat } from "../components/Stats";
import { href } from "../base";
import { StaleNote } from "../components/Stale";
import { Purpose } from "../components/Purpose";
import { has, usePresent, type Need } from "../components/present";
import { ObjectNotes } from "../components/Memory";
import { setFilters } from "../components/urlState";
import { TeamViews } from "../components/TeamViews";
import { objectHref } from "../links";

export type ArrayGroup = { Array: string; Group: string; Devices: number; OwnDevices: number };
/** An ONTAP volume with no LUN in the list (NAS), from /api/ontap/volumes. */
/** Trident names a volume trident_pvc_<uuid>: the PV is pvc-<uuid>. */
const tridentPV = (vol: string) => /^trident_pvc_[0-9a-f_]{36}$/.test(vol) ? `pvc-${vol.slice(12).replaceAll("_", "-")}` : "";
export type OntapVol = { Cluster: string; SVM: string; Name: string; Aggr: string; Type: string; SizeBytes: number };

/** "DS_A, DS_B": each datastore name opens its page. */
function dsLinks(names: string) {
  const list = (names || "").split(", ").filter(Boolean);
  return <>{list.map((n, i) => <span key={n}>{i > 0 && ", "}<a href={href(objectHref("datastore", { name: n }))}>{n}</a></span>)}</>;
}
const gkey = (r: LUNRow) => (r.Array && r.Group ? `${r.Array}/${r.Group}` : "");
// Every LUN with a polled array has numbers: its own (NetApp LUN, PowerFlex volume, PowerMax device when the
// per-device pull is on), else its PowerMax storage group's (Scope "group").
const hasStat = (r: LUNRow) => !!(gkey(r) || r.System);
export const lunStatRef = (r: LUNRow) => (hasStat(r) ? (["lun", r.NAA] as const) : null);

// Rows of one storage group sit together (sorted by group latency): where a row shows its group's numbers,
// they show on the group's first row and are quiet on the rows after, so the eye finds each group once.
type Ctx = { row: { index: number; original: LUNRow }; table: { getRowModel: () => { rows: { original: LUNRow }[] } } };
const repeat = (c: Ctx) => {
  const k = gkey(c.row.original);
  const prev = c.table.getRowModel().rows[c.row.index - 1];
  return !!k && !!prev && gkey(prev.original) === k && rowStat(c)?.Scope === "group";
};
const groupCell = (c: Ctx, el: ReactNode) => repeat(c) ? <span className="st-rep" title="Same storage group as the row above">{el}</span> : el;
// A storage group's number on a device row says so: the device has no numbers of its own.
const statCell = (c: Ctx, el: ReactNode) => {
  if (!hasStat(c.row.original)) return <span className="muted">–</span>;
  const s = rowStat(c);
  return groupCell(c, s?.Scope === "group" ? <span className="st-grp" title={`Storage group ${c.row.original.Group}: this device has no numbers of its own`}>{el}<small>group</small></span> : el);
};

function usedBy(r: LUNRow, st?: RowStat) {
  if (r.RDMNoHosts) return <><span className="tag crit" title="A VM still maps this LUN directly (RDM), but no ESXi host sees it: the VM's disk is broken or left over">stale RDM</span><span className="sub">{r.RDMNames || "VM"}, no host sees it</span></>;
  if (r.Kind === "datastore") return <>{dsLinks(r.DatastoreNames)}<span className="sub">datastore, {num(r.VMs)} VM{r.VMs === 1 ? "" : "s"}, {num(r.Hosts)} host{r.Hosts === 1 ? "" : "s"}</span></>;
  if (r.Kind === "rdm") return <><span title={r.RDMNames}>{r.RDMNames}</span>{r.RDMVMs > 3 ? ` +${r.RDMVMs - 3}` : ""}<span className="sub" title="Raw device mapping: the VM uses the LUN directly, not through a datastore">RDM, {num(r.Hosts)} host{r.Hosts === 1 ? " sees" : "s see"} it</span></>;
  if (r.Kind === "conflict") return <><span className="tag crit" title="One LUN used as a datastore and also mapped directly to a VM (RDM): two users write to it">datastore and RDM</span><span className="sub">{r.DatastoreNames}; {r.RDMNames}</span></>;
  // I/O on a LUN nothing in VMware or OpenShift uses: someone SANset does not see uses it. Never "Unused" (review F28).
  const io = unusedState(r.Kind, st?.IOPS, st?.Scope);
  if (io === "io") return <><span className="crit" title="SANset sees no datastore, RDM or OpenShift volume on it, yet it does I/O: a user outside VMware and OpenShift (a physical host, a backup proxy). Do not remove it.">{unusedLabel(io)}</span><span className="sub">but I/O seen ({num(Math.round(st?.IOPS ?? 0))} IOPS); {num(r.Hosts)} host{r.Hosts === 1 ? " sees" : "s see"} it</span></>;
  if (io === "group-io") return <><span className="warn" title="No datastore, RDM or OpenShift volume on it. Its storage group does I/O and this device has no numbers of its own, so SANset cannot say it is idle.">{unusedLabel(io)}</span><span className="sub">its group does I/O, its own not read; {num(r.Hosts)} host{r.Hosts === 1 ? " sees" : "s see"} it</span></>;
  if (r.Kind === "unused") return <><span className="warn">Unused</span><span className="sub" title={r.Hosts === 1 ? "Only one host sees it and nothing uses it: often that host's boot LUN. Check before removing." : undefined}>{r.Hosts === 1 ? "1 host sees it, maybe its boot LUN" : `${num(r.Hosts)} hosts see it, no datastore or VM`}</span></>;
  if (r.Kind === "openshift") return <><a href={href(`/ocp${qs({ q: r.NAA })}`)} title="Open its OpenShift volume: the claim, cluster and pods">OpenShift claim</a><span className="sub" title="PV: an OpenShift persistent volume">PV, no datastore or RDM{r.Hosts ? `; ${num(r.Hosts)} ESXi host${r.Hosts === 1 ? " sees" : "s see"} it` : ""}</span></>;
  if (r.Kind === "no_host") return <NoHost r={r} />;
  if (r.Kind === "no_naa") return <><span className="muted" title="Harvest reports this LUN without a serial, so SANset cannot match it to the devices hosts see">Not known</span><span className="sub">no serial from Harvest</span></>;
  return r.Kind;
}

// "No host" only where SANset reads the hosts: with no vCenter, who uses the LUN is not known.
function NoHost({ r }: { r: LUNRow }) {
  const pr = usePresent();
  if (!has(pr, ["VMware"])) {
    return <><span className="muted">Host not known</span><span className="sub">{r.Group ? `in ${r.Group}; ` : ""}no vCenter configured{has(pr, ["OpenShift"]) ? ", no PV" : ""}</span></>;
  }
  return <><span className="warn">No host</span><span className="sub">{r.Group ? `in ${r.Group}, no ESXi host or PV` : r.System ? "no ESXi host or PV" : "in no storage group, no host"}</span></>;
}

const col = createColumnHelper<LUNRow>();
export const lunColumns = [
  col.accessor("NAA", {
    id: "naa", header: "LUN", size: 200, cell: (c) => {
      const r = c.row.original;
      const pf = platformOf(r.NAA);
      // NetApp: the LUN name and its cluster (Volume is "svm/volume/lun"); PowerFlex: the volume and its system.
      const name = r.Device || (r.Volume ? r.Volume.split("/").pop() : "") || `…${r.NAA.slice(-8)}`;
      if (r.NotRead) {
        // The device's array is not read: say that, not "array not polled" or unmapped.
        const u = r.NotRead;
        return <><a className="mono" href={href(`/luns/${enc(r.NAA)}`)}><b>{`…${r.NAA.slice(-8)}`}</b></a><span className="sub"><a className="lul-arr warn" href={href(arrayHref(u.Array))} title={`${u.Reason}. Open it`}>{notReadName(u)} not read</a>{r.Site ? ` · ${r.Site}` : ""}</span></>;
      }
      const where = r.Array ? arrayLabel(r.Array) : r.System ? `${pf ? platformName[pf] : ""} ${r.System}`.trim() : pf ? platformName[pf] : "array not polled";
      const sys = r.Array || r.System;
      // The array is one click away, like the host under a VM in Hosts and VMs.
      return <><a className="mono" href={href(`/luns/${enc(r.NAA)}`)} title={r.Volume || undefined}><b>{name}</b></a><span className="sub">{sys ? <a className="lul-arr" href={href(arrayHref(sys, undefined, pf))} title={`Open ${where}`}>{where}</a> : where}{r.Site ? ` · ${r.Site}` : ""}</span></>;
    },
  }),
  col.accessor("Kind", { id: "kind", header: "Used by", size: 160, cell: (c) => usedBy(c.row.original, rowStat(c)) }),
  col.accessor("Group", { id: "group", header: "Storage group", size: 165, cell: (c) => <>{!c.getValue() ? <span className="muted">–</span> : groupCell(c, gkey(c.row.original) ? <><a className="st-glink" href={href(objectHref("sg", { array: c.row.original.Array, sg: c.getValue() }))} title={`Open storage group ${c.getValue()}`}>{c.getValue()}</a> <a className="note st-glist" href={href(`/luns?group=${enc(gkey(c.row.original))}`)} title={`${c.getValue()}: only this group's LUNs in this list`} aria-label={`Only ${c.getValue()}'s LUNs`}>≡</a></> : <>{c.getValue()}</>)}</> }),
  col.accessor("SizeBytes", { id: "size", header: "Size", size: 90, meta: { num: true }, cell: (c) => bytes(c.getValue()) || <span className="muted">–</span> }),
  col.display({ id: "lat", header: "Write", size: 120, meta: { num: true, title: "Write latency of this LUN. A PowerMax device without numbers of its own shows its storage group's (marked group)" }, cell: (c) => statCell(c, <StatWrite s={rowStat(c)} />) }),
  col.display({ id: "rlat", header: "Read", size: 112, meta: { num: true, title: "Read latency of this LUN, or of its storage group (marked group)" }, cell: (c) => statCell(c, <StatRead s={rowStat(c)} />) }),
  col.display({ id: "spark", header: "24 h", size: 82, meta: { title: "Write latency over the last 24 hours" }, cell: (c) => hasStat(c.row.original) ? groupCell(c, <StatLine s={rowStat(c)} />) : null }),
  col.display({ id: "iops", header: "IOPS", size: 120, meta: { num: true, title: "I/O per second of this LUN, or of its whole storage group (marked group): 15-minute average, the highest array sample below. Hover: read and write where the source splits them" }, cell: (c) => statCell(c, <StatIOPS s={rowStat(c)} />) }),
  col.display({ id: "mbps", header: "MB/s", size: 78, meta: { num: true, title: "Throughput of this LUN (read + write), or of its whole storage group (marked group): 15-minute average, the highest array sample below. Hover: read and write where the source splits them" }, cell: (c) => statCell(c, <StatMBps s={rowStat(c)} />) }),
] as never[];

// Under 1440 px wide the Read and Last 24 h columns are left out, so the table needs no sideways scroll and
// the storage group name is not cut (the full set needs ~1,045 px; at 1280, Windows 150%, the table has ~935).
export const LUN_WIDE_PX = 1480;
// The narrow set gives Size and IOPS' spare room to Write, so "19.5 ms ×4.6" is not cut at 1180 px.
const narrowSize: Record<string, number> = { naa: 214, kind: 174, group: 148, size: 78, lat: 128, iops: 96 };
export const lunNarrow = lunColumns
  .filter((c: { id?: string }) => c.id !== "rlat" && c.id !== "spark")
  .map((c: { id?: string; size?: number }) => (c.id && narrowSize[c.id] ? { ...c, size: narrowSize[c.id] } : c)) as never[];

// Default sort: slowest LUN (or its storage group) first, so the first screen shows the latency that matters.
const DEF_SORT = "-lat";
// The uses that answer "can I take it back": biggest first, not slowest group (an unused LUN's group speed says nothing).
const spare = new Set(["unused", "orphan", "no_host", "stale_rdm"]);
const defSort = (kind: string) => (spare.has(kind) ? "-size" : DEF_SORT);

// A use only shows as a filter where the site has the source that finds it.
const kindNeeds: Record<string, Need[]> = { datastore: ["VMware"], rdm: ["VMware"], conflict: ["VMware"], unused: ["VMware"], stale_rdm: ["VMware"], openshift: ["OpenShift"], no_host: ["PowerMax", "PowerFlex", "NetApp"], no_naa: ["NetApp"], orphan: ["VMware", "PowerMax", "PowerFlex", "NetApp"] };
const kinds: [string, string][] = [["datastore", "VMware datastore"], ["rdm", "VMware RDM"], ["conflict", "Datastore and RDM"], ["unused", "Unused"], ["stale_rdm", "Stale RDM"], ["openshift", "OpenShift"], ["no_host", "No host"], ["no_naa", "NetApp, no serial"], ["orphan", "Unused or no host"]];

export function LunList() {
  const [sp, setSp] = useSearchParams();
  const kind = sp.get("kind") ?? "";
  const array = sp.get("array") ?? "";
  const platform = array ? sp.get("platform") ?? "" : ""; // a NetApp cluster and a PowerFlex system may share a name
  const vc = sp.get("vc") ?? "";
  const slow = sp.get("slow") === "1";
  const group = sp.get("group") ?? "";
  // Storage group names repeat across arrays: a group is "array/name" (an old ?array=X&group=NAME link still works).
  const [groupArray, groupName] = group.includes("/") ? [group.slice(0, group.indexOf("/")), group.slice(group.indexOf("/") + 1)] : [array, group];
  // A PowerFlex volume, "system/volume": its names repeat across systems.
  const pfvolume = sp.get("pfvolume") ?? "";
  // A size floor in GiB (from Ask: "LUNs over 1 TB").
  const mingb = sp.get("mingb") ?? "";
  const def = defSort(kind);
  const sort = sp.get("sort") ?? def;
  const isWide = useWide(LUN_WIDE_PX);
  // Below 1320 px the bar keeps one row: Used by, vCenter and Sort fold into "More filters".
  const barWide = useWide(1320);
  const q = sp.get("q") ?? "";
  const sum = useQuery({ queryKey: ["summary"], queryFn: ({ signal }) => api<Summary>("/api/summary", signal) });
  const est = useQuery({ queryKey: ["estate"], queryFn: ({ signal }) => api<Estate>("/api/estate", signal), retry: false });
  // A NetApp cluster's volumes with no LUN (NAS): one line under the filters, so a volume search hit lands on it.
  const vols = useQuery({ queryKey: ["ontapvols", array, q], queryFn: ({ signal }) => api<{ Rows: OntapVol[]; Total: number }>(`/api/ontap/volumes${qs({ cluster: array, q })}`, signal), enabled: !!array && (!platform || platform === "ontap"), retry: false });
  // One storage group: its I/O size and read share, one line.
  const gstat = useStat(group.includes("/") ? group : "", "group");
  const groups = useQuery({ queryKey: ["groups"], queryFn: ({ signal }) => api<ArrayGroup[]>("/api/groups", signal), retry: false });
  const update = (kv: Record<string, string>) => {
    const n = new URLSearchParams(sp);
    for (const [k, v] of Object.entries(kv)) {
      if (v) n.set(k, v);
      else n.delete(k);
    }
    setFilters(setSp, sp, n);
  };
  const set = (k: string, v: string) => update({ [k]: v });
  const setSort = (v: string) => set("sort", v === def ? "" : v);
  // One set of list parameters for both the request and the cache key, so a filter can never change the
  // rows asked for without changing the key (?pfvolume= once missed the key: its rows stayed after "remove").
  const params = useMemo(() => ({ q, kind, array, platform, vc, group, pfvolume, mingb, slow: slow ? "1" : "", sort }), [q, kind, array, platform, vc, group, pfvolume, mingb, slow, sort]);
  const url = useMemo(() => (offset: number, limit: number) => `/api/luns${qs({ ...params, offset, limit })}`, [params]);
  const s = sum.data?.Summary;
  const counts = s?.LUNsByKind ?? {};
  const slowGroups = est.data?.Groups ?? [];
  const slowDevices = useMemo(() => {
    const dev = new Map((groups.data ?? []).map((x) => [`${x.Array}/${x.Group}`, x.Devices]));
    return slowGroups.reduce((n, g) => n + (dev.get(`${g.Array}/${g.Name}`) ?? 0), 0);
  }, [groups.data, slowGroups]);
  const vmw = has(sum.data?.Present, ["VMware"]);
  const sorts: [string, string][] = ([
    ["-lat", "Slowest"],
    ["-iops", "Busiest"],
    ["-mbps", "Most throughput"],
    ["-iopsmax", "Highest IOPS max"],
    ["-mbpsmax", "Highest MB/s max"],
    ["-size", "Largest"],
    ["-vms", "Most VMs"],
    ["-hosts", "Most hosts"],
    ["naa", "NAA"],
    ["kind", "Used by"],
    ["group", "Storage group"],
  ] as [string, string][]).filter(([k]) => vmw || (k !== "-vms" && k !== "-hosts")); // no vCenter: VM and host counts are not known
  const active = !!(q || kind || array || vc || slow || group || pfvolume || mingb);
  // Options cascade (/api/facets): the arrays a vCenter's hosts use, the vCenters whose hosts see an array.
  const arrayOpts = useArrayOpts({ vc });
  const vcOpts = useVcOpts({ array }, "LUNs");
  // A column header can sort the other way round than the select offers: name it, never show the default instead.
  const sortExact = sorts.some(([k]) => k === sort);
  const sortFlip = sorts.find(([k]) => k.replace(/^-/, "") === sort.replace(/^-/, ""))?.[1];
  const clear = (keepQ = false) => setFilters(setSp, sp, new URLSearchParams({ ...(sp.get("sort") && sort !== DEF_SORT ? { sort } : {}), ...(keepQ && q ? { q } : {}) }));
  // Nothing matched: what was searched, where it looks, and the next thing to try.
  const others = !!(kind || array || vc || slow || group || pfvolume || mingb);
  const empty = (
    <>
      {q ? <>No LUN has “<b>{q}</b>” in its NAA, LUN number, storage group or volume{others ? ", with the filters set" : ""}. Try fewer characters; a VM, host or datastore name goes in the search at the top. </>
        : array && (vols.data?.Total ?? 0) > 0 && !kind && !slow ? <>{arrayLabel(array)} has no LUN in this list: its {num(vols.data!.Total)} volumes are NAS or NVMe, listed above. <a href={href(`/ocp${qs({ backend: "ontap" })}`)}>OpenShift volumes on NetApp</a>. </>
        : <>No LUNs match the filters set. </>}
      {others && <button type="button" className="linkish" onClick={() => clear(true)}>{q ? "Clear the other filters" : "Clear filters"}</button>}
      {q && !others && <button type="button" className="linkish" onClick={() => clear()}>Clear the search</button>}
    </>
  );
  const usedBy = (
    <Select size="sm" label="Used by" prefix="Used by" value={kind} onChange={(v) => set("kind", v)}
      options={[{ value: "", label: "All" }, ...kinds.filter(([k]) => k === kind || has(sum.data?.Present, kindNeeds[k])).map(([k, label]) => ({ value: k, label: k === "no_host" && !vmw ? "Host not known" : label, count: counts[k] ?? 0 }))]} />
  );
  const arraySel = (
    <Select size="sm" label="Array" prefix="Array" value={array} onChange={(v) => update({ array: v, platform: "" })}
      options={[{ value: "", label: "All" }, ...arrayOpts, ...(array && !arrayOpts.some((o) => o.value === array) ? [{ value: array, label: arrayLabel(array), count: 0 }] : [])]} />
  );
  const vcSel = vmw && (vcOpts.length > 0 || vc) && (
    <Select size="sm" label="vCenter" prefix="vCenter" value={vc} onChange={(v) => set("vc", v)}
      options={[{ value: "", label: "All" }, ...vcOpts, ...(vc && !vcOpts.some((o) => o.value === vc) ? [{ value: vc, label: vc, count: 0 }] : [])]} />
  );
  const sortSel = (
    <Select size="sm" className={barWide ? "st-push" : undefined} label="Sort by" prefix="Sort" value={sort} onChange={setSort}
      options={[...sorts.map(([k, label]) => ({ value: k, label })), ...(!sortExact ? [{ value: sort, label: sortFlip ? `${sortFlip}, reversed` : "column" }] : [])]} />
  );
  return (
    <>
      <div className="st-head"><div><h1>LUNs{s && <small>{num(s.LUNs)}{s.Snapshots ? ` · ${num(s.Snapshots)} snapshot${s.Snapshots === 1 ? "" : "s"}` : ""}</small>}</h1><Purpose /></div></div>
      <StaleNote types={["unisphere", "powerflex"]} arrays={array || groupArray ? [array || groupArray] : undefined} />

      <section className={`pn st-bar st-lunbar lul-bar${group || pfvolume || mingb ? "" : " one-row"}`} aria-label="Filters">
        <FilterInput className="inp search mono st-q" aria-label="NAA, LUN, group, array or volume" value={q} placeholder={barWide ? "NAA, LUN, group or volume" : "NAA, LUN or group"} title="NAA, LUN number, storage group or volume" onCommit={(v) => set("q", v)} />
        {barWide && usedBy}
        {arraySel}
        {barWide && vcSel}
        <div className="seg" role="group" aria-label="Health">
          <button type="button" aria-pressed={!slow} onClick={() => set("slow", "")}>All</button>
          <button type="button" aria-pressed={slow} onClick={() => update({ slow: "1", group: "" })}>
            In a slow group<small>{est.data ? num(slowDevices) : ""}</small>
          </button>
        </div>
        {group && <button type="button" className="tog st-x lul-pill" aria-pressed onClick={() => set("group", "")} title="Remove this filter" aria-label={`Remove filter: ${groupName}${groupArray ? ` on ${arrayLabel(groupArray)}` : ""}`}>{groupName}{groupArray ? <> on {arrayLabel(groupArray)}</> : null}<span aria-hidden="true">×</span></button>}
        {pfvolume && <button type="button" className="tog lul-pill" aria-pressed onClick={() => set("pfvolume", "")} title="Remove this filter">{pfvolume.slice(pfvolume.indexOf("/") + 1)} on PowerFlex {pfvolume.slice(0, pfvolume.indexOf("/"))}</button>}
        {mingb && <button type="button" className="tog st-x lul-pill" aria-pressed onClick={() => set("mingb", "")} title="Remove this filter" aria-label={`Remove filter: at least ${bytes(Number(mingb) * 2 ** 30)}`}>At least {bytes(Number(mingb) * 2 ** 30)}<span aria-hidden="true">×</span></button>}
        {active && <button type="button" className="linkish lul-pill" onClick={() => clear()}>Clear</button>}
        {barWide ? sortSel : (
          <MoreFilters className="st-push" on={(kind ? 1 : 0) + (vc ? 1 : 0) + (sort !== def ? 1 : 0)}>
            {usedBy}
            {vcSel}
            {sortSel}
          </MoreFilters>
        )}
        <TeamViews />
        <ExportCSV path={url} what="LUNs" />
      </section>
      {slow && slowGroups.length > 0 && (
        <p className="note st-sub">
          Slow now:{" "}
          {slowGroups.slice(0, 6).map((g, i) => (
            <span key={`${g.Array}/${g.Name}`}>{i ? ", " : ""}<button type="button" className="linkish" title="Only this group's LUNs" onClick={() => update({ group: `${g.Array}/${g.Name}`, slow: "" })}>{g.Name}</button> <span className="muted">{arrayLabel(g.Array)}</span></span>
          ))}
          {slowGroups.length > 6 ? `, +${slowGroups.length - 6} more` : ""}
        </p>
      )}

      {spare.has(kind) && (
        <p className="note st-sub">
          Before removing one: <a href={href(`/reclaim${qs({ kind: "lun", where: array })}`)}>Reclaim</a> says which are safe to take back, and why.
        </p>
      )}
      {ioMixText(gstat.data) && <p className="note st-sub">{groupName}: {ioMixText(gstat.data)}</p>}
      {(vols.data?.Total ?? 0) > 0 && (
        <p className="note st-sub lul-vols" title="NetApp volumes on this cluster that hold no LUN: NAS (NFS or SMB) or NVMe namespaces">
          <span>Volumes with no LUN <span className="muted">({num(vols.data!.Total)})</span>:{" "}
          {vols.data!.Rows.slice(0, 12).map((v, i) => {
            const pv = tridentPV(v.Name);
            const name = <b className="mono">{v.SVM}/{v.Name}</b>;
            return <span key={`${v.SVM}/${v.Name}`}>{i ? ", " : ""}{pv ? <a href={href(`/ocp${qs({ q: pv })}`)} title="Trident volume: open its OpenShift claim">{name}</a> : name} <span className="muted">{bytes(v.SizeBytes)}{v.Type === "dp" ? ", mirror" : ""}</span></span>;
          })}</span>
          {vols.data!.Total > 12 ? <span className="lul-more">+{num(vols.data!.Total - 12)} more</span> : null}
        </p>
      )}

      <section className="pn pb st-1l">
        <PagedTable<LUNRow>
          queryKey={["luns", params]}
          url={url}
          columns={isWide ? lunColumns : lunNarrow}
          sort={sort}
          onSort={setSort}
          sortable={{ naa: "naa", lat: "-lat", iops: "-iops", mbps: "-mbps", kind: "kind", group: "group", size: "-size" }}
          label="LUNs"
          note="Numbers per LUN; a PowerMax device with none of its own shows its storage group's"
          onClear={active ? () => clear() : undefined}
          empty={empty}
          rowHeight={46}
          fit
          uniform
          stats={lunStatRef}
        />
      </section>
      {group.includes("/") ? <ObjectNotes object={`sg:${group}`} label={`storage group ${groupName}`} />
        : array && !group ? <ObjectNotes object={`array:${array}`} label={arrayLabel(array)} /> : null}
    </>
  );
}
