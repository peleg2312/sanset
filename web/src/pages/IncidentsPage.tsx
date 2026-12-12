import "./storage.css";
import "./fabric.css";
import "./incidents.css";
import { Link, useParams } from "react-router-dom";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { ObjTotals, type ChartMark } from "./ObjectPage";
import { api, serialsShort, elemLink, elemName, fmtWhen, minutes, num, qs, refLink, refName, type IncidentDetail, type IncidentRow, type IncidentsResp, type IncidentSignal } from "../api";
import { Failed, Loading } from "../components/Status";
import { Purpose } from "../components/Purpose";
import { Sev } from "../components/Sev";
import { useUrlState } from "../components/urlState";
import { FilterInput } from "../components/FilterInput";
import { SortTh } from "../components/SortTh";
import { CloseOut, ObjectNotes, RunbookDrafts, SeenBefore } from "../components/Memory";
import { InvestigateButton } from "../components/InvestigateButton";
import { CopyTicket } from "../components/CopyTicket";
import { RankCauses } from "../components/RankCauses";
import { IncidentLayer } from "../components/LatencyBudget";

const PAGE = 50;
const sourceName: Record<string, string> = {
  rootcause: "Root cause", offnormal: "Off normal", check: "New finding", stale: "Stale source", grafana: "Grafana",
};

export const sev = (s: string): "crit" | "warn" => (s === "crit" ? "crit" : "warn");

/** The element as "Storage group SG_ORA on 0123", linked to its page. */
export function Elem({ el, quiet, bare, under }: { el: string; quiet?: boolean; bare?: boolean; under?: string }) {
  const [kind, full] = elemName(el);
  // "FA-1D on PowerMax 000197900412" reads "FA-1D" when the line already names PowerMax 000197900412 (under).
  const on = / on (.+)$/.exec(full);
  const name = under && on && under.includes(on[1]) ? full.slice(0, on.index) : full;
  const to = elemLink(el);
  // bare: the caller already wrote the kind ("FE directors FA-1D, FA-2D").
  const body = <>{!bare && <><span className="note">{kind}</span> </>}{quiet ? name : <b>{name}</b>}</>;
  return to ? <Link className="inc-el" to={to}>{body}</Link> : <span className="inc-el">{body}</span>;
}

/** "Dec 8 07:12 · 1 h 35 min" or "since 07:12 · 25 min". */
export function span(r: { Start: string; End?: string; Open: boolean; Minutes: number }): string {
  const start = fmtWhen(r.Start);
  if (r.Open) return `since ${start} · ${minutes(r.Minutes)}`;
  // A closed incident reads "10:19 to 10:21 · 2 min": the start alone read like the closing time.
  const end = r.End ? Date.parse(r.End) : NaN;
  if (Number.isNaN(end)) return `${start} · ${minutes(r.Minutes)}`;
  return `${start} to ${fmtWhen(r.End!)} · ${minutes(Math.max(r.Minutes, Math.round((end - Date.parse(r.Start)) / 60000)))}`;
}

export function blast(r: { VMs: number; Hosts: number; PVs: number; StaleVMs?: number }): string {
  const p: string[] = [];
  if (r.VMs) p.push(`${num(r.VMs)} VM${r.VMs === 1 ? "" : "s"}`);
  if (r.Hosts) p.push(`${num(r.Hosts)} host${r.Hosts === 1 ? "" : "s"}`);
  if (r.PVs) p.push(`${num(r.PVs)} PV${r.PVs === 1 ? "" : "s"}`);
  // A stale source hits nothing: its VMs' numbers are old. Said as such, never as a blast radius.
  if (!p.length && r.StaleVMs) return `numbers old for ${num(r.StaleVMs)} VM${r.StaleVMs === 1 ? "" : "s"}`;
  return p.join(", ") || "nothing mapped";
}

/** "of 2,270 reachable": the VMs behind the incident's element, when more than the affected ones. */
export function reach(r: { VMs: number; ReachVMs?: number }): string {
  return r.ReachVMs && r.ReachVMs > r.VMs ? `of ${num(r.ReachVMs)} reachable` : "";
}

