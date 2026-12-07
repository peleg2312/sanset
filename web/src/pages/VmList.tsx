import { useMemo, useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { createColumnHelper } from "@tanstack/react-table";
import { api, arrayLabel, enc, latState, ms, num, platformName, platformOf, qs, shortNAA, type Cause, type Estate, type HostRow, type SlowVM, type Summary, type VMRow } from "../api";
import { PagedTable } from "../components/PagedTable";
import { useDebounced } from "../components/SearchBox";
import { IOPSCell, LatencyCell, ReadCell, SparkCell } from "../components/Stats";
import { Sev } from "./VmPage";

const fabricCell = (r: VMRow) =>
  r.Paths === 0 ? <span className="warn">no path</span>
    : r.BlindPaths > 0 ? <span className="crit">{r.BlindPaths} path{r.BlindPaths > 1 ? "s" : ""} blind<span className="sub">host does not see LUN</span></span>
      : r.Fabrics === 1 ? <span className="warn">one fabric only<span className="sub">no redundancy</span></span>
        : r.Fabrics === 2 ? "A + B" : <span className="muted">not known</span>;

const vmCol = createColumnHelper<VMRow>();
const vmColumns = [
  vmCol.accessor("Name", { id: "name", header: "VM", size: 140, cell: (c) => <Link to={`/vms/${enc(c.row.original.VC)}/${enc(c.getValue())}`}><b>{c.getValue()}</b></Link> }),
  vmCol.accessor("Cluster", { id: "cluster", header: "Cluster and host", size: 185, cell: (c) => (
    <span>{c.getValue() || <span className="muted">no host</span>}<Link className="sub" to={`/hosts/${enc(c.row.original.VC)}/${enc(c.row.original.Host)}`}>{c.row.original.Host}</Link></span>
  ) }),
  vmCol.display({ id: "lat", header: "Write latency", size: 125, meta: { num: true }, cell: (c) => <LatencyCell name={c.row.original.Name} /> }),
  vmCol.display({ id: "rlat", header: "Read latency", size: 110, meta: { num: true }, cell: (c) => <ReadCell name={c.row.original.Name} /> }),
  vmCol.display({ id: "spark", header: "Last 24 h", size: 100, cell: (c) => <SparkCell name={c.row.original.Name} /> }),
  vmCol.display({ id: "iops", header: "IOPS", size: 90, meta: { num: true }, cell: (c) => <IOPSCell name={c.row.original.Name} /> }),
  vmCol.accessor("Datastore", { id: "datastore", header: "Datastore and device", size: 220, cell: (c) => (
    <span>{c.getValue() || <span className="muted">none</span>}
      {c.row.original.DatastoreNAA && <Link className="sub mono" to={`/luns/${enc(c.row.original.DatastoreNAA)}`}>{platformOf(c.row.original.DatastoreNAA) && platformOf(c.row.original.DatastoreNAA) !== "powermax" ? `${platformName[platformOf(c.row.original.DatastoreNAA)]} ` : ""}{shortNAA(c.row.original.DatastoreNAA)}</Link>}</span>
  ) }),
  vmCol.accessor("RDMs", { header: "RDMs", size: 80, meta: { num: true } }),
  vmCol.accessor("Fabrics", { header: "Fabrics", size: 130, cell: (c) => fabricCell(c.row.original) }),
  vmCol.accessor("VC", { id: "vc", header: "vCenter", size: 150 }),
] as never[];

const hostCol = createColumnHelper<HostRow>();
const hostColumns = [
  hostCol.accessor("Name", { id: "name", header: "ESXi host", size: 190, cell: (c) => <Link to={`/hosts/${enc(c.row.original.VC)}/${enc(c.getValue())}`}><b>{c.getValue()}</b></Link> }),
  hostCol.accessor("Cluster", { id: "cluster", header: "Cluster", size: 175 }),
  hostCol.accessor("VC", { id: "vc", header: "vCenter", size: 190 }),
  hostCol.accessor("FI", { header: "Fabric interconnect", size: 260 }),
  hostCol.accessor("HBAs", { header: "HBAs", size: 110, meta: { num: true } }),
  hostCol.accessor("LUNs", { header: "LUNs seen", size: 130, meta: { num: true } }),
  hostCol.accessor("VMs", { header: "VMs", size: 100, meta: { num: true } }),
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

type Cluster = { VC: string; Name: string; Hosts: number; VMs: number };

const vmSorts: [string, string][] = [
  ["-lat", "Write latency, slowest first"],
  ["-rlat", "Read latency, slowest first"],
  ["-iops", "IOPS, busiest first"],
  ["cluster", "Cluster and host"],
  ["name", "Name"],
  ["datastore", "Datastore"],
  ["-rdms", "Most RDMs first"],
  ["fabrics", "Fewest fabrics first"],
  ["vc", "vCenter"],
];
const hostSorts: [string, string][] = [
  ["name", "Name"],
  ["cluster", "Cluster"],
  ["-vms", "Most VMs first"],
  ["-luns", "Most LUNs first"],
  ["hbas", "Fewest HBAs first"],
  ["vc", "vCenter"],
];

/** A filter that is on or off: a pill with its count, filled when on. */
function Toggle({ on, onChange, label, count }: { on: boolean; onChange: (v: boolean) => void; label: string; count?: number | null }) {
  return (
    <button type="button" className="tog" aria-pressed={on} onClick={() => onChange(!on)}>
      {label}{count != null && <small>{num(count)}</small>}
    </button>
  );
}

export function VmList() {
  const [sp, setSp] = useSearchParams();
  const view = sp.get("view") === "hosts" ? "hosts" : "vms";
  const update = (kv: Record<string, string>) => {
    const n = new URLSearchParams(sp);
    for (const [k, v] of Object.entries(kv)) {
      if (v) n.set(k, v);
      else n.delete(k);
    }
    setSp(n, { replace: true });
  };
  const set = (k: string, v: string) => update({ [k]: v });
  const [q, setQ] = useState(sp.get("q") ?? "");
  const dq = useDebounced(q, 250);
  const show = sp.get("slow") === "1" ? "slow" : sp.get("problems") === "1" ? "problems" : "";
  const f = { q: dq, vc: sp.get("vc") ?? "", cluster: sp.get("cluster") ?? "", host: sp.get("host") ?? "", rdm: sp.get("rdm") === "1", problems: show === "problems" };
  const sort = sp.get("sort") ?? (view === "vms" ? "cluster" : "name");
  const vmUrl = useMemo(() => (offset: number, limit: number) => `/api/vms${qs({ ...f, sort, offset, limit })}`, [JSON.stringify(f), sort]);
  const hostUrl = useMemo(() => (offset: number, limit: number) => `/api/hosts${qs({ q: f.q, vc: f.vc, cluster: f.cluster, sort, offset, limit })}`, [JSON.stringify(f), sort]);
  const sum = useQuery({ queryKey: ["summary"], queryFn: ({ signal }) => api<Summary>("/api/summary", signal) });
  const est = useQuery({ queryKey: ["estate"], queryFn: ({ signal }) => api<Estate>("/api/estate", signal), retry: false });
  const clusters = useQuery({ queryKey: ["clusters"], queryFn: ({ signal }) => api<Cluster[]>("/api/clusters", signal), staleTime: 5 * 60_000 });
  const vcs = useMemo(() => {
    const m = new Map<string, number>();
    for (const c of clusters.data ?? []) m.set(c.VC, (m.get(c.VC) ?? 0) + (view === "vms" ? c.VMs : c.Hosts));
    return [...m];
  }, [clusters.data, view]);
  const s = sum.data?.Summary;
  const iss = s?.Issues ?? {};
  const kpi = (n: number | undefined, label: string, to: string, cls: string) => (
    <Link className={`kpi ${n ? cls : ""}`} to={to}><b>{n == null ? "–" : num(n)}</b><span>{label}</span></Link>
  );
  const active = !!(q || f.vc || f.cluster || f.host || f.rdm || show);
  const sorts = view === "vms" ? vmSorts : hostSorts;
  const sortVal = sorts.some(([k]) => k === sort) ? sort : sorts.find(([k]) => k.replace(/^-/, "") === sort.replace(/^-/, ""))?.[0] ?? "";

  return (
    <>
      <nav className="crumbs" aria-label="Breadcrumb"><b>Hosts and VMs</b>{f.cluster && <> / <span>Cluster {f.cluster}</span></>}{f.host && <> / <span>Host {f.host}</span></>}</nav>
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
        <label className="fl" style={{ flex: "1 1 260px" }}>Name
          <input className="inp" type="search" value={q} placeholder={view === "vms" ? "VM name starts with…" : "Host name starts with…"} onChange={(e) => { setQ(e.target.value); set("q", e.target.value); }} />
        </label>
        <label className="fl">vCenter
          <select className="sel" value={f.vc} onChange={(e) => update({ vc: e.target.value, cluster: "", host: "" })}>
            <option value="">All vCenters</option>
            {vcs.map(([vc, n]) => <option key={vc} value={vc}>{vc} ({num(n)})</option>)}
            {f.vc && !vcs.some(([vc]) => vc === f.vc) && <option value={f.vc}>{f.vc}</option>}
          </select>
        </label>
        <label className="fl">Cluster
          <select className="sel" value={f.cluster ? `${f.vc}|${f.cluster}` : ""} onChange={(e) => { const [vc, cl] = e.target.value.split("|"); update({ vc: e.target.value ? vc : f.vc, cluster: cl ?? "", host: "" }); }}>
            <option value="">All clusters</option>
            {(clusters.data ?? []).filter((c) => !f.vc || c.VC === f.vc).map((c) => (
              <option key={`${c.VC}|${c.Name}`} value={`${c.VC}|${c.Name}`}>{c.Name}{f.vc ? "" : ` · ${c.VC}`} ({num(view === "vms" ? c.VMs : c.Hosts)})</option>
            ))}
            {f.cluster && !(clusters.data ?? []).some((c) => c.Name === f.cluster && c.VC === f.vc) && <option value={`${f.vc}|${f.cluster}`}>{f.cluster}</option>}
          </select>
        </label>
        {!(view === "vms" && show === "slow") && (
          <label className="fl">Sort by
            <select className="sel" value={sortVal} onChange={(e) => set("sort", e.target.value)}>
              {sorts.map(([k, label]) => <option key={k} value={k}>{label}</option>)}
            </select>
          </label>
        )}
        {view === "vms" && (
          <div className="fl" role="group" aria-label="Show only" style={{ flexBasis: "100%" }}>Show only
            <div className="togs">
              <div className="seg" role="radiogroup" aria-label="Health">
                <button type="button" aria-pressed={show === ""} onClick={() => update({ slow: "", problems: "" })}>All VMs</button>
                <button type="button" aria-pressed={show === "slow"} onClick={() => update({ slow: "1", problems: "" })}>
                  Slow now<small>{est.data ? num(est.data.SlowTotal) : ""}</small>
                </button>
                <button type="button" aria-pressed={show === "problems"} onClick={() => update({ problems: "1", slow: "" })}>
                  Path problems<small>{num((iss.single_fabric ?? 0) + (iss.path_host_blind ?? 0))}</small>
                </button>
              </div>
              {show !== "slow" && <Toggle on={f.rdm} onChange={(v) => set("rdm", v ? "1" : "")} label="Has RDMs" />}
              {f.host && <Toggle on onChange={() => set("host", "")} label={`Host ${f.host}`} />}
              {active && <button type="button" className="linkish" onClick={() => { setQ(""); setSp(new URLSearchParams(sp.get("sort") ? { sort: sp.get("sort")! } : {}), { replace: true }); }}>Clear filters</button>}
            </div>
          </div>
        )}
      </section>

      <section className="pn pb">
        {view === "vms" && show === "slow" ? <SlowTable e={est.data} q={dq} vc={f.vc} cluster={f.cluster} /> : view === "vms" ? (
          <PagedTable<VMRow>
            key="vms"
            queryKey={["vms", f, sort]}
            url={vmUrl}
            columns={vmColumns}
            sort={sort}
            onSort={(s) => set("sort", s)}
            sortable={{ name: "name", vc: "vc", cluster: "cluster", datastore: "datastore", lat: "-lat", rlat: "-rlat", iops: "-iops", RDMs: "-rdms", Fabrics: "fabrics" }}
            label="VMs"
            height={720}
          />
        ) : (
          <PagedTable<HostRow>
            key="hosts"
            queryKey={["hosts", f.q, f.vc, f.cluster, sort]}
            url={hostUrl}
            columns={hostColumns}
            sort={sort}
            onSort={(s) => set("sort", s)}
            sortable={{ name: "name", vc: "vc", cluster: "cluster", FI: "fi", HBAs: "hbas", LUNs: "-luns", VMs: "-vms" }}
            label="ESXi hosts"
            height={720}
            rowHeight={41}
          />
        )}
      </section>
      {view === "vms" && <p className="note">Inventory from kuparashit, latency and IOPS from Aria (15-minute average). Filtering, sorting and paging run on the server, across every VM.</p>}
    </>
  );
}

type SlowKey = "now" | "normal" | "ratio" | "name";

function SlowTable({ e, q, vc, cluster }: { e?: Estate; q: string; vc: string; cluster: string }) {
  const [sk, setSk] = useState<SlowKey>("now");
  const [desc, setDesc] = useState(true);
  if (!e) return <div className="note">Loading slow VMs…</div>;
  const val = (v: SlowVM): number | string => sk === "name" ? v.Name : sk === "normal" ? v.Normal ?? -1 : sk === "ratio" ? (v.Normal ? (v.Now ?? 0) / v.Normal : Infinity) : v.Now ?? -1;
  const rows = (e.Slow ?? [])
    .filter((v) => (!q || v.Name.startsWith(q)) && (!vc || v.VC === vc) && (!cluster || v.Cluster === cluster))
    .sort((a, b) => { const x = val(a), y = val(b); const c = x < y ? -1 : x > y ? 1 : 0; return desc ? -c : c; });
  const causes = new Map((e.Causes ?? []).map((c) => [c.Key, c]));
  const th = (k: SlowKey, label: string, n = true) => {
    const on = sk === k;
    return (
      <th className={n ? "n" : undefined} aria-sort={on ? (desc ? "descending" : "ascending") : undefined}>
        <button type="button" className={on ? "on" : undefined} onClick={() => { if (on) setDesc(!desc); else { setSk(k); setDesc(k !== "name"); } }}>
          {label}<span className="sortmark" aria-hidden="true">{on ? (desc ? "↓" : "↑") : "↕"}</span>
        </button>
      </th>
    );
  };
  return (
    <div>
      <p className="note" style={{ margin: "0 0 8px" }}>{num(e.SlowTotal)} VMs at {e.SlowMs} ms or more and at least {e.SlowRatio}x their 4-week normal{e.SlowTotal > (e.Slow ?? []).length ? `; the slowest ${(e.Slow ?? []).length} are listed` : ""}{rows.length !== (e.Slow ?? []).length ? `, ${num(rows.length)} match the filters` : ""}.</p>
      <div className="scroll" style={{ maxHeight: 720 }}>
        <table>
          <thead><tr>{th("name", "VM", false)}<th>Cluster and host</th>{th("now", "Write latency")}{th("normal", "Normal")}{th("ratio", "Times normal")}<th>Last 24 h</th><th>Cause</th><th>Fabrics</th></tr></thead>
          <tbody>
            {rows.map((v, i) => {
              const c = causes.get(v.Cause);
              return (
                <tr key={`${v.VC}/${v.Name}`} className={i === 0 && sk === "now" && desc ? "hot" : undefined}>
                  <td><Link to={`/vms/${enc(v.VC)}/${enc(v.Name)}`}><b>{v.Name}</b></Link></td>
                  <td>{v.Cluster}<Link className="sub" to={`/hosts/${enc(v.VC)}/${enc(v.Host)}`}>{v.Host}</Link></td>
                  <td className="n crit">{ms(v.Now)}</td>
                  <td className="n">{ms(v.Normal)}</td>
                  <td className="n">{v.Normal && v.Now ? `${(v.Now / v.Normal).toFixed(1)}x` : "–"}</td>
                  <td><SparkCell name={v.Name} /></td>
                  <td>{c ? (c.Kind === "group" ? <>{c.Group}<span className="sub">{arrayLabel(c.Array)}</span></> : <>Host side<span className="sub">{c.Host}</span></>) : ""}</td>
                  <td>{v.Fabrics === 1 ? <span className="warn">one only</span> : v.Fabrics === 2 ? "A + B" : "?"}</td>
                </tr>
              );
            })}
          </tbody>
        </table>
        {rows.length === 0 && <div className="empty">No slow VM matches these filters.</div>}
      </div>
    </div>
  );
}
