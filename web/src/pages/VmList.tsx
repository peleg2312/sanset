import { useMemo, useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { createColumnHelper } from "@tanstack/react-table";
import { enc, qs, shortNAA, type HostRow, type VMRow } from "../api";
import { PagedTable } from "../components/PagedTable";
import { useDebounced } from "../components/SearchBox";

const vmCol = createColumnHelper<VMRow>();
const vmColumns = [
  vmCol.accessor("Name", { id: "name", header: "VM", cell: (c) => <Link to={`/vms/${enc(c.row.original.VC)}/${enc(c.getValue())}`}><b>{c.getValue()}</b></Link> }),
  vmCol.accessor("VC", { id: "vc", header: "vCenter" }),
  vmCol.accessor("Cluster", { id: "cluster", header: "Cluster and host", cell: (c) => (
    <span>{c.getValue()}<br /><Link className="note" to={`/hosts/${enc(c.row.original.VC)}/${enc(c.row.original.Host)}`}>{c.row.original.Host}</Link></span>
  ) }),
  vmCol.accessor("Datastore", { id: "datastore", header: "Datastore and device", cell: (c) => (
    <span>{c.getValue() || <span className="muted">none</span>}<br />
      {c.row.original.DatastoreNAA && <Link className="mono note" to={`/luns/${enc(c.row.original.DatastoreNAA)}`}>{shortNAA(c.row.original.DatastoreNAA)}</Link>}</span>
  ) }),
  vmCol.accessor("RDMs", { header: "RDMs", meta: { num: true } }),
  vmCol.accessor("Paths", { header: "Paths", meta: { num: true } }),
  vmCol.accessor("BlindPaths", { header: "Status", cell: (c) => c.getValue() > 0
    ? <span className="tag crit">{c.getValue()} path{c.getValue() > 1 ? "s" : ""}: host does not see LUN</span>
    : c.row.original.Paths === 0 ? <span className="tag warn">no path</span>
    : c.row.original.Fabrics === 1 ? <span className="tag crit">one fabric only</span> : <span className="tag ok">ok</span> }),
] as never[];

const hostCol = createColumnHelper<HostRow>();
const hostColumns = [
  hostCol.accessor("Name", { id: "name", header: "ESXi host", cell: (c) => <Link to={`/hosts/${enc(c.row.original.VC)}/${enc(c.getValue())}`}><b>{c.getValue()}</b></Link> }),
  hostCol.accessor("VC", { id: "vc", header: "vCenter" }),
  hostCol.accessor("Cluster", { id: "cluster", header: "Cluster" }),
  hostCol.accessor("FI", { header: "Fabric interconnect" }),
  hostCol.accessor("HBAs", { header: "HBAs", meta: { num: true } }),
  hostCol.accessor("LUNs", { header: "LUNs seen", meta: { num: true } }),
  hostCol.accessor("VMs", { header: "VMs", meta: { num: true } }),
] as never[];

export function VmList() {
  const [sp, setSp] = useSearchParams();
  const view = sp.get("view") === "hosts" ? "hosts" : "vms";
  const set = (k: string, v: string) => {
    const n = new URLSearchParams(sp);
    if (v) n.set(k, v);
    else n.delete(k);
    setSp(n, { replace: true });
  };
  const [q, setQ] = useState(sp.get("q") ?? "");
  const dq = useDebounced(q, 250);
  const f = { q: dq, vc: sp.get("vc") ?? "", cluster: sp.get("cluster") ?? "", host: sp.get("host") ?? "", rdm: sp.get("rdm") === "1", problems: sp.get("problems") === "1" };
  const sort = sp.get("sort") ?? (view === "vms" ? "cluster" : "name");
  const vmUrl = useMemo(() => (offset: number, limit: number) => `/api/vms${qs({ ...f, sort, offset, limit })}`, [JSON.stringify(f), sort]);
  const hostUrl = useMemo(() => (offset: number, limit: number) => `/api/hosts${qs({ q: f.q, vc: f.vc, cluster: f.cluster, sort, offset, limit })}`, [JSON.stringify(f), sort]);

  return (
    <>
      <div>
        <h1>Hosts and VMs</h1>
        <p className="note">Inventory from kuparashit. Filtering, sorting and paging run on the server.</p>
      </div>
      <div className="toolbar">
        <div className="seg" role="group" aria-label="Show">
          <button type="button" aria-pressed={view === "vms"} onClick={() => setSp(new URLSearchParams({ q }))}>VMs</button>
          <button type="button" aria-pressed={view === "hosts"} onClick={() => setSp(new URLSearchParams({ view: "hosts", q }))}>ESXi hosts</button>
        </div>
        <label className="fl">Name starts with
          <input className="inp" type="search" value={q} onChange={(e) => { setQ(e.target.value); set("q", e.target.value); }} />
        </label>
        <label className="fl">vCenter
          <input className="inp" value={f.vc} onChange={(e) => set("vc", e.target.value)} placeholder="any" />
        </label>
        <label className="fl">Cluster
          <input className="inp" value={f.cluster} onChange={(e) => set("cluster", e.target.value)} placeholder="any" />
        </label>
        {view === "vms" && (
          <>
            <label className="chk"><input type="checkbox" checked={f.rdm} onChange={(e) => set("rdm", e.target.checked ? "1" : "")} /> Has an RDM</label>
            <label className="chk"><input type="checkbox" checked={f.problems} onChange={(e) => set("problems", e.target.checked ? "1" : "")} /> Path problems only</label>
          </>
        )}
      </div>
      <section className="pn pb">
        {view === "vms" ? (
          <PagedTable<VMRow>
            queryKey={["vms", f, sort]}
            url={vmUrl}
            columns={vmColumns}
            sort={sort}
            onSort={(s) => set("sort", s)}
            sortable={{ name: "name", vc: "vc", cluster: "cluster", datastore: "datastore" }}
            label="VMs"
          />
        ) : (
          <PagedTable<HostRow>
            queryKey={["hosts", f.q, f.vc, f.cluster, sort]}
            url={hostUrl}
            columns={hostColumns}
            sort={sort}
            onSort={(s) => set("sort", s)}
            sortable={{ name: "name", vc: "vc", cluster: "cluster" }}
            label="ESXi hosts"
          />
        )}
      </section>
    </>
  );
}
