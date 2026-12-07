import { useMemo, useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { createColumnHelper } from "@tanstack/react-table";
import { api, arrayLabel, enc, latState, ms, num, qs, shortNAA, type Cause, type Estate, type HostRow, type Summary, type VMRow } from "../api";
import { PagedTable } from "../components/PagedTable";
import { useDebounced } from "../components/SearchBox";
import { IOPSCell, LatencyCell, SparkCell } from "../components/Stats";
import { Sev } from "./VmPage";

const fabricCell = (r: VMRow) =>
  r.Paths === 0 ? <span className="warn">no path</span>
    : r.BlindPaths > 0 ? <span className="crit">{r.BlindPaths} path{r.BlindPaths > 1 ? "s" : ""} blind<span className="sub">host does not see LUN</span></span>
      : r.Fabrics === 1 ? <span className="warn">one fabric only<span className="sub">no redundancy</span></span>
        : r.Fabrics === 2 ? "A + B" : <span className="muted">not known</span>;

const vmCol = createColumnHelper<VMRow>();
const vmColumns = [
  vmCol.accessor("Name", { id: "name", header: "VM", cell: (c) => <Link to={`/vms/${enc(c.row.original.VC)}/${enc(c.getValue())}`}><b>{c.getValue()}</b></Link> }),
  vmCol.accessor("Cluster", { id: "cluster", header: "Cluster and host", cell: (c) => (
    <span>{c.getValue() || <span className="muted">no host</span>}<Link className="sub" to={`/hosts/${enc(c.row.original.VC)}/${enc(c.row.original.Host)}`}>{c.row.original.Host}</Link></span>
  ) }),
  vmCol.display({ id: "lat", header: "Write latency", meta: { num: true }, cell: (c) => <LatencyCell name={c.row.original.Name} /> }),
  vmCol.display({ id: "spark", header: "Last 24 h", cell: (c) => <SparkCell name={c.row.original.Name} /> }),
  vmCol.display({ id: "iops", header: "IOPS", meta: { num: true }, cell: (c) => <IOPSCell name={c.row.original.Name} /> }),
  vmCol.accessor("Datastore", { id: "datastore", header: "Datastore and device", cell: (c) => (
    <span>{c.getValue() || <span className="muted">none</span>}
      {c.row.original.DatastoreNAA && <Link className="sub mono" to={`/luns/${enc(c.row.original.DatastoreNAA)}`}>{shortNAA(c.row.original.DatastoreNAA)}</Link>}</span>
  ) }),
  vmCol.accessor("RDMs", { header: "RDMs", meta: { num: true } }),
  vmCol.accessor("Fabrics", { header: "Fabrics", cell: (c) => fabricCell(c.row.original) }),
  vmCol.accessor("VC", { id: "vc", header: "vCenter" }),
] as never[];

const hostCol = createColumnHelper<HostRow>();
const hostColumns = [
  hostCol.accessor("Name", { id: "name", header: "ESXi host", cell: (c) => <Link to={`/hosts/${enc(c.row.original.VC)}/${enc(c.getValue())}`}><b>{c.getValue()}</b></Link> }),
  hostCol.accessor("Cluster", { id: "cluster", header: "Cluster" }),
  hostCol.accessor("VC", { id: "vc", header: "vCenter" }),
  hostCol.accessor("FI", { header: "Fabric interconnect" }),
  hostCol.accessor("HBAs", { header: "HBAs", meta: { num: true } }),
  hostCol.accessor("LUNs", { header: "LUNs seen", meta: { num: true } }),
  hostCol.accessor("VMs", { header: "VMs", meta: { num: true } }),
] as never[];

export function causeTitle(c: Cause) {
  return c.Kind === "group"
    ? <><b>Storage group {c.Group} on {arrayLabel(c.Array)}</b> at {ms(c.Now)} write, normal {ms(c.Normal)}</>
    : <><b>Host side on {c.Host}</b>: the VMs are slow but no storage group on their path is</>;
}

export function Causes({ e, limit = 6 }: { e: Estate; limit?: number }) {
  const causes = e.Causes ?? [];
  const [all, setAll] = useState(false);
  if (!causes.length) return null;
  const shown = all ? causes : causes.slice(0, limit);
  return (
    <section className="pn" aria-labelledby="causes-h">
      <div className="ph">
        <h2 id="causes-h">{num(e.SlowTotal)} slow VM{e.SlowTotal === 1 ? "" : "s"}, {causes.length} cause{causes.length === 1 ? "" : "s"}</h2>
        <span className="note">Slow VMs grouped by the hop that is off normal. Fix a cause, not each VM.</span>
      </div>
      <ol className="probs" style={{ paddingTop: 0 }}>
        {shown.map((c) => {
          const crit = c.Kind === "group" && latState(c.Now, c.Normal, e.SlowMs, e.SlowRatio) === "crit";
          const first = (c.VMs ?? [])[0];
          return (
            <li key={c.Key} style={{ gridTemplateColumns: "96px minmax(0,1fr) auto auto" }}>
              <Sev s={crit ? "crit" : "warn"} />
              <span>
                {causeTitle(c)}
                <span style={{ display: "block", marginTop: 4 }}>
                  {(c.VMs ?? []).slice(0, 8).map((r) => <Link key={r} className="chip" to={`/vms/${enc(r.split("/")[0])}/${enc(r.split("/")[1])}`}>{r.split("/")[1]}</Link>)}
                  {c.Count > 8 && <span className="note">and {num(c.Count - 8)} more</span>}
                </span>
              </span>
              <b style={{ whiteSpace: "nowrap" }}>{num(c.Count)} VM{c.Count === 1 ? "" : "s"}</b>
              {first ? <Link className="btn" to={`/vms/${enc(first.split("/")[0])}/${enc(first.split("/")[1])}`}>Open cause</Link> : <span />}
            </li>
          );
        })}
      </ol>
      {causes.length > limit && <div style={{ padding: "0 20px 14px" }}><button type="button" className="linkish" onClick={() => setAll(!all)}>{all ? "Show fewer" : `Show all ${causes.length} causes`}</button></div>}
    </section>
  );
}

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
  const slowOnly = sp.get("slow") === "1";
  const f = { q: dq, vc: sp.get("vc") ?? "", cluster: sp.get("cluster") ?? "", host: sp.get("host") ?? "", rdm: sp.get("rdm") === "1", problems: sp.get("problems") === "1" };
  const sort = sp.get("sort") ?? (view === "vms" ? "cluster" : "name");
  const vmUrl = useMemo(() => (offset: number, limit: number) => `/api/vms${qs({ ...f, sort, offset, limit })}`, [JSON.stringify(f), sort]);
  const hostUrl = useMemo(() => (offset: number, limit: number) => `/api/hosts${qs({ q: f.q, vc: f.vc, cluster: f.cluster, sort, offset, limit })}`, [JSON.stringify(f), sort]);
  const sum = useQuery({ queryKey: ["summary"], queryFn: ({ signal }) => api<Summary>("/api/summary", signal) });
  const est = useQuery({ queryKey: ["estate"], queryFn: ({ signal }) => api<Estate>("/api/estate", signal), retry: false });
  const s = sum.data?.Summary;
  const iss = s?.Issues ?? {};
  const kpi = (n: number | undefined, label: string, to: string, cls: string) => (
    <Link className={`kpi ${n ? cls : ""}`} to={to}><b>{n == null ? "–" : num(n)}</b><span>{label}</span></Link>
  );

  return (
    <>
      <nav className="crumbs" aria-label="Breadcrumb"><b>Hosts and VMs</b>{f.cluster && <> / <span>Cluster {f.cluster}</span></>}</nav>
      <div className="pagehead"><div><h1>Hosts and VMs</h1></div></div>
      <div className="tabs" role="tablist" aria-label="Show">
        <button type="button" role="tab" aria-selected={view === "vms"} onClick={() => setSp(new URLSearchParams({ q }))}>VMs<small>{s ? num(s.VMs) : ""}</small></button>
        <button type="button" role="tab" aria-selected={view === "hosts"} onClick={() => setSp(new URLSearchParams({ view: "hosts", q }))}>ESXi hosts<small>{s ? num(s.Hosts) : ""}</small></button>
      </div>

      {view === "vms" && (
        <div className="kpis">
          {kpi(est.data?.SlowTotal, `VMs slow now${est.data?.Causes?.length ? `, ${est.data.Causes.length} cause${est.data.Causes.length > 1 ? "s" : ""}` : ""}`, "/vms?slow=1", "crit")}
          {kpi(iss.single_fabric, "VMs with storage on one fabric", "/vms?problems=1", "warn")}
          {kpi((iss.hba_not_logged_in ?? 0) + (iss.hba_not_zoned ?? 0), "host HBAs not logged in or not zoned", "/fabric", "warn")}
          {kpi(iss.path_host_blind, "VM paths where the host does not see the LUN", "/vms?problems=1", "crit")}
        </div>
      )}
      {view === "vms" && est.data && <Causes e={est.data} limit={3} />}

      <section className="pn filters" aria-label="Filters">
        <label className="fl" style={{ flex: "1 1 280px" }}>Filter
          <input className="inp" type="search" value={q} placeholder={view === "vms" ? "VM name starts with…" : "Host name starts with…"} onChange={(e) => { setQ(e.target.value); set("q", e.target.value); }} />
        </label>
        <label className="fl">vCenter
          <input className="inp" value={f.vc} onChange={(e) => set("vc", e.target.value)} placeholder="any" />
        </label>
        <label className="fl">Cluster
          <input className="inp" value={f.cluster} onChange={(e) => set("cluster", e.target.value)} placeholder="any" />
        </label>
        <label className="fl">Sort by
          <select className="sel" value={slowOnly ? "slow" : sort} onChange={(e) => { const n = new URLSearchParams(sp); if (e.target.value === "slow") { n.set("slow", "1"); n.delete("sort"); } else { n.delete("slow"); n.set("sort", e.target.value); } setSp(n, { replace: true }); }}>
            {view === "vms" && <option value="slow">Write latency, slow VMs only</option>}
            <option value="name">Name</option>
            {view === "vms" && <option value="cluster">Cluster and host</option>}
            {view === "vms" && <option value="datastore">Datastore</option>}
            <option value="vc">vCenter</option>
          </select>
        </label>
      </section>

      <div className={view === "vms" ? "withfacets" : undefined}>
        {view === "vms" && (
          <aside className="facets" aria-label="Status filters">
            <h3>Status</h3>
            <label><input type="checkbox" checked={slowOnly} onChange={(e) => set("slow", e.target.checked ? "1" : "")} /><span>Slow now</span><span>{est.data ? num(est.data.SlowTotal) : ""}</span></label>
            <label><input type="checkbox" checked={f.problems} onChange={(e) => set("problems", e.target.checked ? "1" : "")} /><span>Path problems</span><span>{num((iss.single_fabric ?? 0) + (iss.path_host_blind ?? 0))}</span></label>
            <label><input type="checkbox" checked={f.rdm} onChange={(e) => set("rdm", e.target.checked ? "1" : "")} /><span>Has an RDM</span><span /></label>
            <p className="note" style={{ margin: "8px 0 0" }}>Inventory from kuparashit, latency from Aria. Filtering, sorting and paging run on the server.</p>
          </aside>
        )}
        <section className="pn pb">
          {view === "vms" && slowOnly ? <SlowTable e={est.data} q={dq} /> : view === "vms" ? (
            <PagedTable<VMRow>
              queryKey={["vms", f, sort]}
              url={vmUrl}
              columns={vmColumns}
              sort={sort}
              onSort={(s) => set("sort", s)}
              sortable={{ name: "name", vc: "vc", cluster: "cluster", datastore: "datastore" }}
              label="VMs"
              height={720}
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
              height={720}
            />
          )}
        </section>
      </div>
    </>
  );
}

