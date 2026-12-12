import { smooth } from "../base";
import "./storage.css";
import { useState } from "react";
import { csvName, download, toCSV } from "../csv";
import { Link } from "react-router-dom";
import { useQuery, keepPreviousData } from "@tanstack/react-query";
import { api, arrayLabel, bytes, enc, issueText, num, qs, refLink, shortNAA, type OwnerCap, type Reclaim, type ReclaimItem } from "../api";
import { ListFilters } from "../components/ListFilters";
import { Select } from "../components/Select";
import { SortTh } from "../components/SortTh";
import { useUrlState } from "../components/urlState";
import { Failed, Loading } from "../components/Status";
import { NetAppSizing } from "./NetAppSizing";
import { IdleStorage } from "./IdleStorage";
import { Purpose } from "../components/Purpose";
import { ArrayLink } from "../components/ArrayLink";
import { StaleNote } from "../components/Stale";
import { hasPlatform, usePresent } from "../components/present";
import { objectHref } from "../links";

const kinds: [string, string][] = [["lun", "Unused LUNs"], ["datastore", "Empty datastores"], ["powerflex", "Unmapped PowerFlex volumes"], ["pv", "Unbound OpenShift PVs"]];
const kindName = Object.fromEntries(kinds);
const PAGE = 15;
// The list's order when none is picked: most space back first, as the Back column shows it.
const SORT = "-size";
// WhereNetApp: the where filter names a NetApp cluster (internal/api/reclaim.go).
type ReclaimResp = Reclaim & { WhereNetApp?: boolean;
  /** Storage groups no host uses: Capacity › Owners' "Not in use", the same set and numbers (UX audit F110). */
  NoHost?: OwnerCap };

const objWord: Record<string, string> = { lun: "LUN", datastore: "Datastore", powerflex: "PowerFlex volume", pv: "PV" };
const countWord: Record<string, string> = { lun: "LUNs", datastore: "datastores", powerflex: "volumes", pv: "PVs" };
const oneWord: Record<string, string> = { lun: "LUN", datastore: "datastore", powerflex: "volume", pv: "PV" };
const counted = (n: number, k: string) => `${num(n)} ${n === 1 ? oneWord[k] ?? "item" : countWord[k] ?? "items"}`;

// Examples often end by repeating the risk name ("x: RDM that no host sees"); keep only the new part.
const example = (e: string, label: string) => {
  const i = e.indexOf(": ");
  return i > 0 && e.slice(i + 2).toLowerCase() === label.toLowerCase() ? e.slice(0, i) : e;
};

// What the first word of a risk example names, by risk kind.
const exampleObj: Record<string, "host" | "lun" | "vm"> = {
  hba_not_logged_in: "host", hba_not_zoned: "host", rdm_no_hosts: "lun", lun_conflict: "lun", powerflex_unmapped_in_use: "lun", path_host_blind: "vm",
};
const objTo = (kind: "host" | "lun" | "vm", name: string) =>
  kind === "lun" ? `/luns/${enc(name)}` : kind === "host" ? `/vms${qs({ view: "hosts", q: name })}` : `/vms${qs({ q: name })}`;

// Where the full list of a risk lives: its count opens it (examples show only a few).
const riskList: Record<string, string> = {
  single_fabric: "/vms?problems=1&tile=fabric", path_host_blind: "/vms?problems=1&tile=blind",
  hba_not_logged_in: "/fabric", hba_not_zoned: "/fabric", rdm_no_hosts: "/luns?kind=stale_rdm", lun_conflict: "/luns?kind=conflict",
};

// One risk example with the hosts, VMs and LUNs it names turned into links.
function Example({ text, kind }: { text: string; kind: string }) {
  const i = text.indexOf(": ");
  const head = i > 0 ? text.slice(0, i) : text;
  const rest = i > 0 ? text.slice(i) : "";
  const k = exampleObj[kind] ?? (head.startsWith("naa.") ? "lun" : undefined);
  const parts = rest.split(/(naa\.[0-9a-f]+|\bhost [\w.-]+)/i).map((t, j) => {
    if (/^naa\./i.test(t)) return <Link key={j} to={objTo("lun", t)} className="mono" title={t}>{shortNAA(t)}</Link>;
    if (/^host /i.test(t)) return <span key={j}>host <Link to={objTo("host", t.slice(5))}>{t.slice(5)}</Link></span>;
    return t;
  });
  return (
    <>
      {k ? <Link to={objTo(k, head)} className={head.startsWith("naa.") ? "mono" : undefined} title={head}>{head.startsWith("naa.") ? shortNAA(head) : head}</Link> : head}
      {parts}
    </>
  );
}

