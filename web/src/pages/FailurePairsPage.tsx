import "./fabric.css";
import { useMemo } from "react";
import { Link } from "react-router-dom";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { createColumnHelper } from "@tanstack/react-table";
import { api, enc, fiLink, num, portLink, qs, arrayLink, type ClusterRisk, type FailurePair, type PairElem, type PairsResp } from "../api";
import { href } from "../base";
import { PagedTable } from "../components/PagedTable";
import { ListFilters } from "../components/ListFilters";
import { Chips } from "../components/Chips";
import { useUrlState } from "../components/urlState";
import { Purpose } from "../components/Purpose";
import { Answer } from "../components/Answer";
import { Term } from "../components/Term";
import { StaleNote } from "../components/Stale";
import { objectHref } from "../links";
import { Failed } from "../components/Status";
import { useSite } from "../site";

const kindLabel: Record<string, string> = { fabric: "Fabric", switch: "Switch", port: "Port-channel", fi: "FI", director: "Director", arrayport: "Array port", node: "ONTAP node", hba: "One HBA", pfpd: "PowerFlex" };
const kindChips = ["switch", "fi", "director", "arrayport", "node", "fabric", "hba", "pfpd"];

/** Where one failure unit's own page is ("" when it has none). */
function elemHref(e: PairElem): string {
  const [a, ...rest] = e.Value.split("/");
  switch (e.Kind) {
    case "switch": return `/fabric/${enc(e.Value)}`;
    case "port": return rest.length ? portLink(a, rest.join("/")) : "";
    case "fi": return rest.length ? fiLink(a, rest.join("/")) : "";
    case "fabric": return objectHref("fabric", { fabric: e.Value });
    // Each unit opens its own page: the director, the port (PowerMax) or FC LIF (NetApp, by WWPN), the ONTAP node, the protection domain.
    case "director": return rest.length ? objectHref("director", { array: a, director: rest.join("/") }) : "";
    case "arrayport": return rest.length ? objectHref("pmax-port", { array: a, port: rest.join("/") }) : e.Value.includes(":") ? `/o/netapp-lif${qs({ wwpn: e.Value })}` : e.Array ? arrayLink(e.Array, "") : "";
    case "node": return rest.length ? objectHref("node", { cluster: a, node: rest.join("/") }) : "";
    case "pfpd": return rest.length ? objectHref("pd", { system: a, pd: rest.join("/") }) : e.Array ? arrayLink(e.Array, "powerflex") : "";
    default: return "";
  }
}

/** A part's name as the app writes it: "PowerMax 000197900634 FA-2D" (full label, not a bare serial), and the
 *  last word ("FA-2D") never broken at its hyphen. */
function elemText(label: string) {
  const l = label.replace(/^(\d{9,})(?=\s|$)/, "PowerMax $1");
  const i = l.lastIndexOf(" ");
  return i < 0 ? l : <>{l.slice(0, i + 1)}<span style={{ whiteSpace: "nowrap" }}>{l.slice(i + 1)}</span></>;
}

// Cells use plain anchors: PagedTable routes them.
function Unit({ e }: { e: PairElem }) {
  const to = elemHref(e);
  return <>{to ? <a href={href(to)}>{elemText(e.Label)}</a> : <span>{elemText(e.Label)}</span>}<span className="sub">{kindLabel[e.Kind] ?? e.Kind}</span></>;
}

const col = createColumnHelper<FailurePair>();
const columns = [
  col.display({ id: "a", header: "First failure", size: 230, cell: (c) => <Unit e={c.row.original.A} /> }),
  col.display({ id: "b", header: "Second failure", size: 230, cell: (c) => <Unit e={c.row.original.B} /> }),
  col.accessor("VMs", { id: "vms", header: "VMs cut off", size: 100, meta: { num: true, title: "VMs left with no path to a disk when both fail. A VM that one of the two cuts alone is in the cluster table, not here" }, cell: (c) => c.getValue() ? <b className="crit">{num(c.getValue())}</b> : "0" }),
  col.accessor("PVs", { id: "pvs", header: "PVs", size: 70, meta: { num: true, title: "OpenShift volumes left with no path" }, cell: (c) => num(c.getValue()) }),
  col.accessor("Hosts", { id: "hosts", header: "Hosts", size: 70, meta: { num: true }, cell: (c) => num(c.getValue()) }),
  col.display({
    id: "who", header: "Who", size: 330, cell: (c) => {
      const p = c.row.original;
      const vm = (p.SampleVMs ?? [])[0];
      const cl = (p.TopClusters ?? []).map((x) => x.Cluster).join(", ");
      if (!vm) return <span className="sub">{p.Note ?? ""}</span>;
      return <>
        <a href={href(`/vms/${enc(vm.VC)}/${enc(vm.Name)}`)}>{vm.Name}</a>{p.VMs > 1 && <span className="note"> and {num(p.VMs - 1)} more</span>}
        <span className="sub">on <a href={href(`/hosts/${enc(vm.VC)}/${enc(vm.Host)}`)}>{vm.Host}</a>{cl ? ` · ${cl}${p.Clusters > (p.TopClusters ?? []).length ? ` +${p.Clusters - (p.TopClusters ?? []).length}` : ""}` : ""}</span>
      </>;
    },
  }),
] as never[];

