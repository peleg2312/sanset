import { arrayPortHref } from "../data/objects";
import "./fabric.css";
import "./zones.css";
import { useEffect, useMemo } from "react";
import { Link } from "react-router-dom";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { createColumnHelper } from "@tanstack/react-table";
import { objLink } from "../api";
import { api, arrayLabel, arrayLink, enc, fmtDateTime, num, qs, type DevLogin, type ZoneDetail, type ZoneMember, type ZoneRow, type ZonesResp, type ZonesSummary } from "../api";
import { href } from "../base";
import { PagedTable } from "../components/PagedTable";
import { ListFilters } from "../components/ListFilters";
import { Chips } from "../components/Chips";
import { Select } from "../components/Select";
import { useUrlState } from "../components/urlState";
import { Purpose } from "../components/Purpose";
import { Answer, type Tone } from "../components/Answer";
import { Term } from "../components/Term";
import { StaleNote } from "../components/Stale";
import { ExportCSV } from "../components/ExportCSV";
import { Failed, Loading } from "../components/Status";

/** Zone flags: short label and what it means (Cisco zoning best practice). */
export const zoneFlags: [string, string, string, "crit" | "warn" | "info"][] = [
  ["member_offline", "Member offline", "A member logs in to no polled switch: a replaced HBA or array port, or a device that is down", "warn"],
  ["no_target", "No array port", "Only host HBAs in the zone: it carries no storage I/O", "warn"],
  ["no_initiator", "No host", "No known host HBA in the zone", "info"],
  ["single_member", "One member", "A zone with one member does nothing", "warn"],
  ["multi_initiator", "Several hosts", "More than one initiator: Cisco advises one initiator per zone, or smart zoning", "info"],
  ["unresolved", "Not resolved", "A member given by device-alias, FCID or interface that matches no login and no alias", "warn"],
  ["no_role", "Member with no role", "Smart zoning is on: a member given no role (init or target) acts as both, so the hosts in the zone are zoned to each other", "warn"],
  ["wrong_role", "Wrong role", "Smart zoning: a host HBA tagged target, or an array port tagged init", "warn"],
  ["roles_ignored", "Roles ignored", "Roles are given, but smart zoning is off on the VSAN: every member is zoned to every other", "warn"],
];
const flagInfo = Object.fromEntries(zoneFlags.map(([k, l, t, s]) => [k, { l, t, s }]));

const givenText: Record<string, string> = { pwwn: "pWWN", fwwn: "switch port WWN", fcid: "FCID", interface: "interface", "device-alias": "device-alias" };

const fabTag = (f: string, site: string) => <span className={`tag ${f === "B" ? "lane-b" : "lane-a"}`} title={site ? `Site ${site}, fabric ${f}` : `Fabric ${f}`}>{site ? `${site} ${f}` : f}</span>;

const zoneLink = (z: { Fabric: string; Site: string; VSAN: number; Name: string }, keep: string) =>
  `/zones${qs({ ...Object.fromEntries(new URLSearchParams(keep)), zone: z.Name, zf: z.Site ? `${z.Site}/${z.Fabric}` : z.Fabric, zv: z.VSAN })}`;

