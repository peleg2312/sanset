import { fabricValue, useSite } from "../site";
import { Link, useSearchParams } from "react-router-dom";
import { useEffect, useState, type ReactNode } from "react";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { api, ApiError, arrayLabel, enc, fmtDateTime, loginsUnread, loginsUnreadWhy, num, portLink, qs, type ArraysResp, type FabricOverview, type Hit, type Impact, type ImpactVM, type PFImpact, type Switch } from "../api";
import { ArrayLink } from "../components/ArrayLink";
import { Failed, Loading } from "../components/Status";
import { StaleNote } from "../components/Stale";
import { Select } from "../components/Select";
import "./fabric.css";
import { Purpose } from "../components/Purpose";
import { clusterKey, clusterLabel } from "../links";
import { Term } from "../components/Term";
import { has, usePresent, type Need } from "../components/present";
import { objectHref } from "../links";

const kinds: [string, string][] = [["switch", "Switch"], ["port", "Switch port"], ["fi", "FI"], ["fabric", "Fabric"], ["host", "ESXi host"], ["array", "Array"], ["arrayport", "Array port"], ["director", "Director"],
  ["sds", "PowerFlex SDS"], ["pfpd", "Protection domain"], ["pfpool", "PowerFlex pool"], ["pfgateway", "PowerFlex gateway"]];
// Hover hints for the types people mix up.
const kindHint: Record<string, string> = {
  switch: "A whole MDS switch: reload, upgrade or power off", port: "One switch port: cable, optic or shut",
  fi: "One UCS fabric interconnect (side A or B): firmware upgrade or reboot", fabric: "Every switch and FI of one fabric",
  host: "One ESXi host: reboot or maintenance mode", array: "A whole PowerMax: every front-end port it has",
  arrayport: "One PowerMax front-end port (director:port) or a target WWPN", director: "One PowerMax director and all its ports",
  sds: "One PowerFlex SDS", pfpd: "One SDS of a protection domain", pfpool: "One SDS of a storage pool", pfgateway: "The PowerFlex gateway or MDM",
};
const pfKinds = new Set(["sds", "pfpd", "pfpool", "pfgateway"]);
// The source kinds each component type needs: a site without them gets no button for it.
const kindNeeds: Record<string, Need[]> = { switch: ["MDS"], port: ["MDS"], fi: ["UCS"], fabric: ["MDS", "UCS"], host: ["VMware"], array: ["PowerMax"], arrayport: ["PowerMax"], director: ["PowerMax"],
  sds: ["PowerFlex"], pfpd: ["PowerFlex"], pfpool: ["PowerFlex"], pfgateway: ["PowerFlex"] };
const placeholder: Record<string, string> = { switch: "e.g. mds-a-01", port: "e.g. mds-a-01/fc1/5", fi: "e.g. ucs-dc1/A", fabric: "site/A, e.g. maof/A (A or B: every site)", host: "e.g. vcsa-prod-01/esx-r07-15",
  array: "a PowerMax serial", arrayport: "array/FA-2D:4 or a target WWPN", director: "array/1D",
  sds: "e.g. pflex-01/sds-03", pfpd: "e.g. pflex-01/PD1", pfpool: "e.g. pflex-01/SP-SSD-1 or pflex-01/PD1/SP-SSD-1", pfgateway: "e.g. pflex-01" };

// The API wants switch/port; people paste "mds-a-01 fc1/5" as the switch prints it.
/** Why some lanes are not judged, from the server's reason (older answers: from the kind). */
function unknownWhy(why: string | undefined, kind: string): string {
  const w = why || (kind === "fi" ? "ucs" : kind === "arrayport" || kind === "director" ? "zoning" : "hba");
  return w === "ucs" ? "are on HBAs no polled UCS domain reports"
    : w === "zoning" ? "are on a fabric whose zoning SANset did not read"
    : w === "login" ? "use array ports logged in on no switch SANset read while a configured switch is unread"
    : "are on HBAs not seen on a polled switch";
}

/** Switches grouped by site and fabric ("maof fabric A"), as Two failures and History name them; no site: "Fabric A". Sites in /api/sites order. */
function fabricGroups(sws: Switch[], siteOrder: string[]): { value: string; label: string; side: string; list: Switch[] }[] {
  const by = new Map<string, Switch[]>();
  for (const x of sws) {
    const k = `${x.Site ?? ""}/${x.Fabric}`;
    by.set(k, [...(by.get(k) ?? []), x]);
  }
  const rank = (site: string) => { const i = siteOrder.indexOf(site); return i < 0 ? siteOrder.length : i; };
  return [...by.entries()].map(([k, list]) => {
    const i = k.lastIndexOf("/");
    const site = k.slice(0, i), side = k.slice(i + 1);
    return { value: site ? `${site}/${side}` : side, label: site ? `${site} fabric ${side}` : `Fabric ${side}`, side, list, site };
  }).sort((a, b) => rank(a.site) - rank(b.site) || a.site.localeCompare(b.site) || a.side.localeCompare(b.side));
}

function normalise(kind: string, v: string): string {
  v = v.trim();
  if (kind === "port" || kind === "host" || kind === "fi" || kind === "arrayport" || kind === "director" || kind === "sds" || kind === "pfpd" || kind === "pfpool") v = v.replace(/\s+/, "/");
  if (kind === "fabric") { const i = v.lastIndexOf("/"); v = v.slice(0, i + 1) + v.slice(i + 1).toUpperCase(); }
  return v;
}