/** The object page of an array target port named "PowerMax 000197900745 FA-3D:4" or "NetApp ntap-01 svm/lif". */
function targetLink(name: string): string | undefined {
  const pm = /^PowerMax (\S+) (\S+)$/.exec(name);
  if (pm) return `/o/pmax-port${qs({ array: pm[1], port: pm[2] })}`;
  const na = /^NetApp (\S+) ([^/\s]+)\/(\S+)$/.exec(name);
  if (na) return `/o/netapp-lif${qs({ cluster: na[1], svm: na[2], lif: na[3] })}`;
  return undefined;
}

function Row({ r }: { r: IncidentRow }) {
  return (
    // No red fill on the row: the severity icon is the signal (most open incidents are critical, a red table says nothing).
    <tr>
      <td className="inc-sev">{r.Open ? <Sev s={sev(r.Severity)} compact /> : <span className="tag ok">closed</span>}</td>
      <td className="inc-t"><Link to={`/incidents/${r.ID}`} title={serialsShort(r.Title)}><b>{serialsShort(r.Title)}</b></Link>{r.Practice && <span className="inc-practice" title={`On test objects during a game day by ${r.Practice}: a drill, not a real problem`}>practice</span>}<span className="sub">{r.ID}</span></td>
      <td className="inc-where-c"><Elem el={r.Element} quiet /></td>
      <td className="inc-when">{fmtWhen(r.Start)}<span className="sub">{r.Open ? (r.Minutes < 1 ? "just started" : `going on, ${minutes(r.Minutes)}`) : `lasted ${minutes(r.Minutes)}`}</span></td>
      <td className="n inc-blast">{blast(r)}{reach(r) && <span className="sub" title="VMs whose storage runs through its element; the number above is the VMs its signals are about">{reach(r)}</span>}</td>
      <td className="n">{num(r.Signals)}</td>
    </tr>
  );
}

// Incidents: one row per group of signals, open first, then newest.
export function IncidentsPage() {
  const [p, set] = useUrlState({ state: "all", q: "", since: "7d", offset: 0, sort: "" });
  const q = useQuery({
    queryKey: ["incidents", p],
    queryFn: ({ signal }) => api<IncidentsResp>(`/api/incidents${qs({ state: p.state === "all" ? "" : p.state, q: p.q, since: p.since, sort: p.sort, offset: p.offset, limit: PAGE })}`, signal),
    refetchInterval: 60_000, placeholderData: keepPreviousData,
  });
  if (q.isPending) return <Loading what="incidents" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const th = (id: string, label: string, first: "" | "-" = "", cls?: string) => <SortTh id={id} first={first} className={cls} sort={p.sort} onSort={(v) => set({ sort: v, offset: 0 })}>{label}</SortTh>;
  return (
    <div className="fz inc">
      <div className="st-head">
        <div><h1>Incidents<small>{d.Open ? `${num(d.Open)} open` : "none open"}</small></h1><Purpose /></div>
      </div>
      {/* Filters on one row under the title: beside it they wrapped onto two ragged rows at 1280 and 1440. */}
      <div className="inc-bar">
        <div className="seg sm" role="group" aria-label="Which incidents">
          {([["all", "All"], ["open", "Open"], ["closed", "Closed"]] as const).map(([v, l]) => (
            <button key={v} type="button" aria-pressed={p.state === v} onClick={() => set({ state: v, offset: 0 })}>{l}</button>
          ))}
        </div>
        <div className="seg sm" role="group" aria-label="How far back">
          {([["24h", "24 h"], ["7d", "7 days"], ["30d", "30 days"]] as const).map(([v, l]) => (
            <button key={v} type="button" aria-pressed={p.since === v} onClick={() => set({ since: v, offset: 0 })}>{l}</button>
          ))}
        </div>
        <FilterInput className="inp search" type="search" placeholder="Name, element, alert…" aria-label="Filter incidents" value={p.q} onCommit={(v) => set({ q: v, offset: 0 })} />
      </div>
      {!d.Configured && <p className="note warn">Incidents are off (api.incidents.disabled).</p>}
      <section className="pn">
        {d.Incidents.length === 0 ? (
          <div className="empty">{p.q || p.state !== "all" ? <>No incidents match these filters. <button type="button" className="btn xs" onClick={() => set({ q: "", state: "all", offset: 0 })}>Show all</button></> : `No incidents in the last ${p.since === "24h" ? "24 hours" : p.since === "30d" ? "30 days" : "7 days"}: nothing on the SAN has gone wrong together. SANset groups problems as soon as it sees them.`}</div>
        ) : (
          <div className="scroll">
            <table className={`fixed cg-tbl inc-tbl${q.isPlaceholderData ? " dim" : ""}`}>
              <thead><tr><th className="inc-sev"><span className="sr">State</span></th>{th("title", "Incident")}{th("where", "Where")}{th("start", "When", "-")}{th("blast", "Blast radius", "-", "n")}{th("signals", "Signals", "-", "n")}</tr></thead>
              <tbody>{d.Incidents.map((r) => <Row key={r.ID} r={r} />)}</tbody>
            </table>
          </div>
        )}
        <div className="st-foot">
          <span>
            {d.Total > PAGE ? `${num(p.offset + 1)} to ${num(p.offset + d.Incidents.length)} of ${num(d.Total)} · ` : ""}
            <span title={`Kept in ${d.Where}`}>{d.Computed ? `checked ${fmtWhen(d.Computed)}` : "not checked yet"}</span>
            {!d.Webhook && <> · Grafana alerts off (no webhook token)</>}
          </span>
          {d.Total > PAGE && (
            <span style={{ display: "flex", gap: 6 }}>
              <button type="button" className="btn xs" disabled={p.offset === 0} onClick={() => set({ offset: Math.max(0, p.offset - PAGE) })}>Previous</button>
              <button type="button" className="btn xs" disabled={p.offset + PAGE >= d.Total} onClick={() => set({ offset: p.offset + PAGE })}>Next</button>
            </span>
          )}
        </div>
      </section>
      <RunbookDrafts />
      <details className="how" style={{ margin: "4px 2px" }}>
        <summary>How incidents are made</summary>
        <ul className="fz-expl">
          <li>Signals: SANset's root causes, objects far off their normal, new setup-check findings, stale sources and Grafana alerts.</li>
          <li>Signals that start within 15 minutes of each other and share a part of the SAN path (host, port, storage group, director, pool, or the array or switch one of them is about) become one incident. Nothing joins an incident 90 minutes after it started.</li>
          <li><b>Where</b> is the lowest part of the path all its signals share. <b>Blast radius</b> counts the VMs, hosts and OpenShift volumes its signals are about (busy directors: the VMs behind them); "of N reachable" is everything whose storage runs through its element. A stale source hits no VM: it says whose numbers are old.</li>
          <li>An incident closes 10 minutes after its last signal ends. A signal that comes back within 15 minutes reopens it.</li>
          <li>Each closed incident is remembered by its structure. <b>Seen before</b> finds past ones built the same way; <b>Close out</b> records what fixed it, and two with one fix make a runbook draft.</li>
        </ul>
      </details>
    </div>
  );
}