function columns(keep: string) {
  const col = createColumnHelper<ZoneRow>();
  return [
    col.accessor("Name", {
      id: "name", header: "Zone", size: 280, cell: (c) => {
        const z = c.row.original;
        return <><a className="mono zn-name" href={href(zoneLink(z, keep))} title={`Open ${z.Name}`}><b>{z.Name}</b></a><span className="sub">{z.Zoneset || "no zoneset name"}{z.Smart === "on" ? " · smart zoning" : ""}{z.FCAliases?.length ? ` · fcalias ${z.FCAliases.slice(0, 2).join(", ")}${z.FCAliases.length > 2 ? ` +${z.FCAliases.length - 2}` : ""}` : ""}</span></>;
      },
    }),
    col.accessor("Fabric", { id: "fabric", header: "Fabric", size: 90, cell: (c) => <>{fabTag(c.row.original.Fabric, c.row.original.Site)}<span className="sub">VSAN {c.row.original.VSAN}</span></> }),
    col.accessor("Members", {
      id: "members", header: "Members", size: 230, meta: { num: true }, cell: (c) => {
        const z = c.row.original;
        return <><b>{num(z.Members + z.Unresolved)}</b><span className="sub">{num(z.Initiators)} host{z.Initiators === 1 ? "" : "s"} · {num(z.Targets)} target{z.Targets === 1 ? "" : "s"}{z.Unresolved ? ` · ${z.Unresolved} not resolved` : ""}</span></>;
      },
    }),
    col.accessor("LoggedIn", {
      id: "loggedin", header: "Logged in", size: 100, meta: { num: true }, cell: (c) => {
        const z = c.row.original;
        return z.LoggedIn < z.Members ? <span className="warn">{num(z.LoggedIn)} of {num(z.Members)}</span> : z.Members ? <>all {num(z.Members)}</> : <span className="muted">–</span>;
      },
    }),
    col.accessor("Flags", {
      id: "flags", header: "Best practice", size: 300, cell: (c) => {
        const f = c.getValue() ?? [];
        return f.length ? <span className="zn-flags">{f.map((k) => <span key={k} className={`tag ${flagInfo[k]?.s ?? "info"}`} title={flagInfo[k]?.t}>{flagInfo[k]?.l ?? k}</span>)}</span> : <span className="muted">fine</span>;
      },
    }),
  ] as never[];
}

/** Plain answer: is zoning in order, and what the SAN team should clean up. */
function ZonesAnswer({ s, filtered, pick }: { s: ZonesSummary; filtered: boolean; pick: (flag: string) => void }) {
  const fl = s.Flags ?? {};
  const bad = ["member_offline", "no_target", "single_member", "unresolved"].filter((k) => (fl[k] ?? 0) > 0);
  const tone: Tone = s.Zones === 0 ? "none" : bad.length || (fl.no_role ?? 0) + (fl.wrong_role ?? 0) + (fl.roles_ignored ?? 0) > 0 ? "warn" : "ok";
  const n = bad.reduce((a, k) => a + (fl[k] ?? 0), 0);
  // Role findings are warnings too: "every zone follows best practice" above 172 "Roles ignored" read wrong.
  const roles = ["no_role", "wrong_role", "roles_ignored"].filter((k) => (fl[k] ?? 0) > 0);
  const words: Record<string, string> = { member_offline: "with a member offline", no_target: "with no array port", single_member: "with one member", unresolved: "with a member not found", no_role: "with a member given no role", wrong_role: "with a wrong role", roles_ignored: "with roles ignored (smart zoning off)" };
  const label = (k: string) => words[k] ?? zoneFlags.find((z) => z[0] === k)?.[1].toLowerCase() ?? k;
  const headline = s.Zones === 0 ? "No active zones read."
    : bad.length ? <>{filtered ? "In this filter, " : ""}{num(n)} zone{n === 1 ? "" : "s"} to clean up: {bad.map((k, i) => <span key={k}>{i ? ", " : ""}<button type="button" className="linkish" onClick={() => pick(k)}>{num(fl[k])} {label(k)}</button></span>)}.</>
    : roles.length ? <>{filtered ? "In this filter, no" : "No"} zone to clean up, but smart zoning roles need a look: {roles.map((k, i) => <span key={k}>{i ? ", " : ""}<button type="button" className="linkish" onClick={() => pick(k)}>{num(fl[k])} {label(k)}</button></span>)}.</>
    : <>{filtered ? "In this filter, every" : "Every"} zone follows best practice.</>;
  return (
    <Answer tone={tone} headline={headline} lines={[
      { label: "What this shows", body: <>A <Term k="zone">zone</Term> is the switch rule that lets one server <Term k="hba">HBA</Term> talk to an array port. No zone, no storage. Fabric A and B each have their own zones.</> },
      ...(bad.length ? [{ label: "What to do", body: <>Usually clutter left after a change. A member offline is usually a replaced HBA or a retired server: ask the SAN network team to remove it, or check the server if it should be up.</> }] : []),
    ]} />
  );
}

