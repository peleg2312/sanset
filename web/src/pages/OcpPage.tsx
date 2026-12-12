import { objLink } from "../api";
import "./storage.css";
import { useMemo } from "react";
import { useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { createColumnHelper } from "@tanstack/react-table";
import { api, arrayLabel, bytes, enc, num, qs, type OCPCluster, type OCPSummary, type OCPUnread, type PVCFull, type PVCFullResp, type PVRow } from "../api";
import { PagedTable, rowStat, useWide } from "../components/PagedTable";
import { FilterInput } from "../components/FilterInput";
import { Select } from "../components/Select";
import { Failed } from "../components/Status";
import { StatLine, StatWrite, useStat, type RowStat } from "../components/Stats";
import { href } from "../base";
import { Answer, type Check } from "../components/Answer";
import { Purpose } from "../components/Purpose";
import { StaleNote } from "../components/Stale";
import { Numbers } from "../components/Diagnosis";
import type { DiagHop } from "../data/perf";
import { setFilters } from "../components/urlState";

// Arrays behind the volumes, in the order the bars stack them.
const backends: [string, string, string][] = [
  ["powermax", "PowerMax", "var(--fabric-a)"],
  ["powerflex", "PowerFlex", "var(--fabric-b)"],
  ["ontap", "NetApp ONTAP", "#1b7f8a"],
  ["vast", "VAST", "#5d7a2e"],
  ["fc", "Other FC array", "#8d8399"],
  ["other", "No LUN (other NFS)", "#ddd2c5"],
];

const health: [string, string][] = [
  ["", "All volumes"],
  ["unbound", "Released or failed, still holding a LUN"],
  ["nopods", "Bound, no pod mounts it"],
  ["unlinked", "LUN not on the array"],
];

const orders: [string, string][] = [
  ["-lat", "Slowest first"],
  ["-size", "Largest first"],
  ["claim", "By claim name"],
  ["-pods", "Most pods first"],
];

export const pvStatRef = (r: PVRow): readonly ["group" | "pflex" | "ontap" | "vast", string] | null =>
  r.PFVolume ? ["pflex", `${r.PFSystem}/${r.PFVolume}`] : r.Array && r.Group ? ["group", `${r.Array}/${r.Group}`] : r.ONTAPVolume ? ["ontap", r.ONTAPVolume]
    : vastKey(r) ? ["vast", vastKey(r)] : null;

/** The key a VAST PV's numbers are read by (topology.VASTStatKey): its block volume, or its directory's view. */
export const vastKey = (r: PVRow) => {
  const v = r.VAST;
  if (!v?.Source) return "";
  return v.Kind === "block" ? `${v.Source}|v|${v.Volume}` : v.View ? `${v.Source}|p|${v.View}` : "";
};

/** A VAST PV's cell: the volume or directory, the cluster, and its "why is it slow" link. */
function VastDevice({ r }: { r: PVRow }) {
  const v = r.VAST!;
  if (!v.Cluster)
    return <><span className="tag warn" title={r.Why}>not on VAST</span><span className="sub" title={[r.Why, v.Path || v.Volume].filter(Boolean).join("\n")}>{r.Why || v.Path || v.Volume}</span></>;
  const why = `/ocp${qs({ cluster: r.Cluster, q: r.PV, why: r.PV })}`;
  if (v.Kind === "block")
    return <>{r.NAA ? <a className="mono" href={href(`/luns/${enc(r.NAA)}`)} title={v.Volume}>{v.Volume}</a> : <span className="mono" title={v.Volume}>{v.Volume}</span>}
      <span className="sub">VAST {v.Cluster}, NVMe/TCP · <a href={href(why)}>why slow?</a></span></>;
  const shared = v.View !== v.Path;
  return <><span className="mono" title={`${v.Path}${v.Quota ? `, quota on ${v.Quota}` : ""}${v.VIPPool ? `, VIP pool ${v.VIPPool}` : ""}`}>{v.Path || v.Volume}</span>
    <span className="sub" title={shared ? `No view of its own (VAST CSI before 2.5): numbers of view ${v.View}` : undefined}>VAST {v.Cluster}, NFS{shared ? `, view ${v.View}` : ""} · <a href={href(why)}>why slow?</a></span></>;
}

// A Trident ontap-san PV: the NVMe namespace (or LUN) Harvest reports in its FlexVol.
// The list hands it the row's numbers (s: undefined while they load); a row whose numbers are keyed
// elsewhere asks for its own.
function OntapAsk({ r }: { r: PVRow }) {
  const q = useStat(r.ONTAPVolume, "ontap");
  return <OntapDevice r={r} s={q.isPending ? undefined : q.data ?? null} />;
}

function OntapDevice({ r, s }: { r: PVRow; s: RowStat }) {
  if (!s?.Kind)
    return <><span className="mono" title={r.ONTAPVolume}>{r.ONTAPVolume}</span><span className="sub" title={s?.Ambiguous?.join(", ")}>ONTAP FlexVol{s === undefined ? "" : s?.Ambiguous?.length ? `, on ${s.Ambiguous.length} clusters or SVMs` : ", not in Harvest"}</span></>;
  const name = (s.Path ?? "").split("/").pop();
  return (
    <>
      <span className="mono" title={s.Path}>{s.Kind === "nvme" ? "NVMe " : "LUN "}{name}</span>
      <span className="sub" title={`${s.Cluster}: ${s.SVM}:${s.Path}${s.Subsystem ? `, subsystem ${s.Subsystem}` : ""}`}>{s.Cluster ? `${s.Cluster}, ` : ""}{s.SVM}{s.Subsystem ? `, ${s.Subsystem}` : ""}</span>
    </>
  );
}

function device(r: PVRow, s: RowStat) {
  if (r.VAST) return <VastDevice r={r} />;
  if (r.ONTAPVolume) return pvStatRef(r)?.[0] === "ontap" ? <OntapDevice r={r} s={s} /> : <OntapAsk r={r} />;
  if (r.NASVolume) return <><span className="mono" title={r.NASVolume}>{r.NASVolume}</span><span className="sub">ONTAP FlexVol, NFS (no LUN)</span></>;
  if (r.PFVolume)
    return <>{r.NAA ? <a className="mono" href={href(`/luns/${enc(r.NAA)}`)}>{r.PFVolume}</a> : <span className="mono">{r.PFVolume}</span>}<span className="sub" title={`PowerFlex ${r.PFSystem}, pool ${r.PFPool}`}>PowerFlex {r.PFSystem}</span></>;
  if (r.Backend === "other") return <><span className="muted">No LUN</span><span className="sub">{r.Driver || "no CSI driver"}</span></>;
  if (!r.Linked)
    return <><span className="tag warn" title={r.Why}>not on the array</span><span className="sub" title={[r.Why, r.Handle || r.NAA].filter(Boolean).join("\n")}>{r.Why || <span className="mono">{r.NAA ? `…${r.NAA.slice(-12)}` : r.Handle}</span>}</span></>;
  return <><a className="mono" href={href(`/luns/${enc(r.NAA)}`)}><b>{r.Device || `…${r.NAA.slice(-8)}`}</b></a><span className="sub" title={r.Array ? `${arrayLabel(r.Array)}, storage group ${r.Group || "none"}` : undefined}>{r.Array ? arrayLabel(r.Array) : "FC LUN"}</span></>;
}

function phase(r: PVRow) {
  if (r.Phase !== "Bound") return <><span className="tag warn">{r.Phase || "unknown"}</span><span className="sub">{r.NASVolume ? "holds the volume" : r.Linked || r.PFVolume || r.ONTAPVolume ? "holds the LUN" : ""}</span></>;
  if (r.Pods < 0) return <><span className="muted">Pods not read</span><span className="sub">the cluster refused the pod list</span></>;
  if (!r.Pods) return <><span className="warn">No pod</span><span className="sub">not mounted</span></>;
  return <>{r.Pods} pod{r.Pods > 1 ? "s" : ""}<span className="sub" title={r.PodNames}>{r.PodNames.split(", ").map((p) => p.split("/")[1]).join(", ")}{r.Pods > 3 ? ", …" : ""}</span></>;
}

// Where a long claim name keeps its tail: at a dash, so "…-data-1" shows, never half a word ("s-data-1").
function tailAt(name: string) {
  if (name.length <= 20) return 0;
  let i = name.lastIndexOf("-");
  while (i > 0 && name.length - i < 6) i = name.lastIndexOf("-", i - 1);
  return i > 0 && name.length - i <= 12 ? i : name.length - 8;
}

const col = createColumnHelper<PVRow>();
export const pvColumns = [
  col.accessor("Claim", {
    id: "claim", header: "Claim", size: 266, cell: (c) => {
      const r = c.row.original;
      const name = r.Claim ? r.Claim.split("/").slice(1).join("/") : "";
      // Long claims keep their end (the StatefulSet ordinal tells replicas apart): the middle gives way.
      const cut = tailAt(name);
      const label = !name ? <span className="muted">no claim</span> : cut > 0 ? <><span>{name.slice(0, cut)}</span><span>{name.slice(cut)}</span></> : <span>{name}</span>;
      // The claim opens its volume page (the LUN page: its speed, the storage behind it, who to call).
      return <><b className="st-mid" title={r.Claim || r.PV}><a href={href(objLink("ocp-pvc", { cluster: r.Cluster, pv: r.PV }))} title="Open this volume's page">{label}</a></b><span className="sub">{r.Namespace ? `${r.Namespace}, ` : ""}{r.Cluster}</span></>;
    },
  }),
  col.display({ id: "lat", header: "Write latency", size: 136, meta: { num: true }, cell: (c) => (pvStatRef(c.row.original) ? <StatWrite s={rowStat(c)} /> : <span className="muted">–</span>) }),
  col.display({ id: "spark", header: "Last 24 h", size: 90, cell: (c) => (pvStatRef(c.row.original) ? <StatLine s={rowStat(c)} /> : null) }),
  col.display({ id: "dev", header: "LUN", size: 190, cell: (c) => device(c.row.original, rowStat(c)) }),
  col.accessor("SizeBytes", { id: "size", header: "Size", size: 80, meta: { num: true }, cell: (c) => <span title={c.row.original.StorageClass ? `Storage class ${c.row.original.StorageClass}` : undefined}>{bytes(c.getValue()) || <span className="muted">–</span>}</span> }),
  col.accessor("Pods", { id: "pods", header: "Used by", size: 150, cell: (c) => phase(c.row.original) }),
] as never[];
// Under 1280 px the namespace list takes room beside the table: no 24 h line, and the long text columns
// give way so Size and the latency header stay whole.
const narrowSize: Record<string, number> = { claim: 170, lat: 118, dev: 190, size: 84, pods: 118 };
const narrowColumns = pvColumns.filter((c: { id?: string }) => c.id !== "spark").map((c: { id?: string }) => ({ ...c, size: narrowSize[c.id ?? ""] })) as never[];

function Bar({ c }: { c: OCPCluster }) {
  const total = c.SizeBytes || 1;
  return (
    <span className="ocp-bar" style={{ display: "flex", height: 6, borderRadius: 3, overflow: "hidden", background: "var(--line-2)" }} aria-hidden="true">
      {backends.map(([k, , color]) => (c.BackendBytes[k] ? <span key={k} style={{ width: `${(c.BackendBytes[k] / total) * 100}%`, background: color }} /> : null))}
    </span>
  );
}

/** A configured cluster with no volumes in this snapshot: never read, or not read for hours. Says why. */
function UnreadCard({ u }: { u: OCPUnread }) {
  return (
    <div className="st-card" role="group" aria-label={`${u.Name}: not read`}>
      <span className="st-cardtop"><b>{u.Name}</b><span className="tag crit">not read</span></span>
      <span className="st-cardline crit" style={{ fontSize: 12.5 }}>{u.Reason || (u.Why === "not read" ? "No successful read yet" : u.Why)}</span>
      {u.Reason && <span className="st-cardline muted" style={{ fontSize: 12 }}>{u.Why}</span>}
      <span className="st-cardline muted" style={{ fontSize: 12 }}>Its volumes are missing from this page. <a href={href(`/sources#src-${enc(u.Name)}`)}>Sources</a></span>
    </div>
  );
}

function ClusterCard({ c, on, pick, unread }: { c: OCPCluster; on: boolean; pick: () => void; unread?: OCPUnread }) {
  const age = (Date.now() - new Date(c.Collected).getTime()) / 3_600_000;
  const failed = c.Result === "failed";
  const mix = backends.filter(([k]) => c.Backends[k]).map(([k, l]) => `${l} ${num(c.Backends[k])}`).join(", ");
  return (
    <button type="button" className="st-card" onClick={pick} aria-pressed={on} title={mix}>
      <span className="st-cardtop">
        <b>{c.Name}</b>
        {age > 2 ? <span className="warn" style={{ fontSize: 12 }}>data {Math.round(age)} h old</span> : null}
      </span>
      {(c.Reason || unread) && (
        <span className={`st-cardline ${failed || unread ? "crit" : "warn"}`} style={{ fontSize: 12.5 }} title={c.Reason || unread?.Why}>
          {failed ? "Not read now: " : unread ? "Not read: " : "Partly read: "}{c.Reason || unread?.Reason || unread?.Why}
        </span>
      )}
      <span className="st-cardline" title={`${num(c.Namespaces)} namespaces`}><b>{num(c.PVs)}</b> volumes · <b>{bytes(c.SizeBytes)}</b></span>
      <Bar c={c} />
      <span className="st-cardline" style={{ fontSize: 12.5 }}>
        {c.Unbound > 0 && <span className="warn">{num(c.Unbound)} released</span>}
        {c.Unbound > 0 && c.Unlinked > 0 && ", "}
        {c.Unlinked > 0 && <span className="warn">{num(c.Unlinked)} not on the array</span>}
        {!c.Unbound && !c.Unlinked && <span className="muted">no stale volumes</span>}
      </span>
    </button>
  );
}

export function OcpPage() {
  const [sp, setSp] = useSearchParams();
  const isWide = useWide(1360);
  const cluster = sp.get("cluster") ?? "";
  const ns = sp.get("ns") ?? "";
  const backend = sp.get("backend") ?? "";
  const cls = sp.get("class") ?? "";
  const hl = sp.get("health") ?? "";
  const sort = sp.get("sort") ?? "-lat";
  const q = sp.get("q") ?? "";
  const why = sp.get("why") ?? "";
  const sum = useQuery({ queryKey: ["ocp"], queryFn: ({ signal }) => api<OCPSummary>("/api/ocp", signal) });
  const set = (k: string, v: string) => {
    const n = new URLSearchParams(sp);
    if (v) n.set(k, v);
    else n.delete(k);
    setFilters(setSp, sp, n);
  };
  const url = useMemo(() => (offset: number, limit: number) => `/api/ocp/pvs${qs({ q, cluster, ns, backend, class: cls, health: hl, sort, offset, limit })}`, [q, cluster, ns, backend, cls, hl, sort]);
  if (sum.isError) return <Failed error={sum.error} onRetry={() => sum.refetch()} />;
  const cs = sum.data?.Clusters ?? [];
  const unread = sum.data?.Unread ?? [];
  // Unread clusters that still have (old) volumes here keep their card, with the reason on it.
  const unreadOnly = unread.filter((u) => !cs.some((c) => c.Name === u.Name));
  if (sum.isSuccess && cs.length === 0 && unreadOnly.length === 0)
    return (
      <>
        <div className="st-head"><div><h1>OpenShift volumes</h1><Purpose /></div></div>
        <section className="pn"><div className="empty">No OpenShift cluster is polled yet. Add a source of type openshift (docs/openshift.md).</div></section>
      </>
    );
  const t = cs.reduce((a, c) => ({ pvs: a.pvs + c.PVs, size: a.size + c.SizeBytes, unbound: a.unbound + c.Unbound, nopods: a.nopods + c.NoPods, unlinked: a.unlinked + c.Unlinked }),
    { pvs: 0, size: 0, unbound: 0, nopods: 0, unlinked: 0 });
  const by = (k: string) => cs.reduce((n, c) => n + (c.Backends[k] ?? 0), 0);
  const clear = () => { setFilters(setSp, sp, new URLSearchParams(sort !== "-lat" ? { sort } : {})); };
  const filtered = cluster || ns || backend || cls || hl || q;
  // A picked cluster narrows the namespace list too (the API sends the estate's largest 15).
  const nss = (sum.data?.Namespaces ?? []).filter((n) => !cluster || n.Cluster === cluster).slice(0, 10);
  return (
    <>
      <div className="st-head">
        <div><h1>OpenShift volumes{sum.data && <small>{num(t.pvs)} volumes · {bytes(t.size)} · {cs.length} cluster{cs.length > 1 ? "s" : ""}{unread.length ? `, ${unread.length} not read` : ""}</small>}</h1><Purpose /></div>
      </div>
      {why && cluster && <PvWhy cluster={cluster} pv={why} close={() => set("why", "")} />}
      {/* A cluster SANset cannot read (sign-in refused, unreachable): its volumes below are from the last good read. */}
      <StaleNote types={["openshift"]} />
      {unread.length > 0 && (
        <p className="note crit" role="status">
          {unread.length === 1 ? `Cluster ${unread[0].Name} is` : `Clusters ${unread.map((u) => u.Name).join(", ")} are`} not read: their volumes are {unreadOnly.length ? "missing" : "old"} here,
          and no LUN is called safe to remove on OpenShift&apos;s word until they are.
        </p>
      )}

      {sum.isPending ? (
        <div className="st-cards" role="status" aria-busy="true" style={{ gridTemplateColumns: "repeat(4, minmax(0, 1fr))" }}>
          <span className="sr-only">Loading OpenShift clusters…</span>
          {[0, 1, 2, 3].map((i) => <span key={i} className="skel st-cardsk" aria-hidden="true" />)}
        </div>
      ) : (
        <div className="st-cards" style={cs.length + unreadOnly.length <= 4 ? { gridTemplateColumns: `repeat(${cs.length + unreadOnly.length}, minmax(0, 1fr))` } : undefined}>
          {cs.map((c) => <ClusterCard key={c.Name} c={c} on={cluster === c.Name} unread={unread.find((u) => u.Name === c.Name)} pick={() => set("cluster", cluster === c.Name ? "" : c.Name)} />)}
          {unreadOnly.map((u) => <UnreadCard key={u.Name} u={u} />)}
        </div>
      )}
      {sum.data && <OcpAnswer t={cluster ? (() => { const c = cs.find((x) => x.Name === cluster); return c ? { pvs: c.PVs, unbound: c.Unbound, nopods: c.NoPods, unlinked: c.Unlinked } : t; })() : t}
        clusters={cs.length} cluster={cs.some((x) => x.Name === cluster) ? cluster : ""} pick={(k) => set("health", hl === k ? "" : k)} slowFirst={() => set("sort", "")} />}
      {/* One line under the cards: what the bar colours are, then the estate's stale volumes as filters (each card breaks them down). */}
      <div className="st-legline">
        <div className="legend st-legend" aria-label="Bar colours">
          {backends.filter(([k]) => by(k) > 0).map(([k, l, color]) => <span key={k}><i style={{ background: color, width: 10, height: 10 }} />{l}<b className="st-lgn">{num(by(k))}</b></span>)}
        </div>
        {(t.unbound > 0 || t.unlinked > 0) && (
          <p className="st-flags" aria-label="Stale volumes">
            {t.unbound > 0 && <button type="button" className="linkish warn" aria-pressed={hl === "unbound"} onClick={() => set("health", hl === "unbound" ? "" : "unbound")} title="Released or failed volumes that still hold a LUN">{num(t.unbound)} released</button>}
            {t.unlinked > 0 && <button type="button" className="linkish warn" aria-pressed={hl === "unlinked"} onClick={() => set("health", hl === "unlinked" ? "" : "unlinked")} title="The volume's LUN is not found on any polled array">{num(t.unlinked)} not on the array</button>}
          </p>
        )}
      </div>

      <section className="pn st-bar" aria-label="Filters">
        <FilterInput className="inp search st-q" aria-label="Find" value={q} placeholder="Claim, PV, pod or NAA" onCommit={(v) => set("q", v)} />
        <Select size="sm" label="Cluster" prefix="Cluster" value={cluster} onChange={(v) => set("cluster", v)}
          options={[{ value: "", label: "All" }, ...cs.map((c) => ({ value: c.Name, label: c.Name, count: c.PVs })), ...(cluster && !cs.some((c) => c.Name === cluster) ? [{ value: cluster, label: cluster }] : [])]} />
        <Select size="sm" label="Array" prefix="Array" value={backend} onChange={(v) => set("backend", v)}
          options={[{ value: "", label: "All" }, ...backends.map(([k, l]) => ({ value: k, label: l, count: sum.data ? by(k) : undefined }))]} />
        <Select size="sm" label="Storage class" prefix="Class" value={cls} onChange={(v) => set("class", v)}
          options={[{ value: "", label: "All" }, ...(sum.data?.StorageClasses ?? []).map((c) => ({ value: c.Name, label: c.Name, count: c.N })), ...(cls && !(sum.data?.StorageClasses ?? []).some((c) => c.Name === cls) ? [{ value: cls, label: cls }] : [])]} />
        <Select size="sm" label="Show" prefix="Show" value={hl} onChange={(v) => set("health", v)}
          options={health.map(([k, l]) => ({ value: k, label: l, count: !sum.data ? undefined : k === "unbound" ? t.unbound : k === "nopods" ? t.nopods : k === "unlinked" ? t.unlinked : undefined }))} />
        {ns && <button type="button" className="tog st-x" aria-pressed aria-label={`Remove filter: namespace ${ns}`} title="Remove this filter" onClick={() => { const p = new URLSearchParams(sp); p.delete("ns"); setFilters(setSp, sp, p); }}>{ns}<span aria-hidden="true">×</span></button>}
        {filtered && <button type="button" className="linkish" onClick={clear}>Clear</button>}
        <Select size="sm" className="st-push pt-sortsel" label="Sort by" prefix="Sort" value={sort} onChange={(v) => set("sort", v === "-lat" ? "" : v)}
          options={[...orders.map(([k, l]) => ({ value: k, label: l })), ...(!orders.some(([k]) => k === sort) ? [{ value: sort, label: "column" }] : [])]} />
      </section>

      <div className="withfacets st-ocp">
        <aside className="facets" aria-label="Largest namespaces">
          <h3>Largest namespaces</h3>
          {sum.isPending && [0, 1, 2, 3, 4, 5].map((i) => <span key={i} className="skel st-nssk" aria-hidden="true" />)}
          {sum.isSuccess && nss.length === 0 && <p className="note">None of the largest is on {cluster}.</p>}
          {nss.map((n) => {
            const on = ns === n.Namespace && cluster === n.Cluster;
            return (
              <button key={n.Cluster + n.Namespace} type="button" className="st-ns" aria-pressed={on}
                onClick={() => { const p = new URLSearchParams(sp); if (on) { p.delete("ns"); p.delete("cluster"); } else { p.set("ns", n.Namespace); p.set("cluster", n.Cluster); } setFilters(setSp, sp, p); }}>
                <b className="st-nsn" title={n.Namespace}>{n.Namespace}</b>
                <span className="st-nss">{bytes(n.SizeBytes)}</span>
                <small title={`${num(n.PVs)} volumes on ${n.Cluster}`}>{num(n.PVs)} volumes{cluster ? "" : ` · ${n.Cluster}`}</small>
              </button>
            );
          })}
        </aside>
        <section className="pn pb st-1l">
          <PagedTable<PVRow>
            queryKey={["ocp-pvs", q, cluster, ns, backend, cls, hl, sort]}
            url={url}
            columns={isWide ? pvColumns : narrowColumns}
            sort={sort}
            onSort={(v) => set("sort", v === "-lat" ? "" : v)}
            sortable={{ claim: "claim", lat: "-lat", size: "-size", pods: "-pods" }}
            label="volumes"
            note="Latency: the backing storage group or volume"
            onClear={filtered ? clear : undefined}
            rowHeight={46}
            fit
            uniform
            stats={pvStatRef}
          />
        </section>
      </div>
      <PVCFullness cluster={cluster} pickNs={(c, n) => { const p = new URLSearchParams(sp); p.set("cluster", c); p.set("ns", n); setFilters(setSp, sp, p); }} />
    </>
  );
}

/** In plain words, for an app owner: how to find a volume, and what in the estate needs tidying. */
function OcpAnswer({ t, clusters, cluster, pick, slowFirst }: { t: { pvs: number; unbound: number; nopods: number; unlinked: number }; clusters: number; cluster: string; pick: (k: string) => void; slowFirst: () => void }) {
  const fq = useQuery({ queryKey: ["pvcfull"], queryFn: ({ signal }) => api<PVCFullResp>("/api/ocp/pvcfull", signal), retry: false, staleTime: 5 * 60_000 });
  // Nearly full: the picked cluster's own count when one is picked (the API's list holds the fullest, with their cluster).
  const full = cluster ? fq.data?.FullBy?.[cluster] ?? 0 : fq.data?.FullN ?? 0;
  const checks: Check[] = [
    { k: "released", label: "Released", tone: t.unbound ? "warn" : "ok", text: t.unbound ? `${num(t.unbound)} released volumes still hold storage on the arrays` : "No released volume holds storage", onOpen: t.unbound ? () => pick("unbound") : undefined, open: "Show" },
    { k: "unlinked", label: "Not on an array", tone: t.unlinked ? "warn" : "ok", text: t.unlinked ? `${num(t.unlinked)} volumes not found on any array SANset reads: no speed for them` : "Every volume is found on its array", onOpen: t.unlinked ? () => pick("unlinked") : undefined, open: "Show" },
    { k: "full", label: "Nearly full", tone: fq.isPending ? "pending" : !fq.data || fq.data.Claims === 0 ? "none" : full ? "warn" : "ok", text: fq.isPending ? "checking…" : !fq.data || fq.data.Claims === 0 ? "Not reported by the clusters" : full ? `${num(full)} claims ${fq.data.FullPct}% full or more inside` : "No claim is nearly full", to: full ? "#h-pvcfull" : undefined, open: "See" },
    { k: "nopods", label: "Unused", tone: t.nopods ? "warn" : "ok", text: t.nopods ? `${num(t.nopods)} bound volumes no pod uses` : "Every bound volume has a pod", onOpen: t.nopods ? () => pick("nopods") : undefined, open: "Show" },
  ];
  const todo = t.unbound + t.unlinked + t.nopods + full;
  return (
    <Answer tone={todo ? "warn" : "ok"} label="OpenShift volumes in plain words"
      headline={`${num(t.pvs)} volumes ${cluster ? `on ${cluster}` : `on ${clusters} cluster${clusters > 1 ? "s" : ""}`}. ${todo ? "A few things to tidy up." : "Nothing to tidy up."}`}
      lines={[
        { label: "Find yours", body: <>Type your claim, pod or namespace in the box below, then click the claim: it shows its speed, the storage behind it and who to call.</> },
        { label: "Slow now", body: <>The list shows the slowest first; a red latency is slow. <button type="button" className="linkish" onClick={slowFirst}>Sort slowest first</button></> },
      ]}
      checks={checks} />
  );
}

/** PVC fullness from each cluster's Prometheus (internal/api/pvcfull.go): what the array cannot see. */
function PVCFullness({ cluster, pickNs }: { cluster: string; pickNs: (cluster: string, ns: string) => void }) {
  const q = useQuery({ queryKey: ["pvcfull"], queryFn: ({ signal }) => api<PVCFullResp>("/api/ocp/pvcfull", signal), retry: false, staleTime: 5 * 60_000 });
  if (q.isPending) return null;
  // A failed read is not "no cluster reports it": say so, not "set thanos_url".
  if (q.isError) return <p className="note">PVC fullness could not be read: {q.error instanceof Error ? q.error.message : String(q.error)}</p>;
  if (q.isError || !q.data || q.data.Claims === 0)
    return <p className="note">PVC fullness: no cluster has reported it in the last hour. It needs thanos_url on each OpenShift source (docs/capacity-surge.md).</p>;
  const d = q.data;
  const pick = (l: PVCFull[]) => l.filter((r) => !cluster || r.Cluster === cluster).slice(0, 8);
  const table = (rows: PVCFull[], free: boolean) => rows.length === 0 ? <div className="empty">None{cluster ? ` on ${cluster}` : ""}.</div> : (
    <table className="st-tbl">
      <thead><tr><th>Claim</th><th>Namespace</th><th className="n">{free ? "Size" : "Used"}</th><th className="n">%</th><th>On the array</th></tr></thead>
      <tbody>
        {rows.map((r) => (
          <tr key={r.Cluster + r.Namespace + r.Claim}>
            <td title={r.Cluster}>{r.Claim}</td>
            <td><button type="button" className="linkish" onClick={() => pickNs(r.Cluster, r.Namespace)}>{r.Namespace}</button>{cluster ? "" : <span className="note"> {r.Cluster}</span>}</td>
            <td className="n">{free ? bytes(r.Capacity) : `${bytes(r.Used)} of ${bytes(r.Capacity)}`}</td>
            <td className={`n${free ? "" : " crit"}`}>{r.Pct < 1 ? r.Pct.toFixed(1) : Math.round(r.Pct)}%</td>
            <td className="note">{r.Array ? (r.Array.includes("/") && /^\d{12}\//.test(r.Array) ? `${arrayLabel(r.Array.split("/")[0])} ${r.Array.split("/")[1]}` : r.Array) : "–"}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
  return (
    <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(min(100%, 640px), 1fr))", gap: 12 }}>{/* side by side only where each table gets 640 px: at 420 the words broke letter by letter */}
      <section className="pn" aria-labelledby="h-pvcfull">
        <div className="ph"><h2 id="h-pvcfull">Nearly full inside</h2><span className="note">{num(cluster ? d.FullBy?.[cluster] ?? 0 : d.FullN)} at {d.FullPct}% or more. The array may still show room: grow the claim or clean up.</span></div>
        <div className="scroll">{table(pick(d.Full), false)}</div>
      </section>
      <section className="pn" aria-labelledby="h-pvcempty">
        <div className="ph"><h2 id="h-pvcempty">Big and barely used</h2><span className="note">{num(cluster ? d.EmptyBy?.[cluster] ?? 0 : d.EmptyN)} under {d.EmptyPct}% and {d.EmptyGiB} GB or more. Space to give back.</span></div>
        <div className="scroll">{table(pick(d.Empty), true)}</div>
      </section>
    </div>
  );
}

type PVDiagnosis = { PV: PVRow; Verdict: { State: string; Case?: string; Title: string; Detail: string; Next: string[] | null }; Hops: DiagHop[] | null; NotCollected?: string[] | null };

/** "Why is it slow" for one OpenShift volume on VAST: its volume or view, then its whole cluster. */
function PvWhy({ cluster, pv, close }: { cluster: string; pv: string; close: () => void }) {
  const q = useQuery({ queryKey: ["pv-why", cluster, pv], queryFn: ({ signal }) => api<PVDiagnosis>(`/api/ocp/pvs/why${qs({ cluster, pv })}`, signal) });
  const head = <div className="ph"><h2>Why is {q.data?.PV.Claim || pv} slow</h2><button type="button" className="linkish st-push" onClick={close}>Close</button></div>;
  if (q.isPending) return <section className="pn diag" aria-busy="true">{head}<div className="pb"><div className="skel" style={{ height: 58, borderRadius: 10 }} /></div></section>;
  if (q.isError) return <section className="pn diag">{head}<div className="pb note">Not available: {(q.error as Error).message}</div></section>;
  const d = q.data;
  const v = d.Verdict;
  const cls = v.State === "cause" ? "crit" : v.State === "clean" ? "ok" : "info";
  return (
    <section className="pn diag" id="why">
      {head}
      <div className="pb">
        <div className={`verdict ${cls}`}>
          <h3>{v.Title}</h3>
          {v.Detail && <p>{v.Detail}</p>}
          {(v.Next ?? []).length > 0 && <ol>{(v.Next ?? []).map((n) => <li key={n}>{n}</li>)}</ol>}
        </div>
        {(d.Hops ?? []).map((h) => <div key={h.Key}><h3 className="note">{h.Layer}</h3><Numbers id={`pv-ev-${h.Key}`} hop={h} /></div>)}
        {(d.NotCollected ?? []).map((n) => <p key={n} className="note">{n}</p>)}
      </div>
    </section>
  );
}
