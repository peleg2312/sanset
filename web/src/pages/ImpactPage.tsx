import { Link, useSearchParams } from "react-router-dom";
import { useEffect, useState, type ReactNode } from "react";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { api, ApiError, enc, fmtDateTime, num, qs, type ArraysResp, type FabricOverview, type Hit, type Impact, type ImpactVM, type PFImpact } from "../api";
import { ArrayLink } from "../components/ArrayLink";
import { Select } from "../components/Select";
import { Failed, Loading } from "../components/Status";
import "./fabric.css";
import { Purpose } from "../components/Purpose";
import { has, usePresent, type Need } from "../components/present";

const kinds: [string, string][] = [["switch", "Switch"], ["port", "Switch port"], ["fi", "FI"], ["fabric", "Fabric"], ["host", "ESXi host"], ["array", "Array"], ["arrayport", "Array port"], ["director", "Director"],
  ["sds", "SDS"], ["pfpd", "Protection domain"], ["pfpool", "Pool"], ["pfgateway", "Gateway or MDM"]];
// Plain-word hints on the type buttons, for people who do not know the SAN words.
const kindTip: Record<string, string> = { port: "One port of an MDS switch (an SFP or cable swap)", fi: "UCS fabric interconnect: the blade chassis' link to the SAN",
  fabric: "Every switch of SAN fabric A or B", array: "A whole PowerMax array (all its front-end ports)", arrayport: "One front-end port of a PowerMax (or a target WWPN)",
  director: "A PowerMax front-end director: all its ports at once" };
const pmaxKinds = new Set(["array", "arrayport", "director"]);
const pfKinds = new Set(["sds", "pfpd", "pfpool", "pfgateway"]);
// The source kinds each component type needs: a site without them gets no button for it.
const kindNeeds: Record<string, Need[]> = { switch: ["MDS"], port: ["MDS"], fi: ["UCS"], fabric: ["MDS", "UCS"], host: ["VMware"], array: ["PowerMax"], arrayport: ["PowerMax"], director: ["PowerMax"],
  sds: ["PowerFlex"], pfpd: ["PowerFlex"], pfpool: ["PowerFlex"], pfgateway: ["PowerFlex"] };
const placeholder: Record<string, string> = { switch: "e.g. mds-a-01", port: "e.g. mds-a-01/fc1/5", fi: "e.g. ucs-dc1/A", fabric: "A or B", host: "e.g. vcsa-prod-01/esx-r07-15",
  array: "e.g. 000120000001 (PowerMax serial)", arrayport: "e.g. 000120000001/FA-2D:4 or a target WWPN", director: "e.g. 000120000001/1D",
  sds: "e.g. pflex-01/sds-03", pfpd: "e.g. pflex-01/PD1", pfpool: "e.g. pflex-01/SP-SSD-1 or pflex-01/PD1/SP-SSD-1", pfgateway: "e.g. pflex-01" };

// The API wants switch/port; people paste "mds-a-01 fc1/5" as the switch prints it.
/** Why some lanes are not judged, from the server's reason (older answers: from the kind). */
function unknownWhy(why: string | undefined, kind: string): string {
  const w = why || (kind === "fi" ? "ucs" : pmaxKinds.has(kind) ? "zoning" : "hba");
  return w === "ucs" ? "are on HBAs no polled UCS domain reports"
    : w === "zoning" ? "are on a fabric whose zoning SANset did not read"
    : "are on HBAs not seen on a polled switch";
}

function normalise(kind: string, v: string): string {
  v = v.trim();
  if (kind === "port" || kind === "host" || kind === "fi" || kind === "arrayport" || kind === "director" || kind === "sds" || kind === "pfpd" || kind === "pfpool") v = v.replace(/\s+/, "/");
  if (kind === "fabric") v = v.toUpperCase();
  if (kind === "array") v = v.replace(/^powermax\s+/i, "");
  return v;
}

