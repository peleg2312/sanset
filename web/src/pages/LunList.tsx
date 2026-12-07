import { useMemo, useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { createColumnHelper } from "@tanstack/react-table";
import { api, arrayLabel, bytes, enc, num, qs, type Estate, type LUNRow, type Summary } from "../api";
import { PagedTable } from "../components/PagedTable";
import { useDebounced } from "../components/SearchBox";
import { IOPSCell, LatencyCell, ReadCell, SparkCell } from "../components/Stats";

export const kindTag: Record<string, [string, string]> = {
  datastore: ["Datastore", "info"],
  rdm: ["RDM", "info"],
  unused: ["Unused", "warn"],
  conflict: ["Datastore and RDM", "crit"],
  openshift: ["OpenShift only", "info"],
};

type ArrayGroup = { Array: string; Group: string; Devices: number };

const gkey = (r: LUNRow) => (r.Array && r.Group ? `${r.Array}/${r.Group}` : "");

function usedBy(r: LUNRow) {
  if (r.RDMNoHosts) return <><span className="tag crit">stale RDM</span><span className="sub">{r.RDMNames || "VM"}, no host sees it</span></>;
  if (r.Kind === "datastore") return <>{r.DatastoreNames}<span className="sub">datastore, {num(r.VMs)} VM{r.VMs === 1 ? "" : "s"}, {num(r.Hosts)} hosts</span></>;
  if (r.Kind === "rdm") return <>{r.RDMNames}{r.RDMVMs > 3 ? ` +${r.RDMVMs - 3}` : ""}<span className="sub">RDM, {num(r.Hosts)} hosts see it</span></>;
  if (r.Kind === "conflict") return <><span className="tag crit">datastore and RDM</span><span className="sub">{r.DatastoreNames}; {r.RDMNames}</span></>;
  if (r.Kind === "unused") return <><span className="warn">Nothing</span><span className="sub">{num(r.Hosts)} hosts see it, no datastore or VM</span></>;
  return r.Kind;
}

const col = createColumnHelper<LUNRow>();
const columns = [
  col.accessor("NAA", {
    id: "naa", header: "Device and array", size: 170, cell: (c) => {
      const r = c.row.original;
      return <><Link className="mono" to={`/luns/${enc(r.NAA)}`}><b>{r.Device || `…${r.NAA.slice(-8)}`}</b></Link><span className="sub">{r.Array ? arrayLabel(r.Array) : "array not polled"}</span></>;
    },
  }),
  col.display({ id: "lat", header: "Group write latency", size: 170, meta: { num: true }, cell: (c) => gkey(c.row.original) ? <LatencyCell kind="group" name={gkey(c.row.original)} /> : <span className="muted">–</span> }),
  col.display({ id: "rlat", header: "Read", size: 110, meta: { num: true }, cell: (c) => gkey(c.row.original) ? <ReadCell kind="group" name={gkey(c.row.original)} /> : <span className="muted">–</span> }),
  col.display({ id: "spark", header: "Last 24 h", size: 100, cell: (c) => gkey(c.row.original) ? <SparkCell kind="group" name={gkey(c.row.original)} /> : null }),
  col.display({ id: "iops", header: "Group IOPS", size: 110, meta: { num: true }, cell: (c) => gkey(c.row.original) ? <IOPSCell kind="group" name={gkey(c.row.original)} /> : <span className="muted">–</span> }),
  col.accessor("Kind", { id: "kind", header: "Used by", size: 240, cell: (c) => usedBy(c.row.original) }),
  col.accessor("Group", { header: "Storage group and size", size: 200, cell: (c) => <>{c.getValue() || <span className="muted">–</span>}<span className="sub">{c.row.original.SizeBytes ? bytes(c.row.original.SizeBytes) : ""}</span></> }),
] as never[];

const kinds: [string, string][] = [["datastore", "VMware datastore"], ["rdm", "VMware RDM"], ["conflict", "Datastore and RDM"], ["unused", "Nothing (orphan)"], ["stale_rdm", "Stale RDM"], ["openshift", "OpenShift only"]];

export function LunList() {
  const [sp, setSp] = useSearchParams();
  const kind = sp.get("kind") ?? "";
  const array = sp.get("array") ?? "";
  const slow = sp.get("slow") === "1";
  const group = sp.get("group") ?? "";
  const sort = sp.get("sort") ?? "";
  const [q, setQ] = useState(sp.get("q") ?? "");
  const dq = useDebounced(q, 250);
  const sum = useQuery({ queryKey: ["summary"], queryFn: ({ signal }) => api<Summary>("/api/summary", signal) });
  const est = useQuery({ queryKey: ["estate"], queryFn: ({ signal }) => api<Estate>("/api/estate", signal), retry: false });
  const groups = useQuery({ queryKey: ["groups"], queryFn: ({ signal }) => api<ArrayGroup[]>("/api/groups", signal), retry: false });
  const arrays = useMemo(() => {
    const m = new Map<string, number>();
    for (const g of groups.data ?? []) m.set(g.Array, (m.get(g.Array) ?? 0) + g.Devices);
    return [...m].sort((a, b) => b[1] - a[1]);
  }, [groups.data]);
  const update = (kv: Record<string, string>) => {
    const n = new URLSearchParams(sp);
    for (const [k, v] of Object.entries(kv)) {
      if (v) n.set(k, v);
      else n.delete(k);
    }
    setSp(n, { replace: true });
  };
  const set = (k: string, v: string) => update({ [k]: v });
  const url = useMemo(() => (offset: number, limit: number) => `/api/luns${qs({ q: dq, kind, array, group, slow: slow ? "1" : "", sort, offset, limit })}`, [dq, kind, array, group, slow, sort]);
  const s = sum.data?.Summary;
  const counts = s?.LUNsByKind ?? {};
  const slowGroups = est.data?.Groups ?? [];
  const slowDevices = slowGroups.reduce((n, g) => n + ((groups.data ?? []).find((x) => x.Array === g.Array && x.Group === g.Name)?.Devices ?? 0), 0);
  const sorts: [string, string][] = [
    ["", slow ? "Slowest storage group first" : "NAA"],
    ["-lat", "Group write latency, slowest first"],
    ["-iops", "Group IOPS, busiest first"],
    ["-size", "Largest first"],
    ["-vms", "Most VMs first"],
    ["-hosts", "Seen by most hosts first"],
    ["kind", "Used by"],
    ["group", "Storage group"],
  ];
  const active = !!(q || kind || array || slow || group);
  return (
    <>
      <nav className="crumbs" aria-label="Breadcrumb"><b>LUNs and devices</b>{array && <> / <span>{arrayLabel(array)}</span></>}{group && <> / <span>Storage group {group.split("/")[1]} on {arrayLabel(group.split("/")[0])}</span></>}</nav>
      <div className="pagehead"><h1>LUNs and devices{s ? ` (${num(s.LUNs)})` : ""}</h1></div>

      <section className="pn filters" aria-label="Filters">
        <label className="fl" style={{ flex: "1 1 280px" }}>Device
          <input className="inp mono" type="search" value={q} placeholder="Device ID or NAA, part of it is enough" onChange={(e) => { setQ(e.target.value); set("q", e.target.value); }} />
        </label>
        <label className="fl">Used by
          <select className="sel" value={kind} onChange={(e) => set("kind", e.target.value)}>
            <option value="">Anything{s ? ` (${num(s.LUNs)})` : ""}</option>
            {kinds.map(([k, label]) => <option key={k} value={k}>{label} ({num(counts[k] ?? 0)})</option>)}
          </select>
        </label>
        <label className="fl">Array
          <select className="sel" value={array} onChange={(e) => set("array", e.target.value)}>
            <option value="">All arrays</option>
            {arrays.map(([a, n]) => <option key={a} value={a}>{arrayLabel(a)} ({num(n)})</option>)}
          </select>
        </label>
        <label className="fl">Sort by
          <select className="sel" value={sorts.some(([k]) => k === sort) ? sort : ""} onChange={(e) => set("sort", e.target.value)}>
            {sorts.map(([k, label]) => <option key={k} value={k}>{label}</option>)}
          </select>
        </label>
        <div className="fl" role="group" aria-label="Show only" style={{ flexBasis: "100%" }}>Show only
          <div className="togs">
            <div className="seg" role="radiogroup" aria-label="Health">
              <button type="button" aria-pressed={!slow} onClick={() => set("slow", "")}>All devices</button>
              <button type="button" aria-pressed={slow} onClick={() => update({ slow: "1", group: "" })}>
                In a slow storage group<small>{est.data ? num(slowDevices) : ""}</small>
              </button>
            </div>
            {group && <button type="button" className="tog" aria-pressed onClick={() => set("group", "")}>Group {group.split("/")[1]}</button>}
            {active && <button type="button" className="linkish" onClick={() => { setQ(""); setSp(new URLSearchParams(sort ? { sort } : {}), { replace: true }); }}>Clear filters</button>}
          </div>
          {slow && slowGroups.length > 0 && (
            <span className="note" style={{ fontWeight: 400 }}>
              Slow now: {slowGroups.slice(0, 6).map((g) => `${g.Name} on ${arrayLabel(g.Array)}`).join(", ")}{slowGroups.length > 6 ? `, and ${slowGroups.length - 6} more` : ""}.
            </span>
          )}
        </div>
      </section>

      <section className="pn pb">
        <PagedTable<LUNRow>
          queryKey={["luns", dq, kind, array, group, slow, sort]}
          url={url}
          columns={columns}
          sort={sort || (slow ? "" : "naa")}
          onSort={(v) => set("sort", v)}
          sortable={{ naa: "naa", lat: "-lat", iops: "-iops", kind: "kind", Group: "group" }}
          label="LUNs"
          height={720}
        />
      </section>
      <p className="note">Latency and IOPS are the device's storage group (Unisphere, 5 min). Per-device numbers are not pulled in bulk; open a device for them. Filtering, sorting and paging run on the server, across every device.</p>
    </>
  );
}
