import { useMemo, useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { createColumnHelper } from "@tanstack/react-table";
import { api, bytes, enc, num, qs, type LUNRow, type Summary } from "../api";
import { PagedTable } from "../components/PagedTable";
import { useDebounced } from "../components/SearchBox";

export const kindTag: Record<string, [string, string]> = {
  datastore: ["Datastore", "info"],
  rdm: ["RDM", "info"],
  unused: ["Unused", "warn"],
  conflict: ["Datastore and RDM", "crit"],
  openshift: ["OpenShift only", "info"],
};

const col = createColumnHelper<LUNRow>();
const columns = [
  col.accessor("NAA", { id: "naa", header: "Device (NAA)", cell: (c) => <Link className="mono" to={`/luns/${enc(c.getValue())}`}>{c.getValue()}</Link> }),
  col.accessor("Kind", { id: "kind", header: "Use", cell: (c) => {
    const [label, tone] = kindTag[c.getValue()] ?? [c.getValue(), "info"];
    return <>
      <span className={`tag ${tone}`}>{label}</span>
      {c.row.original.RDMNoHosts && <span className="tag crit" style={{ marginLeft: 6 }}>stale RDM</span>}
    </>;
  } }),
  col.accessor("DatastoreNames", { header: "Datastore" }),
  col.accessor("SizeBytes", { header: "Size", meta: { num: true }, cell: (c) => bytes(c.getValue()) }),
  col.accessor("Hosts", { id: "hosts", header: "Hosts that see it", meta: { num: true }, cell: (c) => num(c.getValue()) }),
  col.accessor("VMs", { id: "vms", header: "VMs using it", meta: { num: true }, cell: (c) => num(c.getValue()) }),
] as never[];

const kinds: [string, string][] = [["", "All"], ["datastore", "Datastores"], ["rdm", "RDMs"], ["unused", "Unused"], ["conflict", "Conflicts"], ["openshift", "OpenShift only"], ["stale_rdm", "Stale RDMs"]];

export function LunList() {
  const [sp, setSp] = useSearchParams();
  const kind = sp.get("kind") ?? "";
  const sort = sp.get("sort") ?? "naa";
  const [q, setQ] = useState(sp.get("q") ?? "");
  const dq = useDebounced(q, 250);
  const sum = useQuery({ queryKey: ["summary"], queryFn: ({ signal }) => api<Summary>("/api/summary", signal) });
  const set = (k: string, v: string) => {
    const n = new URLSearchParams(sp);
    if (v) n.set(k, v);
    else n.delete(k);
    setSp(n, { replace: true });
  };
  const url = useMemo(() => (offset: number, limit: number) => `/api/luns${qs({ q: dq, kind, sort, offset, limit })}`, [dq, kind, sort]);
  const counts = sum.data?.Summary.LUNsByKind ?? {};
  return (
    <>
      <div>
        <h1>LUNs and devices</h1>
        <p className="note">Every NAA the VMware estate knows about, and how it is used. Array, storage group and capacity come with the array collectors.</p>
      </div>
      <div className="toolbar">
        <div className="seg" role="group" aria-label="Use">
          {kinds.map(([k, label]) => (
            <button key={k} type="button" aria-pressed={kind === k} onClick={() => set("kind", k)}>
              {label}{k && counts[k] !== undefined ? ` ${num(counts[k])}` : ""}
            </button>
          ))}
        </div>
        <label className="fl">NAA contains
          <input className="inp mono" type="search" value={q} onChange={(e) => { setQ(e.target.value); set("q", e.target.value); }} />
        </label>
      </div>
      <section className="pn pb">
        <PagedTable<LUNRow>
          queryKey={["luns", dq, kind, sort]}
          url={url}
          columns={columns}
          sort={sort}
          onSort={(s) => set("sort", s)}
          sortable={{ naa: "naa", kind: "kind", hosts: "hosts", vms: "vms" }}
          label="LUNs"
        />
      </section>
    </>
  );
}