/** The full VM list when the list page can filter to exactly this element (an array, a cluster, a vCenter). */
function allVMs(d: IncidentDetail): string | undefined {
  const el = d.Element;
  // The VM list's array filter takes a PowerMax serial, a PowerFlex system or an ONTAP cluster.
  const m = /^(array|ontap|pfsystem):(.+)$/.exec(el);
  if (m) return `/vms?array=${encodeURIComponent(m[2])}`;
  // Storage groups: the group itself, or an RDF group's slow groups (its blast radius, as the API counts it).
  const sgs = el.startsWith("sg:") ? [el] : el.startsWith("srdf:") ? [...new Set(d.Members.flatMap((x) => x.Subjects ?? []).filter((x) => x.startsWith("sg:")))] : [];
  if (sgs.length) return `/vms${qs({ group: sgs.map((x) => x.slice(3)).sort().join(",") })}`;
  if (el.startsWith("director:")) return `/vms${qs({ director: el.slice(9) })}`;
  // The VM list cut to the cluster or vCenter (the element's own link opens its object page).
  if (el.startsWith("cluster:")) { const [vc, ...c] = el.slice(8).split("/"); return `/vms${qs({ vc, cluster: c.join("/") })}`; }
  if (el.startsWith("vcenter:")) return `/vms${qs({ vc: el.slice(8) })}`;
  return undefined;
}

/** The button for the element's page, named by where it goes ("LUNs on this array", not "Open RDF group"). */
function destName(to: string): string {
  const p = to.split(/[/?]/)[1];
  return ({ luns: to.startsWith("/luns/") ? "Open LUN" : "Its LUNs", vms: to.startsWith("/vms/") ? "Open VM" : "Its VMs", hosts: "Open host", fabric: to === "/fabric" ? "Fabrics" : "Open switch",
    arrays: "Open array", replication: "Replication", heatmap: "Heatmap", ocp: "OpenShift volumes", sources: "Sources", checks: "Open check" } as Record<string, string>)[p] ?? "Open";
}