// A PV row: "Released PV, no pods, last claim ns/name". The claim is what people know it by.
const pvClaim = (it: ReclaimItem) => (it.Kind === "pv" ? /, last claim (.+)$/.exec(it.Detail)?.[1] ?? "" : "");
// PowerFlex evidence ends with the volume id: kept in the tooltip, not in the cell.
// "SDC" is PowerFlex's word for a host's client: say host first, keep the term for the expert.
export const reclaimEvidence = (it: ReclaimItem) => (it.Kind === "pv" ? it.Detail.replace(/ PV, no pods.*$/, ", no pods") : it.Detail.replace(/, volume id [0-9a-f]+$/i, "").replace(/\bno SDC\b/, "no host (SDC)"));

// Where a candidate lives, linked: arrays and PowerFlex systems to their page, OpenShift clusters to their PVs
// (and the array that holds the PV's space below).
function Where({ it }: { it: ReclaimItem }) {
  if (!it.Where) return <span className="muted">not polled</span>;
  if (it.Kind === "pv") return (
    <>
      <Link to={`/ocp${qs({ cluster: it.Where })}`} title={`OpenShift cluster ${it.Where}`}>{it.Where}</Link>
      {it.Array && it.Array !== it.Where && <span className="sub">on <ArrayLink name={it.Array} /></span>}
    </>
  );
  if (it.Kind === "datastore") return <span title={it.Where}>{it.Where}</span>;
  return <ArrayLink name={it.Where} />;
}

export function ReclaimObj({ it }: { it: ReclaimItem }) {
  if (it.Kind === "pv") {
    const claim = pvClaim(it);
    return (
      <>
        <span title={claim ? `${claim} (${it.Name})` : it.Name}>
          <Link to={`/ocp${qs({ cluster: it.Where, q: it.Name })}`}><b>{claim || it.Name}</b></Link>
        </span>
        <span className="sub">
          PV{claim && <span className="mono" title={it.Name}> {it.Name.length > 14 ? `${it.Name.slice(0, 12)}…` : it.Name}</span>}
          {it.Ref && <> on <Link to={refLink("lun", it.Ref)} className="mono" title={it.Ref}>{shortNAA(it.Ref)}</Link></>}
        </span>
      </>
    );
  }
  const isNAA = it.Name.startsWith("naa.");
  // A datastore mounted in two vCenters comes as "DS_X, DS_X": name it once (Where lists both vCenters).
  const label = isNAA ? shortNAA(it.Name) : [...new Set(it.Name.split(", "))].join(", ");
  return (
    <>
      {/* A datastore opens its own page (its LUN is the link under it); a LUN or volume opens the LUN page. */}
      <span title={it.Name}>{it.Kind === "datastore" && objectHref("datastore", { name: it.Name.split(", ")[0], vc: it.Where && !it.Where.includes(",") ? it.Where : "" })
        ? <Link to={objectHref("datastore", { name: it.Name.split(", ")[0], vc: it.Where && !it.Where.includes(",") ? it.Where : "" })}><b>{label}</b></Link>
        : it.Ref ? <Link to={refLink("lun", it.Ref)} className={isNAA ? "mono" : ""}><b>{label}</b></Link> : <b>{label}</b>}</span>
      <span className="sub">{objWord[it.Kind] ?? kindName[it.Kind]}{it.Ref && !isNAA ? (it.Kind === "datastore" ? <> <Link className="mono" to={refLink("lun", it.Ref)} title="Its LUN">{shortNAA(it.Ref)}</Link></> : <span className="mono"> {shortNAA(it.Ref)}</span>) : ""}</span>
    </>
  );
}

// What Reclaim checks on NetApp, and where NetApp space is (this page's NetApp volume sizes, #netapp).
function NetAppScope() {
  return (
    <>
      only LUNs that ESXi hosts see but no datastore or RDM uses. ONTAP igroups, snapshots and free space in a volume are not read: for NetApp space see{" "}
      <button type="button" className="linkish" onClick={() => document.getElementById("netapp")?.scrollIntoView({ behavior: smooth() })}>NetApp volume sizes</button> below.
    </>
  );
}

// One next step per type for the "Check" rows: the server's reason with counts made general.
const stepOf = (it: ReclaimItem) => it.Reason.replace(/from \d+ hosts?/, "from the hosts that see it").replace(/\.$/, "");