function SlowTable({ e, q }: { e?: Estate; q: string }) {
  if (!e) return <div className="note">Loading slow VMs…</div>;
  const rows = (e.Slow ?? []).filter((v) => !q || v.Name.startsWith(q));
  const causes = new Map((e.Causes ?? []).map((c) => [c.Key, c]));
  return (
    <div>
      <p className="note" style={{ margin: "0 0 8px" }}>{num(e.SlowTotal)} VMs at {e.SlowMs} ms or more and at least {e.SlowRatio}x their 4-week normal, slowest first{e.SlowTotal > rows.length ? `; the slowest ${rows.length} shown` : ""}.</p>
      <div className="scroll" style={{ maxHeight: 720 }}>
        <table>
          <thead><tr><th>VM</th><th>Cluster and host</th><th className="n">Write latency</th><th className="n">Normal</th><th>Last 24 h</th><th>Cause</th><th>Fabrics</th></tr></thead>
          <tbody>
            {rows.map((v) => {
              const c = causes.get(v.Cause);
              return (
                <tr key={`${v.VC}/${v.Name}`} className={v === rows[0] ? "hot" : undefined}>
                  <td><Link to={`/vms/${enc(v.VC)}/${enc(v.Name)}`}><b>{v.Name}</b></Link></td>
                  <td>{v.Cluster}<Link className="sub" to={`/hosts/${enc(v.VC)}/${enc(v.Host)}`}>{v.Host}</Link></td>
                  <td className="n crit">{ms(v.Now)}</td>
                  <td className="n">{ms(v.Normal)}</td>
                  <td><SparkCell name={v.Name} /></td>
                  <td>{c ? (c.Kind === "group" ? <>{c.Group}<span className="sub">{arrayLabel(c.Array)}</span></> : <>Host side<span className="sub">{c.Host}</span></>) : ""}</td>
                  <td>{v.Fabrics === 1 ? <span className="warn">one only</span> : v.Fabrics === 2 ? "A + B" : "?"}</td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
    </div>
  );
}