/** A link to the component's own page, where it has one. */
function ObjLink({ kind, value }: { kind: string; value: string }) {
  const [a, ...rest] = value.split("/");
  if (kind === "switch") return <Link to={`/fabric/${enc(value)}`}>Open {value}</Link>;
  if (kind === "port" && rest.length) return <Link to={`/fabric/${enc(a)}`}>Open {a}</Link>;
  if (kind === "host" && rest.length) return <Link to={`/hosts/${enc(a)}/${enc(rest.join("/"))}`}>Open {rest.join("/")}</Link>;
  if (pmaxKinds.has(kind) && /^\d{6,}$/.test(a)) return <ArrayLink name={a} tab={kind === "array" ? undefined : "ports"} />;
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
  if (!list.length) return <div className="err">No ESXi host named {name}. Check the name, or type it as vcenter/host.</div>;
  return (
    <div className="pn imp-hosts">
      <div className="ph"><h2>Which {name}?</h2><span className="note">{list.length} hosts match</span></div>
      <ul className="fz-rows">{list.map((h) => <li key={h.Ref}><button type="button" className="linkish" onClick={() => onPick(h.Ref)}>{h.Name}</button><span className="note">{h.Where}</span><span /></li>)}</ul>
    </div>
  );
}

function title(kind: string, value: string): string {
  switch (kind) {
    case "fabric": return `If fabric ${value} goes down`;
    case "fi": return `If FI ${value} reboots`;
    case "port": return `If port ${value} goes down`;
    case "host": return `If host ${value.split("/").pop()} goes down`;
    case "array": return `If PowerMax ${value} goes down`;
    case "arrayport": return `If array port ${value} goes down`;
    case "director": return `If director ${value} reboots`;
    case "sds": return `If SDS ${value} goes down`;
    case "pfpd": return `If one SDS of protection domain ${value} goes down`;
    case "pfpool": return `If one SDS of pool ${value} goes down`;
    case "pfgateway": return `If PowerFlex gateway or MDM ${value} goes down`;
    default: return `If ${value} goes down`;
  }
}