export function ZonesPage() {
  const [f, set] = useUrlState({ q: "", array: "", vc: "", fabric: "", vsan: "", flag: "", sort: "", zone: "", zf: "", zv: "" });
  const params = useMemo(() => ({ q: f.q, fabric: f.fabric, vsan: f.vsan, flag: f.flag, sort: f.sort }), [f.q, f.fabric, f.vsan, f.flag, f.sort]);
  const sum = useQuery({ queryKey: ["zones-sum", params], queryFn: ({ signal }) => api<ZonesResp>(`/api/fabric/zones${qs({ ...params, limit: 0 })}`, signal), placeholderData: keepPreviousData });
  const url = useMemo(() => (offset: number, limit: number) => `/api/fabric/zones${qs({ ...params, offset, limit })}`, [params]);
  const keep = useMemo(() => qs(params).replace(/^\?/, ""), [params]);
  const cols = useMemo(() => columns(keep), [keep]);
  const s = sum.data?.Summary;
  const active = !!(f.q || f.fabric || f.vsan || f.flag);
  const clear = () => set({ q: "", fabric: "", vsan: "", flag: "" });
  const sets = s?.Zonesets ?? [];
  const read = sets.map((z) => z.Read).filter(Boolean).sort().pop();
  const fabrics = Object.entries(s?.Fabrics ?? {}).sort(([a], [b]) => a.localeCompare(b));
  const vsans = Object.entries(s?.VSANs ?? {}).sort(([a], [b]) => Number(a) - Number(b));
  if (sum.isError && !sum.data) return <Failed error={sum.error} onRetry={() => sum.refetch()} />;
  return (
    <div className="fz">
      <div className="fz-head">
        <div><h1>Zones<small>{s ? `${num(s.Zones)} active zone${s.Zones === 1 ? "" : "s"} in ${num(sets.length)} zoneset${sets.length === 1 ? "" : "s"}${read ? `, read ${fmtDateTime(read)}` : ""}` : "…"}</small></h1><Purpose /></div>
        <div className="fz-acts"><ExportCSV path={url} total={sum.data?.Total} what="zones" /><Link className="btn sm" to="/devices">End devices</Link></div>
      </div>
      <StaleNote types={["mds"]} />
      {s && <ZonesAnswer s={s} filtered={active} pick={(k) => set({ flag: k })} />}
      {s && sets.length > 0 && (
        <p className="note zn-sets">
          <span>Active <Term k="zoneset">zonesets</Term>:</span>
          {sets.map((z) => <span key={`${z.Site}/${z.Fabric}/${z.VSAN}`} className="zn-set">{fabTag(z.Fabric, z.Site)} <Term k="vsan">VSAN</Term> {z.VSAN} <b className="mono zn-name" title={z.Name}>{z.Name || "–"}</b> <span className="muted">{num(z.Zones)} zones</span></span>)}
          <span className="muted zn-ro">Read-only: SANset never changes zoning.</span>
        </p>
      )}
      {s && s.Zones === 0 ? (
        <section className="pn cg-empty"><p>No active zones. SANset reads <span className="mono">show zoneset active</span> hourly from each MDS switch; check the switches on the Sources page.</p></section>
      ) : (
        <>
          <section className="pn">
            <ListFilters f={f} set={set} clear={["fabric", "vsan", "flag"]} placeholder="Zone, WWPN, alias or host">
              {fabrics.length > 0 && <Chips label="Fabric" value={f.fabric} onChange={(v) => set({ fabric: v })} options={fabrics.map(([k, n]) => ({ value: k, label: `Fabric ${k.replace("/", " ")}`, count: n }))} />}
              {(vsans.length > 1 || f.vsan) && <Select size="sm" label="VSAN" prefix="VSAN" value={f.vsan} onChange={(v) => set({ vsan: v })} options={[{ value: "", label: "All" }, ...vsans.map(([k, n]) => ({ value: k, label: k, count: n }))]} />}
            </ListFilters>
            <div className="ss-bar zn-flagbar">
              <span className="note">Best practice:</span>
              <Chips label="Flag" multi value={f.flag} onChange={(v) => set({ flag: v })} options={zoneFlags.map(([k, l]) => ({ value: k, label: l, count: s?.Flags[k] ?? 0 }))} />
            </div>
          </section>
          <section className="pn pb st-1l">
            <PagedTable<ZoneRow>
              queryKey={["zones", params]}
              url={url}
              columns={cols}
              sort={f.sort || "-flags"}
              onSort={(v) => set({ sort: v === "-flags" ? "" : v })}
              sortable={{ name: "name", fabric: "fabric", members: "-members", loggedin: "loggedin", flags: "-flags" }}
              label="zones"
              note="Problems first. Open a zone to see its members."
              onClear={active ? clear : undefined}
              rowHeight={50}
              fit
              uniform
            />
          </section>
        </>
      )}
      {f.zone && f.zf && <ZonePanel fabric={f.zf} vsan={f.zv} zone={f.zone} onClose={() => set({ zone: "", zf: "", zv: "" })} keep={keep} />}
    </div>
  );
}