/** One plain sentence for someone who is not a SAN expert: how big, still going or not. */
function plain(d: IncidentDetail, active: number): string {
  const [kind] = elemName(d.Element);
  const part = kind === "PowerMax" || kind === "NetApp" || kind === "PowerFlex" ? "array" : /^.[a-z]/.test(kind) ? kind[0].toLowerCase() + kind.slice(1) : kind;
  const what = d.Blast.VMs + d.Blast.Hosts + d.Blast.PVs === 0
    ? (d.Blast.StaleVMs ? `No VM is hit; the numbers of ${num(d.Blast.StaleVMs)} VMs are old until the source answers` : "No VM or volume is known to use this part")
    : d.Blast.ReachVMs && d.Blast.ReachVMs > d.Blast.VMs ? `Its signals are about ${blast(d.Blast)}, of ${num(d.Blast.ReachVMs)} VMs that use storage through this ${part}`
      : `${blast(d.Blast)} use storage through this ${part}`;
  const n = d.Members.length + (d.Dropped ?? 0);
  const state = !d.Open ? "It is over." : !active ? "No signal is active now; it closes 10 minutes after the last one ends."
    : n === 1 ? "It is still going on." : `${num(active)} of ${num(n)} signals are still active.`;
  return `${what}. ${state}`;
}

/** "FE directors FA-1D, FA-2D, FA-3D" instead of "FE director FA-1D on PowerMax 0412, FE director FA-2D on PowerMax 0412, …". */
function OnPath({ els, under }: { els: string[]; under: string }) {
  const groups = new Map<string, string[]>();
  for (const e of els) { const k = elemName(e)[0]; groups.set(k, [...(groups.get(k) ?? []), e]); }
  return <>{[...groups].map(([kind, es], g) => (
    <span key={kind}>{g ? "; " : ""}<span className="note">{es.length > 1 && !kind.endsWith("s") ? `${kind}${/(ch|sh|x)$/.test(kind) ? "es" : "s"}` : kind}</span>{" "}
      {es.map((e, i) => <span key={e}>{i ? ", " : ""}<Elem el={e} quiet bare under={under} /></span>)}
    </span>
  ))}</>;
}

function SignalRow({ m }: { m: IncidentSignal }) {
  const open = !m.End;
  // "Host side, esx-r02-02: …" already names its host: the element line then only says whether it is active.
  const named = serialsShort(m.Title).includes(elemName(m.Element)[1]);
  return (
    <li className={`inc-sig${open ? " open" : ""}`}>
      <span className="inc-time">{fmtWhen(m.Start)}{m.End ? `–${fmtWhen(m.End)}` : ""}</span>
      <span className="inc-src"><span className={`tag ${open ? sev(m.Severity) : "info"}`}>{sourceName[m.Source] ?? m.Source}</span></span>
      <span className="inc-body">
        {m.Link ? <Link to={m.Link}><b>{serialsShort(m.Title)}</b></Link> : <b>{serialsShort(m.Title)}</b>}
        {named
          ? (m.Detail || open) && <span className="sub">{m.Detail}{m.Detail && open ? " · " : ""}{open ? "active" : ""}</span>
          : <>{m.Detail && <span className="sub">{m.Detail}</span>}<span className="sub"><Elem el={m.Element} quiet />{open ? " · active" : ""}</span></>}
      </span>
    </li>
  );
}

function Chips({ title, refs, kind, total, more }: { title: string; refs?: string[]; kind: string; total: number; more?: string }) {
  if (!total) return null;
  return (
    <div className="inc-chips">
      <h3>{title}<span className="note"> {num(total)}</span></h3>
      <span className="chips">
        {(refs ?? []).map((r) => <Link key={r} className="chip" to={kind === "pv" ? `/ocp?cluster=${encodeURIComponent(r.split("/")[0])}&q=${encodeURIComponent(refName(r))}` : refLink(kind, r)}>{refName(r)}</Link>)}
        {total > (refs?.length ?? 0) && (more ? <Link className="note" to={more}>+{num(total - (refs?.length ?? 0))} more</Link> : <span className="note">+{num(total - (refs?.length ?? 0))} more</span>)}
      </span>
    </div>
  );
}