function VMs({ rows, total, unit, offset, limit, onPage }: { rows: ImpactVM[]; total: number; unit: string; offset: number; limit: number; onPage: (o: number) => void }) {
  if (total === 0) return <div className="pb muted">None.</div>;
  return (
    <>
      <table>
        <thead><tr><th>VM</th><th>Cluster</th><th>Host</th><th className="n">{unit}</th></tr></thead>
        <tbody className="fadein" key={offset}>
          {rows.map((v) => (
            <tr key={v.VC + v.Name}>
              <td><Link to={`/vms/${enc(v.VC)}/${enc(v.Name)}`}>{v.Name}</Link> <span className="note">{v.VC}</span></td>
              <td>{v.Cluster || <span className="muted">none</span>}</td>
              <td><Link to={`/hosts/${enc(v.VC)}/${enc(v.Host)}`}>{v.Host}</Link></td>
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

/** What the answer does not count (transit lanes, unjudged lanes, zoning-only lanes): one short line, the full why folded. */
function Caveats({ d, kind }: { d: Impact; kind: string }) {
  const t = d.Transit ?? null;
  const parts = [
    t && `transit switch: ${num(t.Crossing)} host HBAs may cross it uncounted`,
    d.Unknown > 0 && `${num(d.Unknown)} lanes not judged`,
    (d.ByZoning ?? 0) > 0 && `${num(d.ByZoning ?? 0)} PowerMax lanes judged by zoning alone`,
  ].filter(Boolean) as string[];
  if (!parts.length) return null;
  const line = parts.join(" · ");
  return (
    <details className="imp-cav">
      <summary title="What this answer does not count, and why">Not counted: {line}</summary>
      <ul>
        {t && <li>{t.Note}</li>}
        {d.Unknown > 0 && <li>{num(d.Unknown)} lanes {unknownWhy(d.UnknownWhy, kind)} and are not judged.</li>}
        {d.ByZoningNote && <li>{d.ByZoningNote}</li>}
      </ul>
    </details>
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

// ImpactPage answers "what breaks if I take this down": a verdict first, the lists folded below.
export function ImpactPage() {
  const [sp, setSp] = useSearchParams();
  const kind = sp.get("kind") ?? "";
  const value = sp.get("value") ?? "";
  const cluster = sp.get("cluster") ?? "";
  const [aOff, setAOff] = useState(0);
  const [rOff, setROff] = useState(0);
  const [allCl, setAllCl] = useState(false);
  const present = usePresent();
  const shown = kinds.filter(([k]) => has(present, kindNeeds[k]));
  const [draftPick, setDraftKind] = useState(kind || "switch");
  // The picked type, or the first one the site has (no switches: no "Switch" button to start on).
  const draftKind = shown.some(([k]) => k === draftPick) ? draftPick : (shown[0]?.[0] ?? draftPick);
  const [draft, setDraft] = useState(value);
  const fab = useQuery({ queryKey: ["fabric"], queryFn: ({ signal }) => api<FabricOverview>("/api/fabric", signal), staleTime: 300_000 });
  // PowerMax serials for the array kinds: a real example and a pick list instead of a made-up serial.
  const arrs = useQuery({ queryKey: ["arrays"], queryFn: ({ signal }) => api<ArraysResp>("/api/arrays", signal), staleTime: 300_000, enabled: pmaxKinds.has(draftKind) });
  const pmax = (arrs.data?.Arrays ?? []).filter((a) => a.Platform === "powermax").map((a) => a.Name);
  const go = () => {
    setAOff(0);
    setROff(0);
    setSp(new URLSearchParams({ kind: draftKind, value: normalise(draftKind, draft) }));
  };
  const q = useQuery({
    queryKey: ["impact", kind, value, cluster, aOff, rOff],
    queryFn: ({ signal }) => api<Impact>(`/api/impact${qs({ kind, value, cluster, access_offset: aOff, redundancy_offset: rOff, limit: 15 })}`, signal),
    enabled: kind !== "" && value !== "" && !(kind === "host" && !value.includes("/")),
    placeholderData: keepPreviousData,
  });
  const pickCluster = (c: string) => {
    setAOff(0);
    setROff(0);
    const n = new URLSearchParams(sp);
    if (c) n.set("cluster", c);
    else n.delete("cluster");
    setSp(n);
  };
  const suggest: Record<string, string[]> = {
    switch: (fab.data?.Switches ?? []).map((s) => s.Name),
    fi: (fab.data?.FIs ?? []).map((f) => `${f.Domain}/${f.Side}`),
    fabric: ["A", "B"],
    array: pmax,
    director: pmax.map((a) => `${a}/`),
    arrayport: pmax.map((a) => `${a}/`),
  };
  const hint = pmax.length && pmaxKinds.has(draftKind) ? (placeholder[draftKind] ?? "").replaceAll("000120000001", pmax[0]) : placeholder[draftKind] ?? "";
  const pick = (k: string) => { setDraftKind(k); if (k !== kind) setDraft(""); };
  const mainKinds = shown.filter(([k]) => !pfKinds.has(k));
  const pfShown = shown.filter(([k]) => pfKinds.has(k));
  const picker = (
    <form className="pn fz-pick" aria-label="Pick a component" onSubmit={(e) => { e.preventDefault(); if (draft.trim()) go(); }}>
      <div className="seg" role="group" aria-label="Component type">
        {mainKinds.map(([k, l]) => (
          <button key={k} type="button" aria-pressed={draftKind === k} title={kindTip[k]} onClick={() => pick(k)}>{l}</button>
        ))}
      </div>
      {pfShown.length > 0 && (
        <Select size="sm" label="PowerFlex component" className={pfKinds.has(draftKind) ? "imp-pf on" : "imp-pf"} value={pfKinds.has(draftKind) ? draftKind : ""}
          onChange={(v) => { if (v) pick(v); }} options={[{ value: "", label: "PowerFlex…" }, ...pfShown.map(([k, l]) => ({ value: k, label: `PowerFlex ${l}` }))]} />
      )}
      <input className="inp" aria-label="Component" value={draft} list={suggest[draftKind]?.length ? `imp-${draftKind}` : undefined}
        onChange={(e) => setDraft(e.target.value)} placeholder={hint} />
      {suggest[draftKind] && <datalist id={`imp-${draftKind}`}>{suggest[draftKind].map((x) => <option key={x} value={x} />)}</datalist>}
      <button type="submit" className="btn sm primary" disabled={!draft.trim()}>Check</button>
    </form>
  );
  if (!kind || !value) {
    // Starting state: every switch one click away, per fabric, with whole-fabric and weak-FI picks.
    const weakFIs = (fab.data?.FIs ?? []).filter((f) => f.UplinksUp < f.Uplinks).slice(0, 6);
    const sws = fab.data?.Switches ?? [];
    const fis = fab.data?.FIs ?? [];
    const domains = [...new Set(fis.map((f) => f.Domain))].sort((a, b) => a.localeCompare(b, undefined, { numeric: true }));
    return (
      <div className="fz">
        <div className="fz-head"><div><h1>Maintenance impact</h1><Purpose /></div></div>
        {picker}
        {fab.isPending && <div className="skel skel-pn" style={{ height: 180 }} aria-hidden="true" />}
        {sws.length > 0 && (
          <div className="fz-start">
            {["A", "B"].map((side) => {
              const list = sws.filter((x) => x.Fabric === side);
              if (!list.length) return null;
              return (
                <section key={side} className={`pn fz-start-col ${side === "B" ? "fb" : "fa"}`} aria-label={`Fabric ${side}`}>
                  <div className="ph">
                    <h2>Fabric {side}<span className="count">{list.length} switch{list.length === 1 ? "" : "es"}</span></h2>
                    <Link className="btn xs" to={`/impact?kind=fabric&value=${side}`}>Whole fabric</Link>
                  </div>
                  <ul className="fz-rows">
                    {list.map((x) => (
                      <li key={x.Name}>
                        <Link to={`/impact?kind=switch&value=${enc(x.Name)}`}>{x.Name}</Link>
                        <span className="note">{num(x.HostHBAs)} ESXi HBAs</span>
                        {x.PortsUp < x.Ports ? <span className="warn">{num(x.Ports - x.PortsUp)} ports down</span> : <span />}
                      </li>
                    ))}
                  </ul>
                </section>
              );
            })}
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
  const head = <div className="fz-head"><div><h1>Maintenance impact<small>{title(kind, value)}</small></h1><Purpose /></div></div>;
  if (kind === "host" && !value.includes("/")) {
    const onPick = (ref: string) => { setDraft(ref); setSp(new URLSearchParams({ kind, value: ref }), { replace: true }); };
    return <div className="fz">{head}{picker}<HostResolve name={value} onPick={onPick} /></div>;
  }
  if (q.isPending) return <div className="fz">{head}{picker}<Loading what={`impact of ${value}`} /></div>;
  if (q.isError) {
    const e = q.error;
    const named = e instanceof ApiError && (e.status === 404 || e.status === 400);
    return <div className="fz">{head}{picker}{named ? <div className="err">{e.message}. Check the name.</div> : <Failed error={e} />}</div>;
  }
  const d = q.data;
  if (pfKinds.has(kind) && d.PowerFlex) return <div className="fz">{head}{picker}<PFView d={d} pf={d.PowerFlex} cluster={cluster} setAOff={setAOff} setROff={setROff} /></div>;
  const safe = d.LoseAccessCount === 0;
  const clusters = d.Clusters ?? [];
  const hit = clusters.filter((c) => c.LoseAccess > 0);
  const shownCl = allCl ? clusters : clusters.slice(0, 8);
  const losers = d.LoseAccess ?? [];
  // Every losing VM's host (server-side, all pages); older answers: the page shown.
  const pageHosts = [...new Set(losers.map((v) => v.Host))];
  const nHosts = d.LoseAccessHosts ?? pageHosts.length;
  const hostNames = d.LoseAccessHosts != null ? d.LoseAccessHostNames ?? [] : pageHosts;
  const none = safe && d.LoseRedundancyCount === 0;
  const portish = kind === "port" || pmaxKinds.has(kind);
  // A switch or ISL port that carries transit traffic: lanes passing through are not counted, so never "safe".
  const transit = d.Transit ?? null;
  // A host with VMs is routine maintenance (move them off first), not an outage: amber, as Check a change says.
  const isHost = kind === "host";
  const tone = !safe ? (isHost ? "warn" : "crit") : transit || (none && portish) ? "unk" : "ok";
  const verdict = !safe && isHost ? `Move ${num(d.LoseAccessCount)} VM${d.LoseAccessCount === 1 ? "" : "s"} off first: they stop with the host`
    : !safe ? `Not safe: ${num(d.LoseAccessCount)} VM${d.LoseAccessCount === 1 ? "" : "s"} lose all paths`
    : transit ? (none ? "Check first: transit switch, lanes crossing it are not counted" : "Check first: every counted VM keeps a path, transit lanes are not counted")
    : none ? (kind === "array" ? "No ESXi host uses this array" : portish ? "No ESXi host uses this port" : "Safe: no VM uses it")
    : "Safe: every VM keeps a path";
  const why = !safe && kind === "host"
    ? `They run on this host${hit.length ? ` (${hit.map((c) => c.Cluster || "no cluster").join(", ")})` : ""}. Put it in maintenance mode so vMotion moves them; RDM VMs need a host that sees the same LUNs.`
    : !safe
    ? `${nHosts ? `On ${nHosts > 3 || hostNames.length === 0 ? `${num(nHosts)} hosts` : hostNames.join(", ")}` : ""}${hit.length ? ` in ${hit.length > 2 ? `${hit.length} clusters` : hit.map((c) => c.Cluster || "no cluster").join(", ")}` : ""}. Fix them first; everything else keeps a path.`
    : none && transit ? "No host HBA or array port logs in to it."
    : none ? (portish ? "No VM lane uses it: no ESXi HBA on it, and none zoned to it." : "No VM has a path through it.")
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
          <Caveats d={d} kind={kind} />
        </div>
      </section>
      {!none && (
        <div className="st-kpis">
          <div className={`kpi${d.LoseAccessCount && !isHost ? " crit" : ""}`}><b>{num(d.LoseAccessCount)}</b><div><span>{isHost ? "VMs to move off" : "VMs lose all paths"}</span></div></div>
          {!isHost && <div className={`kpi${nHosts ? " crit" : ""}`}><b>{num(nHosts)}</b><div><span>hosts affected</span></div></div>}
          <div className="kpi"><b>{num(d.LoseRedundancyCount)}</b><div><span>VMs on fewer paths</span></div></div>
          <div className="kpi"><b>{num(clusters.length)}</b><div><span>clusters touched</span></div></div>
        </div>
      )}
      {!safe && (
        <Fold title={`${isHost ? "VMs to move off" : "VMs that lose all paths"}${cluster ? ` in ${cluster}` : ""}`} note={num(d.LoseAccessTotal)} open>
          <VMs rows={losers} total={d.LoseAccessTotal} unit={isHost ? "LUNs" : "LUNs lost"} offset={d.AccessOffset} limit={d.Limit} onPage={setAOff} />
        </Fold>
      )}
      {clusters.length > 1 && (
        <Fold title="By cluster" note={cluster ? <>showing {cluster} · <button type="button" className="more" onClick={(e) => { e.preventDefault(); pickCluster(""); }}>all clusters</button></> : `${num(clusters.length)}, worst first`} open={!!cluster}>
          <table>
            <thead><tr><th>Cluster</th><th className="n">Lose all paths</th><th className="n">Fewer paths</th></tr></thead>
            <tbody>
              {shownCl.map((c) => (
                <tr key={c.Cluster} aria-selected={c.Cluster === cluster} className={c.LoseAccess ? "hot" : undefined}>
                  <td><button type="button" className="linkish" onClick={() => pickCluster(c.Cluster)}>{c.Cluster || "no cluster"}</button></td>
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
        <Fold title={`VMs on fewer paths${cluster ? ` in ${cluster}` : ""}`} note={`${num(d.LoseRedundancyTotal)}, keep working`} open={safe}>
          <VMs rows={d.LoseRedundancy ?? []} total={d.LoseRedundancyTotal} unit="LUNs on fewer paths" offset={d.RedundancyOffset} limit={d.Limit} onPage={setROff} />
        </Fold>
      )}
      {!none && (
        <Fold title="Before you start">
          <ol className="fz-steps">
            {!safe && kind !== "host" && <li>Fix the {num(d.LoseAccessCount)} VMs above (logged-out HBA, missing zone or masking), then check again.</li>}
            {kind !== "host" && <li>Make sure the other side is clean: no CRC or slow-drain ports on <Link to="/fabric">Fabrics</Link>.</li>}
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
  // Survivable is not safe (one copy left, a rebuild runs): amber, as Check a change says "check".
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
        <div className="kpi"><b>{num(pf.SDCCount)}</b><div><span>SDC hosts</span></div></div>
        <div className={`kpi${d.LoseAccessCount ? " crit" : ""}`}><b>{num(pf.VMs)}</b><div><span>VMs on them</span></div></div>
        <div className="kpi"><b>{num(pf.PVCount)}</b><div><span>OpenShift PVs</span></div></div>
      </div>
      {(pf.Domains ?? []).length > 0 && (
        <Fold title="Protection domains" note={num((pf.Domains ?? []).length)} open>
          <table>
            <thead><tr><th>System / domain</th><th>SDS down</th><th className="n">SDSs</th><th className="n">Fault sets</th><th>Pools</th><th>Health read</th></tr></thead>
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