/** A link to the component's own page, where it has one. */
function ObjLink({ kind, value }: { kind: string; value: string }) {
  const [a, ...rest] = value.split("/");
  if (kind === "switch") return <Link to={`/fabric/${enc(value)}`}>Open {value}</Link>;
  if (kind === "port" && rest.length) return <Link to={portLink(a, rest.join("/"))}>Open {a}</Link>;
  if (kind === "host" && rest.length) return <Link to={`/hosts/${enc(a)}/${enc(rest.join("/"))}`}>Open {rest.join("/")}</Link>;
  if (kind === "array" && value) return <ArrayLink name={value}>Open {arrayLabel(value)}</ArrayLink>;
  if (kind === "arrayport" && /^\d{6,}$/.test(a) && rest.length) return <Link to={objectHref("pmax-port", { array: a, port: rest.join("/") })}>Open {rest.join("/")}</Link>;
  if (kind === "director" && /^\d{6,}$/.test(a) && rest.length) return <Link to={objectHref("director", { array: a, director: rest.join("/") })}>Open {rest.join("/")}</Link>;
  if (kind === "fi" && rest.length) return <Link to={objectHref("fi", { domain: a, side: rest.join("/") })}>Open {a} FI-{rest.join("/")}</Link>;
  if (kind === "pfpd" && rest.length) return <Link to={objectHref("pd", { system: a, pd: rest.join("/") })}>Open {rest.join("/")}</Link>;
  if (kind === "pfpool" && rest.length) return <Link to={objectHref("pool", { system: a, pool: rest.join("/") })}>Open {rest.join("/")}</Link>;
  if (kind === "sds" && rest.length) return <Link to={objectHref("sds", { system: a, sds: rest.join("/") })}>Open {rest.join("/")}</Link>;
  return null;
}

/** A bare host name ("esx-r07-15"): the API wants vcenter/host, so find it and use the one match, or list them. */
function HostResolve({ name, onPick }: { name: string; onPick: (ref: string) => void }) {
  const q = useQuery({ queryKey: ["impact-host", name], queryFn: ({ signal }) => api<{ Hits: Hit[] | null }>(`/api/search${qs({ q: name, limit: 20 })}`, signal) });
  const hosts = (q.data?.Hits ?? []).filter((h) => h.Kind === "host");
  const exact = hosts.filter((h) => h.Name.toLowerCase() === name.toLowerCase());
  const pick = exact.length === 1 ? exact[0].Ref : "";
  useEffect(() => { if (pick) onPick(pick); }, [pick]); // eslint-disable-line react-hooks/exhaustive-deps
  if (q.isPending || pick) return <Loading what={`host ${name}`} />;
  if (q.isError) return <Failed error={q.error} />;
  const list = exact.length ? exact : hosts;
  if (!list.length) return <div className="st-gone" role="status">No ESXi host named <b>{name}</b>. Check the name, or type it as vcenter/host.</div>;
  return (
    <div className="pn imp-hosts">
      <div className="ph"><h2>Which {name}?</h2><span className="note">{list.length} hosts match</span></div>
      <ul className="fz-rows">{list.map((h) => <li key={h.Ref}><button type="button" className="linkish" onClick={() => onPick(h.Ref)}>{h.Name}</button><span className="note">{h.Where}</span><span /></li>)}</ul>
    </div>
  );
}

/** A fabric impact value as Two failures and History name it: "maof/A" is "maof fabric A", "A" is "fabric A (every site)". */
function fabricLabel(v: string): string {
  const i = v.lastIndexOf("/");
  return i < 0 ? `fabric ${v} (every site)` : `${v.slice(0, i)} fabric ${v.slice(i + 1)}`;
}

/** The surviving side of an FI, port-channel, switch or fabric going down (internal/api/impact_survivor.go). */
type SurvivorRow = { Lost: string; Survivor: string; Link: string; Ports: number; CapMBps: number; MovedMBps?: number; NowPct?: number; AfterPct?: number; PeakPct?: number; PeakAt?: string;
  State: "ok" | "warn" | "bad" | "nodata"; Note?: string };
type SurvivorResp = { Rows: SurvivorRow[] | null; Total: number; Over: number; Limit: number; Headline?: string; Note: string };
type ImpactS = Impact & { Survivor?: SurvivorResp | null };

const pctTxt = (v: number | undefined) => (v == null ? "–" : `${v >= 10 ? Math.round(v) : v.toFixed(1)}%`);