/** What changed on an incident's element: its path for a VM, host, LUN or switch, the array itself for array parts. "" when changes have no ref to it. */
function changesFor(el: string): string {
  const i = el.indexOf(":");
  const k = el.slice(0, i);
  const v = el.slice(i + 1);
  const root = v.split("/")[0];
  // Changes name a PowerMax or an ONTAP cluster "array:<name>".
  const rel = ["vm", "host", "lun", "switch", "sg", "port", "array"].includes(k) ? el
    : ["director", "ontap", "aggr", "navol"].includes(k) ? `array:${root}` : "";
  return rel ? `/history${qs({ since: "24h", related: rel })}` : "";
}

// One incident: what, where, how big, and its signals in time order.
/** The object an incident is on, as an object page (/api/obj/{kind}); null when it has none with charts. */
export function incidentObj(el: string): { kind: string; params: Record<string, string> } | null {
  const i = el.indexOf(":");
  const k = el.slice(0, i), v = el.slice(i + 1);
  const [a, ...rest] = v.split("/");
  const r = rest.join("/");
  switch (k) {
    case "sg": return { kind: "pmax-sg", params: { array: a, sg: r } };
    case "director": return { kind: "pmax-director", params: { array: a, director: r } };
    case "aggr": return { kind: "netapp-aggr", params: { cluster: a, aggr: r } };
    case "navol": return rest.length >= 2 ? { kind: "netapp-volume", params: { cluster: a, svm: rest[0], volume: rest.slice(1).join("/") } } : null;
    case "pfpool": return { kind: "pflex-pool", params: { system: a, pool: r } };
    case "pfsystem": return { kind: "pflex-system", params: { system: a } };
    case "pfvol": return { kind: "pflex-volume", params: { system: a, volume: r } };
    case "array": return { kind: "array", params: { platform: "powermax", name: a } };
    case "ontap": return { kind: "array", params: { platform: "ontap", name: a } };
    case "cluster": return { kind: "vm-cluster", params: { vc: a, cluster: r } };
    case "host": return { kind: "esx-host", params: { vc: a, host: r } };
  }
  return null;
}

/** The incident's main object over its window and 2 hours each side (audit F9): its totals (or latency
 *  and how busy it is), the usual range shaded, a mark where it started (and ended), ticks where each signal began. */
function IncidentChart({ d }: { d: IncidentDetail }) {
  const o = incidentObj(d.Element);
  if (!o) return null;
  const start = Math.floor(Date.parse(d.Start) / 1000);
  const now = Math.floor(Date.now() / 60000) * 60;
  const end = d.End ? Math.min(now, Math.floor(Date.parse(d.End) / 1000) + 7200) : now;
  const from = start - 7200;
  const secs = Math.max(3600, Math.min(30 * 86400, Math.ceil((end - from) / 60) * 60));
  const marks: ChartMark[] = [{ t: start, label: "started", color: "#cf3f1c" }];
  if (d.End) marks.push({ t: Math.floor(Date.parse(d.End) / 1000), label: "ended", color: "#2f6b3a" });
  for (const m of d.Members) {
    const t = Math.floor(Date.parse(m.Start) / 1000);
    if (t > start + 60 && !marks.some((x) => Math.abs(x.t - t) < 120)) marks.push({ t, label: "", color: "#8a5a00", dash: true });
  }
  return <ObjTotals kind={o.kind} params={o.params} range={`${secs}s`} at={end < now - 120 ? end : undefined} marks={marks}
    title={`${elemName(d.Element).join(" ")} over the incident`}
    note="From 2 hours before it started. Red: it started; dashed: another signal began. Shaded: the usual range of the 7 days before."
    pick={(m) => !!m.Total || m.Group === "busy" || m.Group === "latency"} noCapacity />;
}