/** Single points, one per line, each with the VMs it alone cuts off. */
function Singles({ es, vms }: { es: PairElem[] | null | undefined; vms: number[] | null | undefined }) {
  return (
    <ul className="fp-singles">
      {(es ?? []).map((e, i) => {
        const to = elemHref(e);
        const n = vms?.[i];
        return <li key={e.Kind + e.Value}>{to ? <Link to={to}>{elemText(e.Label)}</Link> : elemText(e.Label)}<span className="note"> {kindLabel[e.Kind] ?? e.Kind}{n != null ? ` · cuts ${num(n)} VM${n === 1 ? "" : "s"}` : ""}</span></li>;
      })}
    </ul>
  );
}

function Units({ es }: { es: PairElem[] | null | undefined }) {
  return <>{(es ?? []).map((e, i) => { const to = elemHref(e); return <span key={e.Kind + e.Value}>{i > 0 && " + "}{to ? <Link to={to}>{elemText(e.Label)}</Link> : elemText(e.Label)}</span>; })}</>;
}

/** Per ESXi cluster: hosts one failure from an outage now, and the worst pair. Paged on the server. */
function ClusterTable({ d, set, off }: { d: PairsResp; set: (kv: { coff: number }) => void; off: number }) {
  const rows: ClusterRisk[] = d.Clusters ?? [];
  if (!d.ClustersTotal) return null;
  return (
    <section className="pn">
      <div className="ph"><h2>By ESXi cluster<span className="count">{num(d.ClustersTotal)}</span></h2><span className="note">One failure away first</span></div>
      <table>
        <thead><tr>
          <th>Cluster</th><th className="n">Hosts</th>
          <th className="n" title="Hosts with a single point now: one more failure of it cuts their VMs off">One failure away</th>
          <th>Single points</th>
          <th className="n" title="Hosts with no single point that some pair of failures cuts">Two failures away</th>
          <th>Worst pair</th><th className="n">VMs it cuts</th>
        </tr></thead>
        <tbody>
          {rows.map((c) => (
            <tr key={c.VC + "/" + c.Cluster} className={c.OneAwayHosts ? "hot" : undefined}>
              <td>{objectHref("cluster", { vc: c.VC, cluster: c.Cluster }) ? <Link to={objectHref("cluster", { vc: c.VC, cluster: c.Cluster })}>{c.Cluster}</Link> : "no cluster"} <Link className="note" to={`/vms${qs({ view: "hosts", vc: c.VC, cluster: c.Cluster })}`} title="Its hosts in the Hosts list">{c.VC}</Link></td>
              <td className="n">{num(c.Hosts)}</td>
              <td className="n">{c.OneAwayHosts ? <b className="crit" title={`${num(c.OneAwayVMs)} VMs`}>{num(c.OneAwayHosts)}</b> : 0}</td>
              <td>{c.OneAwayHosts ? <Singles es={c.Singles} vms={c.SingleVMs} /> : <span className="muted">none</span>}</td>
              <td className="n">{num(c.TwoAwayHosts)}</td>
              <td>{c.WorstPair ? <Units es={c.WorstPair} /> : <span className="muted">none</span>}</td>
              <td className="n">{num(c.WorstPairVMs)}</td>
            </tr>
          ))}
        </tbody>
      </table>
      {d.ClustersTotal > d.ClusterLimit && (
        <div className="fz-pager">
          <span>{num(off + 1)} to {num(off + rows.length)} of {num(d.ClustersTotal)}</span>
          <span>
            <button type="button" className="btn xs" disabled={off === 0} onClick={() => set({ coff: Math.max(0, off - d.ClusterLimit) })}>Previous</button>
            <button type="button" className="btn xs" disabled={off + d.ClusterLimit >= d.ClustersTotal} onClick={() => set({ coff: off + d.ClusterLimit })}>Next</button>
          </span>
        </div>
      )}
    </section>
  );
}