/** Can what is left carry the moved load: now, and at the busiest hour of the last 7 days. */
function SurvivorBlock({ sv }: { sv: SurvivorResp }) {
  const rows = sv.Rows ?? [];
  if (!rows.length) return null;
  const cls = (r: SurvivorRow, v: number | undefined) => (v == null ? undefined : v >= sv.Limit ? "crit" : r.State === "warn" && v >= sv.Limit * 0.75 ? "warn" : undefined);
  return (
    <Fold title="Surviving side load" note={sv.Over ? <b className="crit">{num(sv.Over)} over {sv.Limit}%</b> : `${num(sv.Total)} under ${sv.Limit}%`} open>
      <table className="imp-surv">
        <thead><tr>
          <th>Goes down</th><th>Carries its load</th>
          <th className="n" title="The busier direction of the ports that go down, now (15-minute average)">Moved now</th>
          <th className="n" title="The survivor's own load now">Busy now</th>
          <th className="n" title="The survivor with the moved load, now">With it now</th>
          <th className="n" title="The survivor with the moved load at the busiest hour of the last 7 days">Busiest hour</th>
        </tr></thead>
        <tbody>
          {rows.map((r) => (
            <tr key={r.Lost + r.Survivor} className={r.State === "bad" ? "hot" : undefined}>
              <td>{r.Lost}</td>
              <td>{r.Link ? <Link to={r.Link}>{r.Survivor}</Link> : r.Survivor}<span className="sub">{r.CapMBps ? `${num(r.Ports)} port${r.Ports === 1 ? "" : "s"} up, ${num(r.CapMBps)} MB/s` : ""}{r.Note ? `${r.CapMBps ? " · " : ""}${r.Note}` : ""}</span></td>
              <td className="n">{r.MovedMBps == null ? "–" : `${num(r.MovedMBps)} MB/s`}</td>
              <td className="n">{pctTxt(r.NowPct)}</td>
              <td className="n"><b className={cls(r, r.AfterPct)}>{pctTxt(r.AfterPct)}</b></td>
              <td className="n"><b className={cls(r, r.PeakPct)}>{pctTxt(r.PeakPct)}</b>{r.PeakAt && <span className="sub">{fmtDateTime(r.PeakAt)}</span>}</td>
            </tr>
          ))}
        </tbody>
      </table>
      {sv.Total > rows.length && <p className="note pb">The {num(rows.length)} busiest of {num(sv.Total)} shown.</p>}
      <p className="note pb">{sv.Note}</p>
    </Fold>
  );
}

function title(kind: string, value: string): string {
  switch (kind) {
    case "fabric": return `If ${fabricLabel(value)} goes down`;
    case "fi": return `If FI ${value} reboots`;
    case "port": return `If port ${value} goes down`;
    case "host": return `If host ${value.split("/").pop()} goes down`;
    case "array": { const l = arrayLabel(value); return `If ${/^PowerMax/i.test(l) ? l : `PowerMax ${l}`} goes down`; }
    case "arrayport": return `If array port ${value} goes down`;
    case "director": return `If director ${value} reboots`;
    case "node": return `If NetApp node ${value} is taken over`;
    case "sds": return `If SDS ${value} goes down`;
    case "pfpd": return `If one SDS of protection domain ${value} goes down`;
    case "pfpool": return `If one SDS of pool ${value} goes down`;
    case "pfgateway": return `If PowerFlex gateway or MDM ${value} goes down`;
    default: return `If ${value} goes down`;
  }
}

function VMs({ rows, total, unit, offset, limit, onPage, oneHost, down }: { rows: ImpactVM[]; total: number; unit: string; offset: number; limit: number; onPage: (o: number) => void; oneHost?: boolean; down?: Set<string> }) {
  if (total === 0) return <div className="pb muted">None.</div>;
  return (
    <>
      <table>
        <thead><tr><th>VM</th><th>Cluster</th>{!oneHost && <th>Host</th>}<th className="n">{unit}</th></tr></thead>
        <tbody className="fadein" key={offset}>
          {rows.map((v) => (
            <tr key={v.VC + v.Name}>
              <td><Link to={`/vms/${enc(v.VC)}/${enc(v.Name)}`}>{v.Name}</Link> <span className="note">{v.VC}</span></td>
              <td>{v.Cluster ? <Link to={objectHref("cluster", { vc: v.VC, cluster: v.Cluster })}>{v.Cluster}</Link> : <span className="muted">none</span>}</td>
              {!oneHost && <td><Link to={`/hosts/${enc(v.VC)}/${enc(v.Host)}`}>{v.Host}</Link>{down?.has(`${v.VC}/${v.Host}`) && <span className="imp-down" title="This host already had a path down before the change: its other fabric is not logged in">path already down</span>}</td>}
              <td className="n">{num(v.Devices)}</td>
            </tr>
          ))}
        </tbody>
      </table>
      {total > limit && (
        <div className="fz-pager">
          <span>{num(offset + 1)} to {num(offset + rows.length)} of {num(total)}</span>
          <span>
            <button type="button" className="btn xs" disabled={offset === 0} onClick={() => onPage(Math.max(0, offset - limit))}>Previous</button>
            <button type="button" className="btn xs" disabled={offset + limit >= total} onClick={() => onPage(offset + limit)}>Next</button>
          </span>
        </div>
      )}
    </>
  );
}

function Fold({ title, note, open, children }: { title: string; note?: ReactNode; open?: boolean; children: ReactNode }) {
  return (
    <details className="fz-fold" open={open}>
      <summary><span className="fz-chev" />{title}{note != null && <span className="note">{note}</span>}</summary>
      {children}
    </details>
  );
}

/** One short "Not counted" line; the full notes open under it. */
function Caveats({ d, kind, hostOnly }: { d: Impact; kind: string; hostOnly: boolean }) {
  const tr = d.Transit ?? null;
  const notes: string[] = [];
  const short: string[] = [];
  if (tr) {
    notes.push(tr.Note);
    if (!tr.Checked) short.push("paths that only cross this switch");
    else if (tr.Cut) short.push(`${num(tr.Cut)} host HBA${tr.Cut === 1 ? "" : "s"} cut off by the ISLs`);
  }
  if (d.Unknown > 0) {
    notes.push(`${num(d.Unknown)} paths ${unknownWhy(d.UnknownWhy, kind)} and are not judged.`);
    short.push(`${num(d.Unknown)} paths SANset cannot judge`);
  }
  if (d.ByZoningNote && !hostOnly) {
    notes.push(d.ByZoningNote);
    short.push(`${num(d.ByZoning ?? 0)} PowerMax paths judged by zoning alone`);
  }
  if (d.StaleNote && !hostOnly) {
    notes.push(d.StaleNote);
    short.push("switch or UCS data that is out of date");
  }
  if (!notes.length) return null;
  if (!short.length) return <p className="imp-caveat">{notes.join(" ")}</p>;
  return (
    <details className="imp-caveat">
      <summary>Not counted: {short.join(", ")}.</summary>
      {notes.map((n) => <p key={n}>{n}</p>)}
    </details>
  );
}