function where(ls: DevLogin[] | null) {
  if (!ls?.length) return <span className="warn">not logged in</span>;
  return <>{ls.map((l, i) => <span key={i} className="zn-at">{i ? ", " : ""}<Link className="mono" to={`/fabric/${enc(l.Switch)}?port=${enc(l.Port)}`}>{l.Switch} {l.Port}</Link>{l.Speed && <span className="muted"> {l.Speed}</span>}</span>)}</>;
}

/** What a member is, with a link to its host or array page. */
export function WhatCell({ m }: { m: { Kind: string; VC?: string; Host?: string; HBA?: string; Array?: string; ArrayPort?: string; Platform?: string; FI?: string; Text: string } }) {
  if (m.Host && m.VC) return <><Link to={`/hosts/${enc(m.VC)}/${enc(m.Host)}`}>{m.Host}</Link><span className="sub">ESXi host, {m.VC}{m.HBA ? ` · ${m.HBA}` : ""}{m.FI ? ` · FI ${m.FI}` : ""}</span></>;
  if (m.Kind === "storage" && m.Array) return <><Link to={arrayLink(m.Array, m.Platform)}>{m.Platform === "ontap" ? m.Array : arrayLabel(m.Array)}</Link> <Link className="mono" to={arrayPortHref(m.Array, m.ArrayPort ?? "", m.Platform)}>{m.ArrayPort}</Link><span className="sub">{m.Platform === "ontap" ? "NetApp FC LIF" : "PowerMax front-end port"}</span></>;
  if (m.Kind === "fi") return <>{m.Text}<span className="sub">UCS fabric interconnect</span></>;
  if (m.Kind === "host") return <>{m.Text}<span className="sub">initiator</span></>;
  return <span className="muted">{m.Text}</span>;
}

