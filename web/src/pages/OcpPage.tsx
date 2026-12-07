import { useMemo, useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { createColumnHelper } from "@tanstack/react-table";
import { api, arrayLabel, bytes, enc, num, qs, type OCPCluster, type OCPSummary, type PVRow } from "../api";
import { PagedTable } from "../components/PagedTable";
import { useDebounced } from "../components/SearchBox";
import { Failed, Loading } from "../components/Status";
import { LatencyCell, SparkCell } from "../components/Stats";

// Arrays behind the volumes, in the order the bars stack them.
const backends: [string, string, string][] = [
  ["powermax", "PowerMax", "var(--fabric-a)"],
  ["powerflex", "PowerFlex", "var(--fabric-b)"],
  ["fc", "Other FC array", "#8d8399"],
  ["other", "No block device (NFS, Trident)", "#ddd2c5"],
];

const health: [string, string][] = [
  ["", "All volumes"],
  ["unbound", "Released, still holding a device"],
  ["nopods", "Bound, no pod mounts it"],
  ["unlinked", "Device not found on the array"],
];

const orders: [string, string][] = [
  ["-lat", "Slowest first"],
  ["-size", "Largest first"],
  ["claim", "By claim name"],
  ["-pods", "Most pods first"],
];

const statKey = (r: PVRow): ["group" | "pflex", string] | null =>
  r.PFVolume ? ["pflex", `${r.PFSystem}/${r.PFVolume}`] : r.Array && r.Group ? ["group", `${r.Array}/${r.Group}`] : null;

function device(r: PVRow) {
  if (r.PFVolume)
    return <>{r.NAA ? <Link className="mono" to={`/luns/${enc(r.NAA)}`}>{r.PFVolume}</Link> : <span className="mono">{r.PFVolume}</span>}<span className="sub">PowerFlex {r.PFSystem}, {r.PFPool}</span></>;
  if (r.Backend === "other") return <><span className="muted">No block device</span><span className="sub">{r.Driver || "no CSI driver"}</span></>;
  if (!r.Linked)
    return <><span className="tag warn">not on the array</span><span className="sub mono" title={r.Handle || r.NAA}>{r.NAA ? `…${r.NAA.slice(-12)}` : r.Handle}</span></>;
  return <><Link className="mono" to={`/luns/${enc(r.NAA)}`}><b>{r.Device || `…${r.NAA.slice(-8)}`}</b></Link><span className="sub">{r.Array ? `${arrayLabel(r.Array)}, ${r.Group || "no storage group"}` : "FC device"}</span></>;
}

function phase(r: PVRow) {
  if (r.Phase !== "Bound") return <><span className="tag warn">{r.Phase || "unknown"}</span><span className="sub">{r.Linked || r.PFVolume ? "holds the device" : ""}</span></>;
  if (!r.Pods) return <><span className="tag info">no pod</span><span className="sub">bound, nothing mounts it</span></>;
  return <>{r.Pods} pod{r.Pods > 1 ? "s" : ""}<span className="sub" title={r.PodNames}>{r.PodNames.split(", ").map((p) => p.split("/")[1]).join(", ")}{r.Pods > 3 ? ", …" : ""}</span></>;
}

const col = createColumnHelper<PVRow>();
const columns = [
  col.accessor("Claim", {
    id: "claim", header: "Claim", cell: (c) => {
      const r = c.row.original;
      return <><b>{r.Claim ? r.Claim.split("/").slice(1).join("/") : <span className="muted">no claim</span>}</b><span className="sub">{r.Namespace ? `${r.Namespace}, ` : ""}{r.Cluster}</span></>;
    },
  }),
  col.display({ id: "lat", header: "Write latency", meta: { num: true }, cell: (c) => { const k = statKey(c.row.original); return k ? <LatencyCell kind={k[0]} name={k[1]} /> : <span className="muted">–</span>; } }),
  col.display({ id: "spark", header: "Last 24 h", cell: (c) => { const k = statKey(c.row.original); return k ? <SparkCell kind={k[0]} name={k[1]} /> : null; } }),
  col.display({ id: "dev", header: "Device", cell: (c) => device(c.row.original) }),
  col.accessor("SizeBytes", { id: "size", header: "Size", meta: { num: true }, cell: (c) => <>{bytes(c.getValue()) || "–"}<span className="sub">{c.row.original.StorageClass}</span></> }),
  col.accessor("Pods", { id: "pods", header: "Used by", cell: (c) => phase(c.row.original) }),
] as never[];

function Bar({ c }: { c: OCPCluster }) {
  const total = c.SizeBytes || 1;
  return (
    <span style={{ display: "flex", height: 10, borderRadius: 5, overflow: "hidden", background: "var(--line-2)" }} aria-hidden="true">
      {backends.map(([k, , color]) => (c.BackendBytes[k] ? <span key={k} style={{ width: `${(c.BackendBytes[k] / total) * 100}%`, background: color }} /> : null))}
    </span>
  );
}

function ClusterCard({ c, on, pick }: { c: OCPCluster; on: boolean; pick: () => void }) {
  const age = (Date.now() - new Date(c.Collected).getTime()) / 3_600_000;
  return (
    <button type="button" onClick={pick} aria-pressed={on}
      style={{ all: "unset", cursor: "pointer", display: "flex", flexDirection: "column", gap: 8, background: "#fff", border: `1px solid ${on ? "var(--ink)" : "var(--line)"}`, boxShadow: on ? "0 0 0 2px var(--ink)" : undefined, borderRadius: 12, padding: "14px 16px" }}>
      <span style={{ display: "flex", justifyContent: "space-between", gap: 8, alignItems: "baseline" }}>
        <b style={{ font: "700 17px Sora, sans-serif" }}>{c.Name}</b>
        <span className={age > 2 ? "warn" : "note"}>{age > 2 ? `data ${Math.round(age)} h old` : "hourly"}</span>
      </span>
      <span style={{ fontSize: 14 }}><b>{num(c.PVs)}</b> volumes, <b>{bytes(c.SizeBytes)}</b> in {num(c.Namespaces)} namespaces</span>
      <Bar c={c} />
      <span className="note" style={{ display: "flex", flexWrap: "wrap", gap: "2px 12px" }}>
        {backends.filter(([k]) => c.Backends[k]).map(([k, l]) => <span key={k}>{l.split(" (")[0]} {num(c.Backends[k])}</span>)}
      </span>
      {(c.Unbound > 0 || c.Unlinked > 0) && (
        <span style={{ fontSize: 13 }}>
          {c.Unbound > 0 && <span className="warn">{num(c.Unbound)} released</span>}
          {c.Unbound > 0 && c.Unlinked > 0 && ", "}
          {c.Unlinked > 0 && <span className="warn">{num(c.Unlinked)} not on the array</span>}
        </span>
      )}
    </button>
  );
}

export function OcpPage() {
  const [sp, setSp] = useSearchParams();
  const cluster = sp.get("cluster") ?? "";
  const ns = sp.get("ns") ?? "";
  const backend = sp.get("backend") ?? "";
  const cls = sp.get("class") ?? "";
  const hl = sp.get("health") ?? "";
  const sort = sp.get("sort") ?? "-lat";
  const [q, setQ] = useState(sp.get("q") ?? "");
  const dq = useDebounced(q, 250);
  const sum = useQuery({ queryKey: ["ocp"], queryFn: ({ signal }) => api<OCPSummary>("/api/ocp", signal) });
  const set = (k: string, v: string) => {
    const n = new URLSearchParams(sp);
    if (v) n.set(k, v);
    else n.delete(k);
    setSp(n, { replace: true });
  };
  const url = useMemo(() => (offset: number, limit: number) => `/api/ocp/pvs${qs({ q: dq, cluster, ns, backend, class: cls, health: hl, sort, offset, limit })}`, [dq, cluster, ns, backend, cls, hl, sort]);
  if (sum.isPending) return <Loading what="OpenShift volumes" />;
  if (sum.isError) return <Failed error={sum.error} />;
  const cs = sum.data.Clusters ?? [];
  if (cs.length === 0)
    return (
      <>
        <nav className="crumbs" aria-label="Breadcrumb"><b>OpenShift volumes</b></nav>
        <section className="pn"><div className="empty">No OpenShift cluster is polled yet. Add a source of type openshift (docs/openshift.md).</div></section>
      </>
    );
  const t = cs.reduce((a, c) => ({ pvs: a.pvs + c.PVs, size: a.size + c.SizeBytes, unbound: a.unbound + c.Unbound, nopods: a.nopods + c.NoPods, unlinked: a.unlinked + c.Unlinked }),
    { pvs: 0, size: 0, unbound: 0, nopods: 0, unlinked: 0 });
  const by = (k: string) => cs.reduce((n, c) => n + (c.Backends[k] ?? 0), 0);
  const clear = () => { setQ(""); setSp(new URLSearchParams(sort !== "-lat" ? { sort } : {}), { replace: true }); };
  const filtered = cluster || ns || backend || cls || hl || q;
  return (
    <>
      <nav className="crumbs" aria-label="Breadcrumb"><b>OpenShift volumes</b>{cluster && <> / <span>{cluster}</span></>}{ns && <> / <span>{ns}</span></>}</nav>
      <div className="pagehead">
        <div>
          <h1>{num(t.pvs)} OpenShift volumes, {bytes(t.size)} on {cs.length} cluster{cs.length > 1 ? "s" : ""}</h1>
          <p className="note" style={{ margin: 0 }}>
            {num(by("powermax"))} on PowerMax, {num(by("powerflex"))} on PowerFlex{by("fc") ? `, ${num(by("fc"))} on other FC arrays` : ""}, {num(by("other"))} with no block device.{" "}
            {t.unbound > 0 && <><button type="button" className="linkish warn" onClick={() => set("health", "unbound")}>{num(t.unbound)} released</button> still hold a device. </>}
            {t.unlinked > 0 && <><button type="button" className="linkish warn" onClick={() => set("health", "unlinked")}>{num(t.unlinked)}</button> point at a device the array does not list.</>}
          </p>
        </div>
      </div>

      <div className="grid" style={{ gridTemplateColumns: "repeat(auto-fit, minmax(240px, 1fr))" }}>
        {cs.map((c) => <ClusterCard key={c.Name} c={c} on={cluster === c.Name} pick={() => set("cluster", cluster === c.Name ? "" : c.Name)} />)}
      </div>
      <div className="legend" aria-label="Bar colours">
        {backends.map(([k, l, color]) => <span key={k}><i style={{ background: color }} />{l}</span>)}
      </div>

      <section className="pn filters" aria-label="Filters">
        <label className="fl" style={{ flex: "1 1 280px" }}>Find
          <input className="inp" type="search" value={q} placeholder="Claim, PV, namespace, pod or NAA" onChange={(e) => { setQ(e.target.value); set("q", e.target.value); }} />
        </label>
        <label className="fl">Cluster
          <select className="sel" value={cluster} onChange={(e) => set("cluster", e.target.value)}>
            <option value="">All clusters</option>
            {cs.map((c) => <option key={c.Name} value={c.Name}>{c.Name} ({num(c.PVs)})</option>)}
          </select>
        </label>
        <label className="fl">Array
          <select className="sel" value={backend} onChange={(e) => set("backend", e.target.value)}>
            <option value="">Any array</option>
            {backends.map(([k, l]) => <option key={k} value={k}>{l} ({num(by(k))})</option>)}
          </select>
        </label>
        <label className="fl">Storage class
          <select className="sel" value={cls} onChange={(e) => set("class", e.target.value)}>
            <option value="">Any class</option>
            {(sum.data.StorageClasses ?? []).map((c) => <option key={c.Name} value={c.Name}>{c.Name} ({num(c.N)})</option>)}
          </select>
        </label>
        <label className="fl">Show
          <select className="sel" value={hl} onChange={(e) => set("health", e.target.value)}>
            {health.map(([k, l]) => <option key={k} value={k}>{l}{k === "unbound" ? ` (${num(t.unbound)})` : k === "nopods" ? ` (${num(t.nopods)})` : k === "unlinked" ? ` (${num(t.unlinked)})` : ""}</option>)}
          </select>
        </label>
        <label className="fl">Order
          <select className="sel" value={sort} onChange={(e) => set("sort", e.target.value === "-lat" ? "" : e.target.value)}>
            {orders.map(([k, l]) => <option key={k} value={k}>{l}</option>)}
            {!orders.some(([k]) => k === sort) && <option value={sort}>Column order</option>}
          </select>
        </label>
        {filtered && <button type="button" className="linkish" style={{ alignSelf: "center" }} onClick={clear}>Clear filters</button>}
      </section>

      <div className="withfacets">
        <aside className="facets" aria-label="Largest namespaces">
          <h3>Largest namespaces</h3>
          <p className="note" style={{ margin: "0 0 6px" }}>Space claimed, all clusters. Pick one to list its volumes.</p>
          {(sum.data.Namespaces ?? []).map((n) => {
            const on = ns === n.Namespace && cluster === n.Cluster;
            return (
              <button key={n.Cluster + n.Namespace} type="button" aria-pressed={on}
                onClick={() => { const p = new URLSearchParams(sp); if (on) { p.delete("ns"); p.delete("cluster"); } else { p.set("ns", n.Namespace); p.set("cluster", n.Cluster); } setSp(p, { replace: true }); }}
                style={{ all: "unset", cursor: "pointer", display: "grid", gridTemplateColumns: "1fr auto", gap: 8, padding: "6px 8px", margin: "0 -8px", borderRadius: 6, background: on ? "var(--line-2)" : undefined, fontSize: 14 }}>
                <span style={{ minWidth: 0, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}><b style={{ fontWeight: 600 }}>{n.Namespace}</b><span className="note" style={{ display: "block" }}>{n.Cluster}, {num(n.PVs)} volumes</span></span>
                <span style={{ fontVariantNumeric: "tabular-nums" }}>{bytes(n.SizeBytes)}</span>
              </button>
            );
          })}
          <p className="note" style={{ margin: "10px 0 0" }}>Latency is the PowerMax storage group (Unisphere, 5 min) or the PowerFlex volume. A device page shows the full SAN path.</p>
        </aside>
        <section className="pn pb">
          <PagedTable<PVRow>
            queryKey={["ocp-pvs", dq, cluster, ns, backend, cls, hl, sort]}
            url={url}
            columns={columns}
            sort={sort}
            onSort={(v) => set("sort", v === "-lat" ? "" : v)}
            sortable={{ claim: "claim", lat: "lat", size: "size", pods: "pods" }}
            label="volumes"
            height={720}
          />
        </section>
      </div>
    </>
  );
}