// ImpactPage answers "what breaks if I take this down": a verdict first, the lists folded below.
export function ImpactPage() {
  const [sp, setSp] = useSearchParams();
  const kind = sp.get("kind") ?? "";
  const value = sp.get("value") ?? "";
  const cluster = sp.get("cluster") ?? "";
  const cvc = sp.get("cvc") ?? ""; // the cluster's vCenter: names repeat across vCenters
  const [aOff, setAOff] = useState(0);
  const [rOff, setROff] = useState(0);
  const [allCl, setAllCl] = useState(false);
  const present = usePresent();
  const { sites } = useSite();
  const shown = kinds.filter(([k]) => has(present, kindNeeds[k]));
  const [draftPick, setDraftKind] = useState(kind || "switch");
  // The picked type, or the first one the site has (no switches: no "Switch" button to start on).
  const draftKind = shown.some(([k]) => k === draftPick) ? draftPick : (shown[0]?.[0] ?? draftPick);
  const [draft, setDraft] = useState(value);
  // Back/forward and links change the URL under the form: show what the page answers.
  useEffect(() => { if (kind) setDraftKind(kind); setDraft(value); }, [kind, value]);
  const fab = useQuery({ queryKey: ["fabric"], queryFn: ({ signal }) => api<FabricOverview>("/api/fabric", signal), staleTime: 300_000 });
  const arrq = useQuery({ queryKey: ["arrays"], queryFn: ({ signal }) => api<ArraysResp>("/api/arrays", signal), staleTime: 300_000,
    enabled: draftKind === "array" || draftKind === "arrayport" || draftKind === "director" });
  const pmax = (arrq.data?.Arrays ?? []).filter((a) => a.Platform === "powermax").map((a) => a.Name);
  const go = () => {
    setAOff(0);
    setROff(0);
    setSp(new URLSearchParams({ kind: draftKind, value: normalise(draftKind, draft) }));
  };
  const q = useQuery({
    queryKey: ["impact", kind, value, cluster, cvc, aOff, rOff],
    queryFn: ({ signal }) => api<ImpactS>(`/api/impact${qs({ kind, value, cluster, cvc, access_offset: aOff, redundancy_offset: rOff, limit: 15 })}`, signal),
    enabled: kind !== "" && value !== "" && !(kind === "host" && !value.includes("/")),
    placeholderData: keepPreviousData,
  });
  // A host reboot: its VMs move to the other hosts of the cluster, so say which of those already miss a path (as Check a change does).
  const hostVC = kind === "host" ? value.split("/")[0] : "";
  const hostCl = kind === "host" ? (q.data?.Clusters ?? []).find((c) => c.Cluster)?.Cluster ?? "" : "";
  const peers = useQuery({
    queryKey: ["impact-peers", hostVC, hostCl], enabled: hostCl !== "", staleTime: 60_000,
    queryFn: ({ signal }) => api<{ Rows: { VC: string; Name: string }[] | null; Total: number }>(`/api/hosts${qs({ vc: hostVC, cluster: hostCl, paths: "problem", offset: 0, limit: 6 })}`, signal),
  });
  const pickCluster = (c: string, vc = "") => {
    setAOff(0);
    setROff(0);
    const n = new URLSearchParams(sp);
    if (c) n.set("cluster", c);
    else n.delete("cluster");
    if (c && vc) n.set("cvc", vc);
    else n.delete("cvc");
    setSp(n);
  };
  const suggest: Record<string, string[]> = {
    switch: (fab.data?.Switches ?? []).map((s) => s.Name),
    fi: (fab.data?.FIs ?? []).map((f) => `${f.Domain}/${f.Side}`),
    fabric: [...fabricGroups(fab.data?.Switches ?? [], sites.map((x) => x.Name)).map((g) => g.value), ...(fabricValue("A") === "A" ? ["A", "B"] : [])],
    array: pmax,
    arrayport: pmax.map((a) => `${a}/`),
    director: pmax.map((a) => `${a}/`),
  };
  const main = shown.filter(([k]) => !pfKinds.has(k));
  const pf = shown.filter(([k]) => pfKinds.has(k));
  const pick = (k: string) => { setDraftKind(k); if (k !== kind) setDraft(""); };
  const picker = (
    <form className="pn fz-pick" aria-label="Pick a component" onSubmit={(e) => { e.preventDefault(); if (draft.trim()) go(); }}>
      <div className="seg" role="group" aria-label="Component type">
        {main.map(([k, l]) => (
          <button key={k} type="button" aria-pressed={draftKind === k} title={kindHint[k]} onClick={() => pick(k)}>{l}</button>
        ))}
      </div>
      {pf.length > 0 && (
        <Select size="sm" label="PowerFlex component" className={pfKinds.has(draftKind) ? "on" : undefined}
          value={pfKinds.has(draftKind) ? draftKind : ""} onChange={(v) => v && pick(v)}
          options={[{ value: "", label: "PowerFlex…" }, ...pf.map(([k, l]) => ({ value: k, label: l, hint: kindHint[k] }))]} />
      )}
      <input className="inp" aria-label="Component" value={draft} list={suggest[draftKind] ? `imp-${draftKind}` : undefined}
        onChange={(e) => setDraft(e.target.value)} placeholder={placeholder[draftKind] ?? ""} />
      {suggest[draftKind] && <datalist id={`imp-${draftKind}`}>{suggest[draftKind].map((x) => <option key={x} value={x} />)}</datalist>}
      <button type="submit" className="btn sm primary" disabled={!draft.trim()}>Check</button>
    </form>
  );
  if (!kind || !value) {
    // Starting state: every switch one click away, per fabric, with whole-fabric and weak-FI picks.
    const weakFIs = (fab.data?.FIs ?? []).filter((f) => f.UplinksUp < f.Uplinks).slice(0, 6);
    const sws = fab.data?.Switches ?? [];
    const groups = fabricGroups(sws, sites.map((x) => x.Name));
    const fis = fab.data?.FIs ?? [];
    const domains = [...new Set(fis.map((f) => f.Domain))].sort((a, b) => a.localeCompare(b, undefined, { numeric: true }));
    return (
      <div className="fz">
        <div className="fz-head"><div><h1>Maintenance impact</h1><Purpose /></div></div>
        <ol className="imp-how" aria-label="How it works">
          <li>Pick what you plan to restart, unplug or update: a switch, a <Term k="fi">fabric interconnect</Term>, a port, an array or a host.</li>
          <li>SANset follows every VM's <Term k="path">paths</Term> to its storage and takes that part away.</li>
          <li>Red means VMs would stop: fix them first. Amber means they keep running on fewer paths.</li>
        </ol>
        <p className="note">Two parts failing at once? <Link to="/failure-pairs">Two failures</Link> lists every pair that cuts VMs off, and the clusters one failure from an outage.</p>
        {picker}
        {fab.isPending && <div className="skel skel-pn" style={{ height: 180 }} aria-hidden="true" />}
        {sws.length > 0 && (
          <div className="fz-start">
            {groups.map((g) => (
              <section key={g.value} className={`pn fz-start-col ${g.side === "B" ? "fb" : "fa"}`} aria-label={g.label}>
                <div className="ph">
                  <h2>{g.label}<span className="count">{g.list.length} switch{g.list.length === 1 ? "" : "es"}</span></h2>
                  <Link className="btn xs" to={`/impact?kind=fabric&value=${enc(g.value)}`} title={`Every switch of ${g.label}`}>Whole fabric</Link>
                </div>
                <ul className="fz-rows">
                  {g.list.map((x) => (
                    <li key={x.Name}>
                      <Link to={`/impact?kind=switch&value=${enc(x.Name)}`}>{x.Name}</Link>
                      <span className="note" title={loginsUnread(x) ? loginsUnreadWhy(x) : undefined}>{loginsUnread(x) ? (x.FlogiState ? `logins not read: ${x.FlogiState}` : "logins not read") : `${num(x.HostHBAs)} ESXi HBAs`}</span>
                      {x.PortsUp < x.Ports ? <span className="note" title="Ports that are not up: most are simply unused. Switch inventory shows free ports.">{num(x.Ports - x.PortsUp)} ports not up</span> : <span />}
                    </li>
                  ))}
                </ul>
              </section>
            ))}
            {domains.length > 0 && (
              <section className="pn fz-start-col fz-start-fi" aria-label="Fabric interconnects">
                <div className="ph">
                  <h2>Fabric interconnects<span className="count">{num(domains.length)} domain{domains.length === 1 ? "" : "s"}</span></h2>
                </div>
                <ul className="fz-rows">
                  {domains.map((dm) => (
                    <li key={dm}>
                      <span>{dm}</span>
                      <span className="fz-fi-picks">
                        {fis.filter((f) => f.Domain === dm).map((f) => (
                          <Link key={f.Side} className={`btn xs${f.UplinksUp < f.Uplinks ? " warn" : ""}`} to={`/impact?kind=fi&value=${enc(`${f.Domain}/${f.Side}`)}`}
                            title={`${num(f.ESXiHBAs)} ESXi HBAs, uplinks ${f.UplinksUp} of ${f.Uplinks} up`}>FI-{f.Side}</Link>
                        ))}
                      </span>
                      <span />
                    </li>
                  ))}
                </ul>
              </section>
            )}
          </div>
        )}
        {weakFIs.length > 0 && (
          <div className="fz-quick">
            <span className="note">FIs with uplinks down</span>
            {weakFIs.map((f) => (
              <Link key={f.Domain + f.Side} className="btn xs" to={`/impact?kind=fi&value=${enc(`${f.Domain}/${f.Side}`)}`}>{f.Domain} FI-{f.Side}</Link>
            ))}
          </div>
        )}
      </div>
    );
  }
  // Which VMs break rests on what SANset last read from switches, UCS, vCenters and arrays: say when one is old.
  const head = <><div className="fz-head"><div><h1>Maintenance impact<small>{title(kind, value)}</small></h1><Purpose /></div></div><StaleNote types={["mds", "ucs", "kuparashit", "unisphere", "powerflex"]} /></>;
  if (kind === "host" && !value.includes("/")) {
    const onPick = (ref: string) => { setDraft(ref); setSp(new URLSearchParams({ kind, value: ref }), { replace: true }); };
    return <div className="fz">{head}{picker}<HostResolve name={value} onPick={onPick} /></div>;
  }
  if (q.isPending) return <div className="fz">{head}{picker}<Loading what={`impact of ${value}`} /></div>;
  if (q.isError) {
    const e = q.error;
    const named = e instanceof ApiError && (e.status === 404 || e.status === 400);
    return <div className="fz">{head}{picker}{named ? <div className="st-gone" role="status">{e.message.charAt(0).toUpperCase() + e.message.slice(1)}. Check the name.</div> : <Failed error={e} />}</div>;
  }
  const d = q.data;
  if (pfKinds.has(kind) && d.PowerFlex) return <div className="fz">{head}{picker}<PFView d={d} pf={d.PowerFlex} cluster={cluster} setAOff={setAOff} setROff={setROff} /></div>;
  const safe = d.LoseAccessCount === 0;
  const clusters = d.Clusters ?? [];
  const hit = clusters.filter((c) => c.LoseAccess > 0);
  const shownCl = allCl ? clusters : clusters.slice(0, 8);
  const clName = cluster ? clusterLabel({ VC: cvc, Cluster: cluster }, clusters) : "";
  const losers = d.LoseAccess ?? [];
  // Every losing VM's host (server-side, all pages); older answers: the page shown.
  const pageHosts = [...new Set(losers.map((v) => v.Host))];
  const nHosts = d.LoseAccessHosts ?? pageHosts.length;
  const hostNames = d.LoseAccessHosts != null ? d.LoseAccessHostNames ?? [] : pageHosts;
  const none = safe && d.LoseRedundancyCount === 0;
  const portish = kind === "port" || kind === "arrayport" || kind === "director";
  // A switch or ISL port that carries transit traffic: lanes passing through are not counted, so never "safe".
  // With the ISL map every route was followed: no host cut means transit is settled, not a question.
  const transit = d.Transit && !(d.Transit.Checked && !d.Transit.Cut) ? d.Transit : null;
  const hostOnly = kind === "host";
  const wholeArray = kind === "array";
  const down = new Set(d.AlreadyDown ?? []);
  const nDown = d.AlreadyDownHosts ?? 0;
  const peerRows = (peers.data?.Rows ?? []).filter((h) => `${h.VC}/${h.Name}` !== value);
  const peerTotal = (peers.data?.Total ?? 0) - ((peers.data?.Rows ?? []).length - peerRows.length);
  const stale = !!d.CheckFirst; // a switch or UCS domain stopped answering: the lists are a minimum
  // Every VM keeps a path, but the survivor (other FI's uplinks, the port-channel members left, the other fabric) is over its limit.
  const sv = d.Survivor ?? null;
  const overloaded = safe && !stale && !transit && !!sv?.Over;
  const tone = !safe ? (hostOnly ? "warn" : "crit") : overloaded ? "warn" : stale || transit || (none && portish) ? "unk" : "ok";
  const verdict = !safe && hostOnly ? `Move ${num(d.LoseAccessCount)} VM${d.LoseAccessCount === 1 ? "" : "s"} off first: they stop with the host`
    : !safe && wholeArray ? `Not safe: ${num(d.LoseAccessCount)} VM${d.LoseAccessCount === 1 ? "" : "s"} lose LUNs on this array`
    : !safe ? `Not safe: ${num(d.LoseAccessCount)} VM${d.LoseAccessCount === 1 ? "" : "s"} lose all paths`
    : overloaded ? `Check first: ${sv?.Headline ?? "the surviving side would be over its limit"}`
    : stale ? (none ? "Check first: switch or UCS data is out of date, so no VM can be ruled out" : "Check first: switch or UCS data is out of date, more VMs may lose a path")
    : transit ? (transit.Checked ? `Check first: ${num(transit.Cut ?? 0)} host HBA${transit.Cut === 1 ? "" : "s"} lose their route through it`
      : none ? "Check first: transit switch, paths crossing it are not counted" : "Check first: every counted VM keeps a path, transit paths are not counted")
    : none ? (portish ? "No ESXi host uses this port" : "Safe: no VM uses it")
    : "Safe: every VM keeps a path";
  const why = !safe && hostOnly
    ? `They run on this host${hit.length ? ` (${hit.map((c) => clusterLabel(c, clusters)).join(", ")})` : ""}. Put it in maintenance mode or vMotion them off; RDM VMs need a host that sees the same LUNs.`
    : !safe && wholeArray
    ? `Every LUN on it goes offline with it: these VMs have at least one LUN there${nHosts ? `, on ${num(nHosts)} hosts` : ""}${hit.length ? ` in ${hit.length > 2 ? `${hit.length} clusters` : hit.map((c) => clusterLabel(c, clusters)).join(", ")}` : ""}. A remote SRDF copy is not counted.`
    : !safe
    ? `${nHosts ? `On ${nHosts > 3 || hostNames.length === 0 ? `${num(nHosts)} hosts` : hostNames.join(", ")}` : ""}${hit.length ? ` in ${hit.length > 2 ? `${hit.length} clusters` : hit.map((c) => clusterLabel(c, clusters)).join(", ")}` : ""}. ${kind === "switch" || kind === "fi" || kind === "fabric" ? "They have no working route through the other fabric: fix that first." : "Fix them first."} Everything else keeps a path.`
    : overloaded ? `Every VM keeps a path, but the load moves to what is left and it is over ${sv?.Limit ?? 90}% busy: I/O there queues and VMs slow down. Move load first or pick a quieter hour (surviving side load below).`
    : stale ? (d.StaleNote ?? "")
    : none && transit ? "No host HBA or array port logs in to it."
    : none ? (portish ? "No VM path uses it: no ESXi HBA on it, and none zoned to it." : "No VM has a path through it.")
    : `${num(d.LoseRedundancyCount)} VMs run on fewer paths until it is back.`;
  return (
    <div className="fz">
      {head}
      {picker}
      <section className={`fz-verdict ${tone}`} aria-live="polite" key={kind + value}>
        <span className="ic" aria-hidden="true">{tone === "crit" || tone === "warn" ? "!" : tone === "unk" ? "?" : "✓"}</span>
        <div>
          <h2>{verdict}</h2>
          <p>{why} <span className="imp-open"><ObjLink kind={kind} value={value} /></span></p>
          {hostOnly && peerRows.length > 0 && <p className="imp-already">VMs moved off can land on <b>{num(peerTotal)} other host{peerTotal === 1 ? "" : "s"} of {hostCl}</b> that already miss a path: {peerRows.map((h, i) => <span key={h.Name}>{i > 0 && ", "}<Link to={`/hosts/${enc(h.VC)}/${enc(h.Name)}`}>{h.Name.split(".")[0]}</Link></span>)}{peerTotal > peerRows.length && ` and ${num(peerTotal - peerRows.length)} more`}. Fix them first, or keep VMs off them. <Link to={`/vms${qs({ view: "hosts", vc: hostVC, cluster: hostCl, paths: "problem" })}`}>Show them</Link></p>}
          {nDown > 0 && <p className="imp-already"><b>{num(nDown)} of {num(nHosts)} host{nHosts === 1 ? "" : "s"}</b> already had a path down before this change (their other fabric): that is why their VMs lose every path. <Link to="/vms?view=hosts&paths=problem">Hosts with path problems</Link></p>}
          {d.Takeover && <p className="imp-already">{d.Takeover}</p>}
          {d.Replication && <p className="imp-already">{d.Replication}</p>}
          <Caveats d={d} kind={kind} hostOnly={hostOnly} />
        </div>
      </section>
      {!none && (
        <div className="st-kpis">
          {hostOnly
            ? <div className={`kpi${d.LoseAccessCount ? " warn" : ""}`}><b>{num(d.LoseAccessCount)}</b><div><span>VMs to move off</span></div></div>
            : <>
              <div className={`kpi${d.LoseAccessCount ? " crit" : ""}`}><b>{num(d.LoseAccessCount)}</b><div><span>{wholeArray ? "VMs lose LUNs" : "VMs lose all paths"}</span></div></div>
              <div className={`kpi${nHosts ? " crit" : ""}`}><b>{num(nHosts)}</b><div><span>hosts affected</span></div></div>
            </>}
          <div className="kpi" title="They keep running, but with no backup route until it is back"><b>{num(d.LoseRedundancyCount)}</b><div><span>VMs on fewer paths</span></div></div>
          <div className="kpi"><b>{num(clusters.length)}</b><div><span>clusters touched</span></div></div>
        </div>
      )}
      {sv && <SurvivorBlock sv={sv} />}
      {!safe && (
        <Fold title={`${hostOnly ? "VMs to move off" : wholeArray ? "VMs that lose LUNs on it" : "VMs that lose all paths"}${cluster ? ` in ${clName}` : ""}`} note={num(d.LoseAccessTotal)} open>
          <VMs rows={losers} total={d.LoseAccessTotal} unit="LUNs lost" offset={d.AccessOffset} limit={d.Limit} onPage={setAOff} oneHost={hostOnly} down={down} />
        </Fold>
      )}
      {clusters.length > 1 && (
        <Fold title="By cluster" note={cluster ? <>showing {clName} · <button type="button" className="more" onClick={(e) => { e.preventDefault(); pickCluster(""); }}>all clusters</button></> : `${num(clusters.length)}, worst first`} open={!!cluster}>
          <table>
            <thead><tr><th>Cluster</th><th className="n">Lose all paths</th><th className="n">Fewer paths</th></tr></thead>
            <tbody>
              {shownCl.map((c) => (
                <tr key={clusterKey(c)} aria-selected={c.Cluster === cluster && (!cvc || c.VC === cvc)} className={c.LoseAccess ? "hot" : undefined}>
                  <td><button type="button" className="linkish" onClick={() => pickCluster(c.Cluster, c.VC)}>{clusterLabel(c, clusters)}</button></td>
                  <td className="n">{c.LoseAccess ? <b className="crit">{num(c.LoseAccess)}</b> : 0}</td>
                  <td className="n">{num(c.LoseRedundancy)}</td>
                </tr>
              ))}
            </tbody>
          </table>
          {clusters.length > 8 && <div className="fz-pager"><button type="button" className="more" onClick={() => setAllCl(!allCl)}>{allCl ? "Fewer" : `All ${clusters.length} clusters`}</button></div>}
        </Fold>
      )}
      {d.LoseRedundancyTotal > 0 && (
        <Fold title={`VMs on fewer paths${cluster ? ` in ${clName}` : ""}`} note={`${num(d.LoseRedundancyTotal)}, keep working`} open={safe}>
          <VMs rows={d.LoseRedundancy ?? []} total={d.LoseRedundancyTotal} unit="LUNs on fewer paths" offset={d.RedundancyOffset} limit={d.Limit} onPage={setROff} oneHost={hostOnly} />
        </Fold>
      )}
      {!none && (
        <Fold title="Before you start">
          <ol className="fz-steps">
            {!safe && wholeArray && <li>Move the {num(d.LoseAccessCount)} VMs above to another array (Storage vMotion) or agree a shutdown with their owners.</li>}
            {!safe && kind !== "host" && !wholeArray && <li>{nDown > 0 ? <>Bring back the missing path on the {num(nDown)} hosts marked "path already down" (<Link to="/vms?view=hosts&paths=problem">Hosts with path problems</Link>), and fix any other VM above</> : <>Fix the {num(d.LoseAccessCount)} VMs above</>} (logged-out HBA, missing zone or masking), then check again.</li>}
            {overloaded && <li>The surviving side would be over {sv?.Limit}% busy: move busy VMs off the hosts behind it, add or bring back uplinks, or pick the quietest hour (surviving side load above).</li>}
            {kind !== "host" && !wholeArray && <li>Make sure the other side is clean: no CRC or slow-drain ports on <Link to="/fabric">Fabrics</Link>.</li>}
            {kind !== "host" && <li>Make sure <Link to="/vms?slow=1">slow VMs</Link> is empty, so an old problem is not blamed on the change.</li>}
            {kind === "host" && <li>vMotion the VMs off first; RDM VMs need a host that sees the same LUNs.</li>}
            <li>After the change, check again: every VM back on all its paths.</li>
          </ol>
        </Fold>
      )}
    </div>
  );
}