export function FailurePairsPage() {
  const { site } = useSite();
  // One-HBA pairs ("fabric A + any one HBA of the host") are obvious and crowd out the switch and FI pairs:
  // hidden unless asked for (hba=1) or the One HBA part is picked.
  const [f, set] = useUrlState({ q: "", array: "", vc: "", kind: "", hba: "", sort: "", coff: 0 });
  const nohba = f.hba === "1" || f.kind.split(",").includes("hba") ? "" : "1";
  const params = useMemo(() => ({ q: f.q, kind: f.kind, nohba, sort: f.sort }), [f.q, f.kind, nohba, f.sort]);
  const sum = useQuery({
    queryKey: ["pairs-sum", site, params, f.coff],
    queryFn: ({ signal }) => api<PairsResp>(`/api/impact/pairs${qs({ ...params, limit: 1, coffset: f.coff, climit: 15 })}`, signal),
    placeholderData: keepPreviousData,
  });
  const url = useMemo(() => (offset: number, limit: number) => `/api/impact/pairs${qs({ ...params, offset, limit, climit: 0 })}`, [params]);
  const d = sum.data;
  const active = !!(f.q || f.kind || f.hba);
  const top = d?.Rows?.[0];
  if (sum.isError && !d) return <Failed error={sum.error} onRetry={() => sum.refetch()} />;
  return (
    <div className="fz">
      <div className="fz-head">
        <div><h1>Two failures<small>{d ? `${num(d.Total)} dangerous pair${d.Total === 1 ? "" : "s"}` : "…"}</small></h1><Purpose /></div>
        <div className="fz-acts"><Link className="btn sm" to="/impact">One failure</Link></div>
      </div>
      <StaleNote types={["mds", "ucs", "kuparashit", "unisphere", "powerflex"]} />
      {d && (
        <Answer tone={d.OneAwayHosts ? "crit" : top ? "warn" : "ok"}
          headline={d.OneAwayHosts
            ? <>{num(d.OneAwayHosts)} host{d.OneAwayHosts === 1 ? " is" : "s are"} one failure from an outage now: fix {d.OneAwayHosts === 1 ? "it" : "them"} first (cluster table below).</>
            : top ? <>No host is one failure away. The worst two failures, {top.A.Label} and {top.B.Label}, would cut off {num(top.VMs)} VMs{top.PVs ? ` and ${num(top.PVs)} PVs` : ""}.</>
            : <>No two failures cut any VM off its storage.</>}
          lines={[
            { label: "What this shows", body: <>Every pair of parts that, failing together, leaves VMs or OpenShift volumes with no <Term k="path">path</Term> to a disk: switches, <Term k="fi">FIs</Term> and their uplinks, array directors and ports, ONTAP nodes, one HBA plus one of these, and two SDSs of a PowerFlex domain. Worked out from the paths SANset already knows; nothing is sent to any switch or array.</> },
            { label: "What to do", body: <>Plan maintenance so the second part of a top pair is not also at risk, and spread hosts whose paths share two parts over more of them. Open a part to see what it carries.</> },
          ]} />
      )}
      {d && <ClusterTable d={d} set={set} off={d.ClusterOffset} />}
      <section className="pn">
        <ListFilters f={f} set={set} clear={["kind", "hba"]} placeholder="Switch, FI, array or port">
          <Chips label="Part" value={f.kind} onChange={(v) => set({ kind: v })} options={kindChips.map((k) => ({ value: k, label: kindLabel[k] }))} />
          <Chips label="HBA" value={f.hba} onChange={(v) => set({ hba: v })} options={[{ value: "1", label: "With one-HBA pairs" }]} />
        </ListFilters>
      </section>
      <section className="pn pb st-1l">
        <PagedTable<FailurePair>
          queryKey={["pairs", site, params]}
          url={url}
          columns={columns}
          sort={f.sort || "-vms"}
          onSort={(v) => set({ sort: v === "-vms" ? "" : v })}
          sortable={{ vms: "-vms", pvs: "-pvs", hosts: "-hosts" }}
          label="pairs"
          note={`Most VMs cut off first. A pair counts only VMs that need both to fail.${nohba ? " One-HBA pairs hidden." : ""}`}
          onClear={active ? () => set({ q: "", kind: "", hba: "" }) : undefined}
          rowHeight={50}
          fit
          uniform
        />
      </section>
      {d && (d.Notes ?? []).length > 0 && (
        <details className="fz-fold">
          <summary><span className="fz-chev" />How it is worked out<span className="note">{num(d.Families)} path layouts, {num(d.Millis)} ms</span></summary>
          <ul className="pb">{(d.Notes ?? []).map((n) => <li key={n}>{n}</li>)}</ul>
        </details>
      )}
    </div>
  );
}