function reclaimCSV(rows: ReclaimItem[]): string {
  return toCSV(["type", "object", "device", "where", "size_bytes", "allocated_bytes", "detail", "verdict", "reason"],
    rows.map((r) => [r.Kind, r.Name, r.Ref, r.Where, r.SizeBytes, r.AllocBytes ?? "", r.Detail, r.Safe ? "safe" : "check", r.Reason]));
}

export function ReclaimPage() {
  const present = usePresent();
  const [{ kind, safe, offset, q: text, where, sort: picked }, set] = useUrlState({ kind: "", safe: "", offset: 0, q: "", where: "", sort: "" });
  const sort = picked || SORT;
  const [exp, setExp] = useState("");
  const q = useQuery({
    queryKey: ["reclaim", kind, safe, offset, text, where, sort],
    queryFn: ({ signal }) => api<ReclaimResp>(`/api/reclaim${qs({ kind, safe, q: text, where, sort, offset, limit: PAGE })}`, signal),
    placeholderData: keepPreviousData,
  });
  if (q.isPending) return <Loading what="reclaim candidates" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const all = Object.values(d.Totals ?? {}).reduce((a, t) => ({ n: a.n + t.Count, b: a.b + t.Bytes, safe: a.safe + t.Safe, alloc: a.alloc + (t.AllocBytes ?? 0), known: a.known + (t.AllocKnown ?? 0) }), { n: 0, b: 0, safe: 0, alloc: 0, known: 0 });
  // Verdict counts for the chosen type (or all types), for the filter buttons.
  const vc = Object.entries(d.Totals ?? {}).filter(([k]) => !kind || k === kind).reduce((a, [, t]) => ({ n: a.n + t.Count, safe: a.safe + t.Safe }), { n: 0, safe: 0 });
  const exportCSV = async () => {
    setExp("Exporting…");
    try {
      const full = await api<Reclaim>(`/api/reclaim${qs({ kind, safe, q: text, where, sort, limit: 500, offset: 0 })}`);
      let rows = full.Rows ?? [];
      for (let o = 500; o < full.Total; o += 500) rows = rows.concat((await api<Reclaim>(`/api/reclaim${qs({ kind, safe, q: text, where, sort, limit: 500, offset: o })}`)).Rows ?? []);
      download(csvName("sanset-reclaim"), reclaimCSV(rows));
      setExp("");
    } catch (e) {
      setExp(`Export failed: ${e instanceof Error ? e.message : String(e)}`);
    }
  };
  const pick = (k: string) => set({ kind: k, offset: 0 });
  const riskN = d.Risks.reduce((n, r) => n + r.Count, 0);
  // Before you reclaim: the first step for each type on this page that needs a check.
  const steps = [...new Map(d.Rows.filter((it) => !it.Safe && it.Reason).reverse().map((it) => [it.Kind, stepOf(it)] as const))].sort(([a], [b]) => kinds.findIndex(([k]) => k === a) - kinds.findIndex(([k]) => k === b));
  return (
    <>
      <div className="st-head">
        {/* Lead with the space that would come back (allocated, where the array reports it), not the thin provisioned sizes. */}
        <div><h1>Reclaim and risks<small title={all.known < all.n ? `Arrays report allocated space for ${num(all.known)} of ${num(all.n)} candidates` : undefined}>
          {all.known ? `${bytes(all.alloc)} back` : "Space back not reported"}{all.known && all.known < all.n ? ` (${num(all.known)} of ${num(all.n)} known)` : ""}
          {` · ${num(all.n)} candidates${all.b ? `, ${bytes(all.b)} provisioned` : ""} · ${num(all.safe)} safe now`}
          {riskN > 0 && <> · <button type="button" className="linkish rc-jump" onClick={() => document.getElementById("risks")?.scrollIntoView({ behavior: smooth() })}>{num(riskN)} topology risk{riskN === 1 ? "" : "s"}</button></>}</small></h1><Purpose everySite /></div>
      </div>
      <StaleNote types={["kuparashit", "unisphere", "powerflex", "openshift"]} />
      <div className="st-kpis">
        {kinds.map(([k, label]) => {
          const t = d.Totals?.[k];
          if (!t?.Count && kind !== k) return null;
          return (
            <button key={k} type="button" className="kpi" aria-pressed={kind === k} onClick={() => pick(kind === k ? "" : k)} title={kind === k ? "Show all types" : `Show only ${label.toLowerCase()}`}>
              <b title={t?.AllocKnown ? "Allocated space the arrays report: what removing them gives back" : "Provisioned: the arrays report no allocated space"}>{t?.AllocKnown ? bytes(t.AllocBytes) : t?.Bytes ? bytes(t.Bytes) : num(t?.Count ?? 0)}</b>
              <div><span>{label}</span><small>{[counted(t?.Count ?? 0, k), t?.Bytes ? `${bytes(t.Bytes)} prov.` : "", t?.Safe ? `${num(t.Safe)} safe` : "", k === "lun" && t?.NoGroup ? `${num(t.NoGroup)} in no storage group, ${num(t.Count - t.NoGroup)} seen by hosts (the LUN list's Unused filter)` : ""].filter(Boolean).join(", ")}</small></div>
            </button>
          );
        })}
      </div>
      {d.NoHost && d.NoHost.Devices > 0 && (
        <p className="note rc-nohost">
          <b>Masked to no host:</b>{" "}
          <Link to={`/capacity${qs({ view: "groups", owner: d.NoHost.Owner })}`} title="The storage groups no ESXi cluster, OpenShift cluster or other host uses: the same set as Capacity › Owners">
            {bytes(d.NoHost.Bytes)} provisioned in {num(d.NoHost.Groups)} storage group{d.NoHost.Groups === 1 ? "" : "s"} ({num(d.NoHost.Devices)} device{d.NoHost.Devices === 1 ? "" : "s"})</Link>{" "}
          that no host uses. They are counted by group, not in the candidates below: a group with no masking view, or one whose hosts are gone, is space to check first.
        </p>
      )}
      <section className="pn">
        <div className="ph">
          <h2>Candidates{kind && <span className="count">{kindName[kind].toLowerCase()}</span>}</h2>
          <div className="tools rc-tools">
            <div className="seg sm" role="group" aria-label="Verdict">
              {([["", "All", vc.n], ["1", "Safe", vc.safe], ["0", "Check", vc.n - vc.safe]] as const).map(([v, l, n]) => (
                <button key={v} type="button" aria-pressed={safe === v} disabled={!n && safe !== v} onClick={() => set({ safe: v, offset: 0 })}>{l}<small>{num(n)}</small></button>
              ))}
            </div>
            {kind && <button type="button" className="linkish" style={{ fontSize: 13 }} onClick={() => pick("")}>All types</button>}
            <ListFilters f={{ q: text, array: "", vc: "", where }} clear={["where"]} set={(kv) => set({ ...kv, offset: 0 })} placeholder="Name, NAA or detail">
              {(Object.keys(d.Wheres ?? {}).length > 1 || where) && (
                <Select size="sm" label="Array or vCenter" prefix="Array" value={where} onChange={(v) => set({ where: v, offset: 0 })}
                  options={[{ value: "", label: "All" }, ...Object.entries(d.Wheres ?? {}).sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0])).map(([k, n]) => ({ value: k, label: arrayLabel(k), count: n })),
                    ...(where && !d.Wheres?.[where] ? [{ value: where, label: arrayLabel(where) }] : [])]} />
              )}
            </ListFilters>
            <button type="button" className="btn xs" disabled={!d.Total || exp === "Exporting…"} onClick={exportCSV} title="CSV of the filtered list, for your change process. SANset changes nothing.">Export</button>
            {exp && <span className="note" role="status">{exp}</span>}
          </div>
        </div>
        {d.Rows.length === 0 ? (
          <div className="empty">{d.WhereNetApp && !text && !kind && !safe
            ? <>Nothing on {where}. Reclaim lists <NetAppScope /></>
            : text || where ? "Nothing matches these filters." : `Nothing to reclaim${kind ? " of this type" : ""}.`}</div>
        ) : (
          <div className="scroll">
            <table className="st-tbl fixed st-1l" style={{ opacity: q.isPlaceholderData ? 0.5 : 1, transition: "opacity .18s" }}>
              <colgroup><col style={{ width: "28%" }} /><col style={{ width: "18%" }} /><col style={{ width: "9%" }} /><col /><col style={{ width: 90 }} /></colgroup>
              <thead><tr><SortTh id="name" sort={sort} onSort={(v) => set({ sort: v, offset: 0 })}>Object</SortTh><SortTh id="where" sort={sort} onSort={(v) => set({ sort: v, offset: 0 })}>Where</SortTh><SortTh id="size" first="-" className="n" title="Allocated (space back), and provisioned below" sort={sort} onSort={(v) => set({ sort: v, offset: 0 })}>Back</SortTh><th>Evidence</th><th>Verdict</th></tr></thead>
              <tbody>
                {d.Rows.map((it, i) => (
                  <tr key={it.Kind + it.Where + it.Name + i}>
                    <td><ReclaimObj it={it} /></td>
                    <td><Where it={it} /></td>
                    <td className="n" title={`${it.AllocBytes != null ? `${bytes(it.AllocBytes)} allocated` : "allocated not reported"}, ${it.SizeBytes ? `${bytes(it.SizeBytes)} provisioned` : "size unknown"}`}>
                      {it.AllocBytes != null ? bytes(it.AllocBytes) : <span className="muted">–</span>}
                      <span className="sub">{it.SizeBytes ? `of ${bytes(it.SizeBytes)}` : "size n/a"}</span>
                    </td>
                    <td title={it.Detail}>{reclaimEvidence(it)}</td>
                    <td title={it.Reason}>{/* Most rows need a check, so Check stays neutral and Safe is the one that stands out. */}
                      {it.Safe ? <span className="tag ok">Safe</span> : it.Detail.startsWith("replicated") ? <span className="tag crit">Replicated</span> : <span className="tag info">Check</span>}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        {steps.length > 0 && (
          <ul className="note" style={{ listStyle: "none", margin: 0, padding: "8px 14px 0", fontSize: 12.5, display: "flex", flexDirection: "column", gap: 2 }} aria-label="What to check first">
            {steps.map(([k, r]) => <li key={k}><b style={{ color: "var(--ink)", fontWeight: 600 }}>Check {countWord[k] ?? k}:</b> {r}.</li>)}
          </ul>
        )}
        {hasPlatform(present, "netapp") && !(d.WhereNetApp && d.Rows.length === 0) && <p className="note" style={{ margin: 0, padding: "6px 14px 0", fontSize: 12.5 }}><b>NetApp:</b> Reclaim lists <NetAppScope /></p>}
        <div className="st-foot">
          <span>{d.Total ? `${num(offset + 1)} to ${num(offset + d.Rows.length)} of ${num(d.Total)}` : ""}</span>
          <span style={{ display: "flex", gap: 6 }}>
            <button type="button" className="btn xs" disabled={offset === 0} onClick={() => set({ offset: Math.max(0, offset - PAGE) })}>Previous</button>
            <button type="button" className="btn xs" disabled={offset + PAGE >= d.Total} onClick={() => set({ offset: offset + PAGE })}>Next</button>
          </span>
        </div>
      </section>
      <section className="pn" id="risks" aria-labelledby="h-risks">
        <div className="ph"><h2 id="h-risks">Topology risks{riskN > 0 && <span className="count">{num(riskN)}</span>}</h2>{!d.FabricRead && <span className="note">{hasPlatform(present, "mds") ? "No switch data yet" : "No MDS switch configured"}, so single-fabric VMs are not checked.</span>}</div>
        {d.Risks.length === 0 ? (
          <div className="empty">No topology risks found.</div>
        ) : (
          <table className="st-tbl fixed st-1l">
            <colgroup><col style={{ width: "30%" }} /><col style={{ width: "8%" }} /><col /></colgroup>
            <thead><tr><th>Risk</th><th className="n">Count</th><th>Examples</th></tr></thead>
            <tbody>
              {d.Risks.map((r) => (
                <tr key={r.Kind}>
                  <td title={issueText[r.Kind] ?? r.Kind}>{issueText[r.Kind] ?? r.Kind}</td>
                  <td className={`n ${r.Count ? "warn" : ""}`}>{riskList[r.Kind] && r.Count ? <Link className="rc-n" to={riskList[r.Kind]} title="List them all">{num(r.Count)}</Link> : num(r.Count)}</td>
                  <td className="note" title={(r.Examples ?? []).join("; ")}>
                    {r.Kind === "single_fabric"
                      ? (r.Examples ?? []).map((e, i) => <span key={e}>{i > 0 && ", "}<Link to={refLink("vm", e)}>{e.split("/").slice(1).join("/")}</Link></span>)
                      : (r.Examples ?? []).map((e, i) => <span key={e}>{i > 0 && "; "}<Example text={example(e, issueText[r.Kind] ?? r.Kind)} kind={r.Kind} /></span>)}
                    {r.Count > (r.Examples ?? []).length && (r.Examples ?? []).length > 0 && <span className="muted">{r.Kind === "single_fabric" ? "," : ";"} {num(r.Count - (r.Examples ?? []).length)} more</span>}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>
      <IdleStorage />
      {/* NetApp sizes only where Harvest reports NetApp. */}
      {hasPlatform(present, "netapp") && <NetAppSizing />}
    </>
  );
}