// PFView is the PowerFlex answer: never "safe"; survivable means one copy left and a rebuild.
function PFView({ d, pf, cluster, setAOff, setROff }: { d: Impact; pf: PFImpact; cluster: string; setAOff: (o: number) => void; setROff: (o: number) => void }) {
  // Survivable still leaves one copy and a rebuild: amber "!", as Check a change shows it.
  const tone = pf.Verdict === "lose access" ? "crit" : pf.Verdict === "survivable" ? "warn" : pf.Verdict === "management only" ? "ok" : "unk";
  const head = { "lose access": "Not safe: data becomes unavailable", "check first": "Check first", survivable: "Survivable: one copy left, rebuild starts",
    "management only": "Management only: data I/O goes on" }[pf.Verdict] ?? pf.Verdict;
  const list = (xs: string[] | null, total: number) => (xs ?? []).join(", ") + (total > (xs ?? []).length ? ` and ${num(total - (xs ?? []).length)} more` : "");
  return (
    <>
      <section className={`fz-verdict ${tone}`} aria-live="polite">
        <span className="ic" aria-hidden="true">{tone === "crit" || tone === "warn" ? "!" : tone === "unk" ? "?" : "✓"}</span>
        <div>
          <h2>{head}</h2>
          <ul>{(pf.Reasons ?? []).map((r) => <li key={r}>{r}</li>)}</ul>
          {pf.Note && <p className="note">{pf.Note}</p>}
        </div>
      </section>
      <div className="st-kpis">
        <div className="kpi"><b>{num(pf.Volumes)}</b><div><span>volumes</span></div></div>
        <div className="kpi"><b>{num(pf.SDCCount)}</b><div><span><Term k="sdc">SDC</Term> hosts</span></div></div>
        <div className={`kpi${d.LoseAccessCount ? " crit" : ""}`}><b>{num(pf.VMs)}</b><div><span>VMs on them</span></div></div>
        <div className="kpi"><b>{num(pf.PVCount)}</b><div><span>OpenShift PVs</span></div></div>
      </div>
      {(pf.Domains ?? []).length > 0 && (
        <Fold title="Protection domains" note={num((pf.Domains ?? []).length)} open>
          <table>
            <thead><tr><th>System / domain</th><th><Term k="sds">SDS</Term> down</th><th className="n">SDSs</th><th className="n">Fault sets</th><th>Pools</th><th>Health read</th></tr></thead>
            <tbody>
              {(pf.Domains ?? []).map((x) => (
                <tr key={x.System + x.PD}>
                  <td>{x.System}/{x.PD || "?"}</td>
                  <td>{(x.SDSDown ?? []).join(", ")}{(x.AlreadyDown ?? []).length > 0 && <b className="crit"> · already down: {(x.AlreadyDown ?? []).join(", ")}</b>}</td>
                  <td className="n">{num(x.SDSTotal)}</td><td className="n">{x.FaultSets || "none"}</td>
                  <td>{(x.Pools ?? []).join(", ")}</td><td title={x.ReadAt}>{x.ReadAt && !isNaN(Date.parse(x.ReadAt)) ? fmtDateTime(x.ReadAt) : x.ReadAt}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </Fold>
      )}
      {d.LoseAccessTotal > 0 && (
        <Fold title={`VMs that lose their PowerFlex data${cluster ? ` in ${cluster}` : ""}`} note={num(d.LoseAccessTotal)} open>
          <VMs rows={d.LoseAccess ?? []} total={d.LoseAccessTotal} unit="volumes" offset={d.AccessOffset} limit={d.Limit} onPage={setAOff} />
        </Fold>
      )}
      {d.LoseRedundancyTotal > 0 && (
        <Fold title={`VMs left on one copy${cluster ? ` in ${cluster}` : ""}`} note={`${num(d.LoseRedundancyTotal)}, slower during rebuild`}>
          <VMs rows={d.LoseRedundancy ?? []} total={d.LoseRedundancyTotal} unit="volumes" offset={d.RedundancyOffset} limit={d.Limit} onPage={setROff} />
        </Fold>
      )}
      {pf.Volumes > 0 && <Fold title="Volumes" note={num(pf.Volumes)}><div className="pb">{list(pf.VolumeList, pf.Volumes)}</div></Fold>}
      {pf.SDCCount > 0 && <Fold title="SDC hosts" note={num(pf.SDCCount)}><div className="pb">{list(pf.SDCs, pf.SDCCount)}</div></Fold>}
      {pf.PVCount > 0 && <Fold title="OpenShift PVs" note={num(pf.PVCount)}><div className="pb">{list(pf.PVs, pf.PVCount)}</div></Fold>}
    </>
  );
}