function ZonePanel({ fabric, vsan, zone, onClose, keep }: { fabric: string; vsan: string; zone: string; onClose: () => void; keep: string }) {
  const q = useQuery({ queryKey: ["zone", fabric, vsan, zone], queryFn: ({ signal }) => api<ZoneDetail>(`/api/fabric/zones/detail${qs({ fabric, vsan, zone })}`, signal) });
  useEffect(() => {
    const k = (e: KeyboardEvent) => { if (e.key === "Escape") onClose(); };
    window.addEventListener("keydown", k);
    return () => window.removeEventListener("keydown", k);
  }, [onClose]);
  const d = q.data;
  return (
    <>
      <div className="zn-scrim" onClick={onClose} aria-hidden="true" />
      <aside className="zn-panel" role="dialog" aria-label={`Zone ${zone}`}>
        <div className="zn-ph">
          <div>
            <h2 className="mono">{zone}</h2>
            <span className="note">{d ? <>{fabTag(d.Fabric, d.Site)} VSAN {d.VSAN} · zoneset <span className="mono">{d.Zoneset || "–"}</span></> : `Fabric ${fabric}, VSAN ${vsan}`}</span>
          </div>
          <span style={{ display: "flex", gap: 8 }}>
            <Link className="btn sm" to={objLink("mds-zone", { fabric: d?.Fabric ?? fabric, fsite: d?.Site, vsan, name: zone })} title="Open the zone as a page of its own">Open page</Link>
            <button type="button" className="btn sm" onClick={onClose} aria-label="Close">Close</button>
          </span>
        </div>
        {q.isPending ? <Loading what="zone" /> : q.isError ? <Failed error={q.error} onRetry={() => q.refetch()} /> : d && (
          <div className="zn-body">
            <div className="fz-facts">
              <div><small>Members</small><b>{num(d.List.length)}</b></div>
              <div><small>Hosts</small><b>{num(d.Initiators)}</b></div>
              <div title="Array ports and other members that are not host HBAs"><small>Targets</small><b>{num(d.Targets)}</b></div>
              <div><small>Logged in</small><b className={d.LoggedIn < d.Members ? "warn" : undefined}>{num(d.LoggedIn)} of {num(d.Members)}</b></div>
              <div title="Smart zoning on this VSAN (show zone status, or the switch's running-config copy)"><small>Smart zoning</small><b>{d.Smart === "on" ? "on" : d.Smart === "off" ? "off" : "not read"}</b></div>
            </div>
            {d.Flags.length > 0 ? (
              <ul className="zn-why">{d.Flags.map((k) => <li key={k}><span className={`tag ${flagInfo[k]?.s ?? "info"}`}>{flagInfo[k]?.l ?? k}</span> {flagInfo[k]?.t}</li>)}</ul>
            ) : <p className="note">Follows best practice: one host, at least one array port, every member logged in.</p>}
            <div className="zn-mwrap">
              <table className="fixed zn-mt">
                <colgroup><col style={{ width: "34%" }} /><col style={{ width: "36%" }} /><col style={{ width: "30%" }} /></colgroup>
                <thead><tr><th>Member</th><th>What it is</th><th>Logged in on</th></tr></thead>
                <tbody>
                  {d.List.map((m: ZoneMember, i) => (
                    <tr key={`${m.WWPN}|${m.GivenAs}|${i}`}>
                      <td>
                        {m.WWPN ? <span className="mono">{m.WWPN}</span> : <span className="warn">not resolved</span>}
                        <span className="sub">{m.FCAlias ? <>fcalias <span className="mono">{m.FCAlias}</span></> : m.Given === "pwwn" ? (m.Alias ? <>alias <span className="mono">{m.Alias}</span></> : "by pWWN") : <>by {givenText[m.Given] ?? m.Given} <span className="mono">{m.Given === "device-alias" ? m.GivenAs : m.GivenAs.replace(/ swwn .*/, "")}</span>{m.Given !== "device-alias" && m.Alias ? <>, alias <span className="mono">{m.Alias}</span></> : null}</>}</span>
                      </td>
                      <td><WhatCell m={m} />{m.Role ? <span className={`sub${(m.Role === "target" && m.Initiator && m.Kind !== "storage") || (m.Role === "init" && m.Kind === "storage") ? " warn" : ""}`}>role {m.Role}</span> : d.Smart === "on" && m.WWPN ? <span className="sub warn">no role: acts as both</span> : null}{m.WWPN && m.Zones > 1 && <span className="sub">in {num(m.Zones)} zones</span>}</td>
                      <td>{m.WWPN ? where(m.Logins) : <span className="muted">–</span>}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            {!d.RefsKnown && <p className="note">This topology was built before SANset kept how members were given: every member shows as a pWWN.</p>}
            {d.SharedTotal > 0 && (
              <div className="zn-shared">
                <h2>Zones sharing these members<span className="count">{num(d.SharedTotal)}</span></h2>
                <ul className="fz-rows">
                  {d.Shared.map((z) => (
                    <li key={`${z.Site}/${z.Fabric}/${z.VSAN}/${z.Name}`}>
                      <Link className="mono" to={zoneLink(z, keep)}>{z.Name}</Link>
                      <span className="note">{fabTag(z.Fabric, z.Site)} VSAN {z.VSAN}</span>
                      <b title={`${z.Shared} of its ${z.Members} members are in this zone too`}>{num(z.Shared)} of {num(z.Members)}</b>
                    </li>
                  ))}
                </ul>
                {d.SharedTotal > d.Shared.length && <p className="note">The {num(d.Shared.length)} sharing the most; {num(d.SharedTotal - d.Shared.length)} more.</p>}
              </div>
            )}
          </div>
        )}
      </aside>
    </>
  );
}