export function IncidentPage() {
  const { id = "" } = useParams();
  const q = useQuery({ queryKey: ["incident", id], queryFn: ({ signal }) => api<IncidentDetail>(`/api/incidents/${encodeURIComponent(id)}`, signal), refetchInterval: 60_000 });
  if (q.isPending) return <Loading what="the incident" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const members = [...d.Members].sort((a, b) => Date.parse(a.Start) - Date.parse(b.Start));
  const active = d.Members.filter((m) => !m.End).length;
  const to = elemLink(d.Element);
  const up = d.Path.filter((e) => e !== d.Element && !e.startsWith("vm:") && !e.startsWith("lun:") && !e.startsWith("pv:"));
  return (
    <div className="fz inc">
      <div className="st-head">
        <div>
          <h1>{serialsShort(d.Name)}<small>{d.ID}</small></h1>
          <p className="purpose"><Link to="/incidents">Incidents</Link> · {d.Open ? <Sev s={sev(d.Severity)} /> : <span className="tag ok">closed</span>} {span(d)}</p>
        </div>
      </div>
      {d.ModelTitle && <p className="note">Title by the model; everything else is SANset's own. SANset's title: {serialsShort(d.Title)}</p>}
      <SeenBefore incident={d.ID} />
      <div className="inc-grid">
        <section className="pn">
          <div className="ph"><h2>Where</h2></div>
          <div className="pb">
            <p className="inc-where"><Elem el={d.Element} /></p>
            {/* An array-side switch port: what logs in there (FLOGI), linked to its page. */}
            {Object.entries(d.Attached ?? {}).slice(0, 4).map(([port, name]) => {
              const to = targetLink(name);
              return <p key={port} className="sub">{port !== d.Element && <><Elem el={port} quiet />: </>}attached: {to ? <Link to={to}>{name}</Link> : name}</p>;
            })}
            {up.length > 0 && <p className="sub">On the path: <OnPath els={up} under={elemName(d.Element).join(" ")} /></p>}
            <p className="inc-say">{plain(d, active)}</p>
            {d.Blast.VMs > 0 && <IncidentLayer id={d.ID} />}
            <div className="inc-next">
              <InvestigateButton req={{ Incident: d.ID }} label="Investigate" />
              <CopyTicket kind="incident" id={d.ID} />
              {to && <Link className="btn xs" to={to}>{destName(to)}</Link>}
              {changesFor(d.Element) && <Link className="btn xs" to={changesFor(d.Element)} title="Changes on this element in the 24 hours before now: zoning, masking, logins, LUNs">What changed, 24 h</Link>}
            </div>
          </div>
        </section>
        <section className="pn">
          <div className="ph"><h2>Blast radius</h2><span className="note">{d.Blast.VMs + d.Blast.Hosts + d.Blast.PVs ? `affected: ${blast(d.Blast)}` : blast(d.Blast)}{reach(d.Blast) ? ` · ${reach(d.Blast)} through this element` : ""}</span></div>
          <div className="pb">
            {d.Blast.VMs + d.Blast.Hosts + d.Blast.PVs === 0 ? <p className="sub">{d.Blast.StaleVMs ? `A source's numbers are old for ${num(d.Blast.StaleVMs)} VMs: they are not known to be hit, only not measured now.` : "No VM, host or OpenShift volume maps to this element."}</p> : (
              <>
                {reach(d.Blast) && <p className="sub">Listed: the VMs its signals are about. In all, {num(d.Blast.ReachVMs!)} VMs{d.Blast.ReachHosts ? ` on ${num(d.Blast.ReachHosts)} hosts` : ""} use storage through {elemName(d.Element).join(" ")}; not all of them are hit.</p>}
                {/* The list link names the element's whole VM list: only when that is the affected set. */}
                <Chips title="VMs" refs={d.Blast.SampleVMs} kind="vm" total={d.Blast.VMs} more={reach(d.Blast) ? undefined : allVMs(d)} />
                <Chips title="Hosts" refs={d.Blast.SampleHosts} kind="host" total={d.Blast.Hosts} />
                <Chips title="OpenShift volumes" refs={d.Blast.SamplePVs} kind="pv" total={d.Blast.PVs} />
              </>
            )}
          </div>
        </section>
      </div>
      <IncidentChart d={d} />
      {d.Blast.VMs > 0 && <RankCauses incident={d.ID} />}
      <section className="pn">
        <div className="ph"><h2>Signals<span className="count">{num(d.Members.length + (d.Dropped ?? 0))}</span></h2><span className="note">Oldest first</span></div>
        <ol className="inc-tl">{members.map((m) => <SignalRow key={m.Key + m.Start} m={m} />)}</ol>
        {d.Dropped ? <div className="st-foot"><span>{num(d.Dropped)} older ended signals not kept</span></div> : null}
      </section>
      {!d.Open && <CloseOut id={d.ID} />}
      <ObjectNotes object={`incident:${d.ID}`} label="this incident" />
    </div>
  );
}
