import { hostQ } from "../queries";
import { useState } from "react";
import { Link, useParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, arrayLabel, arrayLink, enc, issueText, num, type CongestionResp, type HBAHop, type HostArray, type OpticsResp, portLink } from "../api";
import { Failed } from "../components/Status";
import { HealthBadge } from "../components/HealthBadge";
import "./vm.css";
import { LogEvents } from "../components/LogEvents";
import { PathChanges } from "../components/ChangeList";
import { StaleNote } from "../components/Stale";
import { Purpose } from "../components/Purpose";
import { TeamNotes, notesQuery } from "../components/TeamNotes";
import { ObjectNotes } from "../components/Memory";

const HOST_PURPOSE = "One ESXi host: its HBAs, both fabrics, its VMs, and if it is safe to reboot.";

type HBAState = { hop: HBAHop; ok: boolean; why: string; short: string };

function hbaState(hop: HBAHop): HBAState {
  if (!hop.Switch) return { hop, ok: false, why: "Not logged in to any polled switch", short: "Not logged in" };
  if (hop.Zones === 0) return { hop, ok: false, why: "Logged in, but in no active zone", short: "In no zone" };
  return { hop, ok: true, why: "Yes", short: "Yes" };
}

type PortHealth = { text: string; tone: "crit" | "warn" | ""; title: string };

/**
 * One line for the MDS port an HBA logs in on: the switch's port state, then the optic's Rx
 * and congestion when either is off. Optics and congestion lists hold only ports with a finding,
 * so no match means fine (once the lists are in).
 */
function portHealth(h: HBAHop, optics?: OpticsResp, cong?: CongestionResp): PortHealth {
  const st = (h.PortState ?? "").toLowerCase();
  const parts: PortHealth[] = [];
  if (st && st !== "up" && st !== "trunking") parts.push({ text: `port ${st}`, tone: "crit", title: `The switch reports the port ${st}` });
  const o = optics?.Ports.find((p) => p.Switch === h.Switch && p.Port === h.Port);
  if (o && o.State !== "ok") parts.push({ text: `Rx ${o.State}${o.RxDBm ? ` ${o.RxDBm.toFixed(1)} dBm` : ""}`, tone: o.State === "bad" ? "crit" : "warn", title: o.Text });
  const c = cong?.Ports.find((p) => p.Switch === h.Switch && p.Port === h.Port);
  if (c) parts.push({ text: c.Role === "culprit" ? "slow drain" : c.Role === "victim" ? "congested" : "congestion spreading", tone: c.Role === "culprit" ? "crit" : "warn", title: c.Text });
  if (!parts.length) {
    // "32 Gbps" -> "32G": the cell stays one short line; the title says what was checked.
    const ok = [st, (h.PortSpeed ?? "").replace(/\s*Gbps$/i, "G")].filter(Boolean).join(" · ");
    const checked = [optics ? "optic Rx within range" : "", cong ? "no congestion" : ""].filter(Boolean).join(", ");
    return { text: ok, tone: "", title: `Port ${st || "state not known"}${checked ? `; ${checked}` : ""} (last fabric poll)` };
  }
  return { text: parts.map((x) => x.text).join(" · "), tone: parts.some((x) => x.tone === "crit") ? "crit" : "warn", title: parts.map((x) => x.title).join("\n") };
}

/** "PMAX …0412", "NetApp na-cl01", "PowerFlex pf-03". */
function arrayName(a: HostArray): string {
  return a.Platform === "powermax" ? arrayLabel(a.Name) : a.Platform === "netapp" ? `NetApp ${a.Name}` : `PowerFlex ${a.Name}`;
}

/** "Cisco VIC 1440 · nfnic 5.0.0.43 · fw 5.2(3c)", or "" when the export gives none. */
function hbaText(h: HBAHop): string {
  return [h.Model, h.Driver, h.Firmware ? `fw ${h.Firmware}` : ""].filter(Boolean).join(" · ");
}

export function HostPage() {
  const { vc = "", name = "" } = useParams();
  const [allVMs, setAllVMs] = useState(false);
  const q = useQuery(hostQ(vc, name));
  // The fabric's optic and congestion findings, once per page (the same cache as the Optics and Congestion pages);
  // each HBA's switch port is matched to them here.
  const onSwitch = !!q.data?.Fabric?.some((f) => f.Switch);
  const oq = useQuery({ queryKey: ["optics"], queryFn: ({ signal }) => api<OpticsResp>("/api/fabric/optics", signal), enabled: onSwitch, staleTime: 60_000 });
  const cq = useQuery({ queryKey: ["congestion"], queryFn: ({ signal }) => api<CongestionResp>("/api/fabric/congestion", signal), enabled: onSwitch, staleTime: 60_000 });
  if (q.isPending) return <HostSkeleton name={name} />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  // A logged-out HBA has no switch to tell its fabric; its UCS fabric interconnect side does.
  const hops = (d.WWPNs ?? [])
    .map((w) => (d.Fabric ?? []).find((f) => f.WWPN === w) ?? ({ WWPN: w, Fabric: "", Switch: "", Port: "", Zones: 0, UCSDomain: "", FISide: "", Profile: "" } as HBAHop))
    .map((h) => (h.Fabric ? h : { ...h, Fabric: h.FISide }));
  const states = hops.map(hbaState);
  const working = states.filter((s) => s.ok);
  const fabrics = new Set(working.map((s) => s.hop.Fabric).filter(Boolean));
  const knownFabric = hops.some((h) => h.Switch);
  const blind = d.UsedLUNs - d.SeenLUNs;
  const broken = states.filter((s) => !s.ok);
  const ready = knownFabric && fabrics.size >= 2 && blind === 0 && working.length >= 2;
  const lost = ["A", "B"].filter((f) => !fabrics.has(f));
  const vms = d.VMList ?? [];
  const arrays = d.Arrays ?? [];
  const byDs = new Map<string, string[]>();
  for (const v of vms) byDs.set(v.Datastore || "no datastore", [...(byDs.get(v.Datastore || "no datastore") ?? []), v.Name]);
  const rdmVMs = vms.filter((v) => v.RDMs > 0);
  // VMs a fabric fault stops: those with a disk on FC. VMs on PowerFlex only go over IP (SDC).
  const fcN = vms.filter((v) => v.FC !== false).length;
  const fcVMs = fcN === vms.length ? `${num(vms.length)} VMs` : `${num(fcN)} of its ${num(vms.length)} VMs (the rest are on PowerFlex over IP)`;
  const profile = hops.find((h) => h.Profile)?.Profile;
  // Fabric issues already show in the banner and the paths table.
  const issues = (d.Issues ?? []).filter((i) => !["single_fabric", "hba_not_logged_in", "hba_not_zoned"].includes(i.Kind));

  let headline = "";
  let text = "";
  if (!knownFabric) {
    headline = "Fabric state unknown";
    text = "No HBA logs in to a switch SANset reads. Check both fabrics are polled.";
  } else if (fabrics.size < 2) {
    headline = `Storage runs on fabric ${[...fabrics].join("") || "none"} only`;
    text = `${broken.map((s) => `HBA …${s.hop.WWPN.slice(-8)}: ${s.why.toLowerCase()}`).join("; ")}. ${fabrics.size ? `One more fault on fabric ${[...fabrics].join("")} stops ${fcVMs}.` : `No working path: ${fcVMs} have no storage.`} Fix fabric ${lost.join(" and ")} before maintenance.`;
  } else if (blind > 0) {
    headline = `The host does not see ${num(blind)} LUN${blind > 1 ? "s" : ""} its VMs use`;
    text = "Those VMs reach their disks only through another host, or not at all. Check array masking first.";
  } else if (broken.length) {
    headline = `${broken.length} HBA${broken.length > 1 ? "s" : ""} down, both fabrics still up`;
    text = "Storage survives a single failure, but redundancy is reduced. Fix it when you can.";
  }

  return (
    <>
      <div className="pagehead hst">
        <div>
          <div className="ttl">
            <h1>{d.Name}</h1>
            <span className={`status ${ready ? "ok" : fabrics.size < 2 || blind ? "" : "warn"}`}>{ready ? "Ready for maintenance" : "Not ready for maintenance"}</span>
          </div>
          <div className="ents">
            <Link className="ent" to={`/vms?view=hosts&vc=${enc(d.VC)}&cluster=${enc(d.Cluster)}`}><small>Cluster</small><b>{d.Cluster}</b></Link>
            <Link className="ent" to={`/vms?view=hosts&vc=${enc(vc)}`}><small>vCenter</small><b>{d.VC}</b></Link>
            {d.FI && <span className="ent static"><small>UCS</small><b>{d.FI}</b></span>}
            {profile && <span className="ent static"><small title="UCS service profile">Profile</small><b>{profile}</b></span>}
            <HealthBadge kind="host" name={`${d.VC}/${d.Name}`} />
          </div>
          <Purpose text={HOST_PURPOSE} />
        </div>
        <div className="hst-acts">
          <Link className="btn xs" to={`/impact?kind=host&value=${enc(`${d.VC}/${d.Name}`)}`} title="What loses its path if this host goes down">Reboot impact</Link>
          {broken[0]?.hop.Switch && <Link className="btn xs" to={portLink(broken[0].hop.Switch, broken[0].hop.Port)}>Open {broken[0].hop.Switch}</Link>}
          {d.URL && <a className="btn xs" href={d.URL} rel="noreferrer">Open in vCenter</a>}
        </div>
      </div>

      <StaleNote types={["mds"]} switches={hops.map((h) => h.Switch).filter(Boolean)} />
      <div className="vstats" aria-label="At a glance">
        <a className={`vstat${broken.length ? " crit" : ""}`} href="#h-hba">
          <small>HBAs</small>
          <b>{working.length} of {hops.length} up</b>
          <span>{broken.length ? `${broken.length} ${broken.every((b) => b.short === broken[0].short) ? broken[0].short.toLowerCase() : "down"}` : hops.length ? "logged in and zoned" : "none in inventory"}</span>
        </a>
        <a className={`vstat${knownFabric && fabrics.size < 2 ? " crit" : ""}`} href="#h-hba">
          <small>Fabrics</small>
          <b>{!knownFabric ? "Unknown" : fabrics.size ? [...fabrics].sort().join(" + ") : "None"}{knownFabric && fabrics.size === 1 ? " only" : ""}</b>
          <span>{!knownFabric ? "no HBA on a polled switch" : lost.length ? `fabric ${lost.join(" and ")} down` : "redundant"}</span>
        </a>
        <div className={`vstat${blind > 0 ? " crit" : ""}`}>
          <small>LUNs</small>
          <b>{num(d.LUNs)}</b>
          <span>{blind > 0 ? `${num(blind)} of ${num(d.UsedLUNs)} in use not seen` : `${num(d.UsedLUNs)} in use, all seen`}</span>
        </div>
        <a className="vstat" href="#h-vms">
          <small>VMs</small>
          <b>{num(vms.length)}</b>
          <span>{num(byDs.size)} datastore{byDs.size === 1 ? "" : "s"}{rdmVMs.length ? `, ${rdmVMs.length} with RDMs` : ""}</span>
        </a>
      </div>

      {headline && (
        <section className={`callout ${fabrics.size < 2 || blind ? "crit" : ""}`} aria-label="Readiness">
          <div><h2>{headline}</h2><p>{text}</p></div>
        </section>
      )}
      <ObjectNotes object={`host:${d.VC}/${d.Name}`} label="this host" />
      <TeamNotes q={notesQuery([d.Name, d.Cluster, headline, ...[...new Set(issues.map((i) => issueText[i.Kind] ?? i.Kind))], broken[0]?.hop.Switch])} />

      <div className="cols hst-cols">
        {/* Paths and the maintenance steps stacked on the left, so the long VM table on the right leaves no hole. */}
        <div className="hst-left">
        <section className="pn" aria-labelledby="h-hba">
          <div className="ph"><h2 id="h-hba">Storage paths by fabric</h2><span className="note">needs one working HBA per fabric</span></div>
          <div className="scroll">
            <table>
              <thead><tr><th>HBA</th><th>Fabric</th><th>Logged in</th><th title="UCS fabric interconnect">FI</th><th>Switch port</th><th className="n" title={`Of the ${num(d.UsedLUNs)} LUNs this host's VMs use`}>LUNs seen</th></tr></thead>
              <tbody>
                {states.map(({ hop, ok, why, short }) => {
                  const ph = hop.Switch ? portHealth(hop, oq.data, cq.data) : null;
                  const upl = hop.FIUplinks ?? 0;
                  const uplUp = hop.FIUplinksUp ?? 0;
                  return (
                  <tr key={hop.WWPN} className={ok && ph?.tone !== "crit" ? undefined : "hot"}>
                    <td><span className="mono">{hop.WWPN}</span>{hbaText(hop) && <span className="sub" title="Model, driver and firmware from the kuparashit esx export">{hbaText(hop)}</span>}</td>
                    <td>{hop.Fabric ? <span className={`tag ${hop.Fabric === "B" ? "lane-b" : "lane-a"}`}>{hop.Fabric}</span> : "?"}</td>
                    <td style={{ whiteSpace: "nowrap" }}>{ok ? "Yes" : <b className="crit" title={why}>{short}</b>}</td>
                    <td className="hst-hop">
                      {hop.UCSDomain ? <>
                        <Link to={`/impact?kind=fi&value=${enc(`${hop.UCSDomain}/${hop.FISide}`)}`} title="What loses its path if this fabric interconnect goes down">{hop.UCSDomain} FI-{hop.FISide}</Link>
                        {upl > 0 && <span className={`sub${uplUp < upl ? (uplUp ? " warn" : " crit") : ""}`} title="FC uplinks from this fabric interconnect to the MDS (UCS Central)">{uplUp === upl ? `${upl} uplink${upl > 1 ? "s" : ""} up` : `${uplUp} of ${upl} uplinks up`}</span>}
                      </> : <span className="muted">{d.FI ? d.FI : "not UCS"}</span>}
                    </td>
                    <td className="hst-hop">
                      {hop.Switch ? <>
                        <Link to={portLink(hop.Switch, hop.Port)} title={`Open ${hop.Switch} at port ${hop.Port}`}>{hop.Switch} {hop.Port}</Link>
                        {ph?.text && <span className={`sub${ph.tone ? ` ${ph.tone}` : ""}`} title={ph.title}>{ph.text}</span>}
                      </> : <span className="muted">{hop.UCSDomain ? "no login" : "unknown"}</span>}
                    </td>
                    <td className={`n ${ok ? "" : "crit"}`}><b>{num(ok ? d.SeenLUNs : 0)} of {num(d.UsedLUNs)}</b></td>
                  </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
          {arrays.length > 0 && (
            <div className="st-foot hst-arr">
              <span><b>Reaches</b>{" "}
                {arrays.map((a) => <Link key={`${a.Platform}/${a.Name}`} className="chip" to={arrayLink(a.Name)} title={`${num(a.LUNs)} of this host's LUNs are on ${a.Name}`}>{arrayName(a)} <small>{num(a.LUNs)}</small></Link>)}
              </span>
            </div>
          )}
        </section>
        <section className="pn" aria-labelledby="h-before">
          <div className="ph"><h2 id="h-before">Before maintenance</h2></div>
          <ol className="pb" style={{ margin: 0, paddingLeft: 38, lineHeight: 1.6 }}>
            {fabrics.size < 2 && knownFabric && <li><b>Bring fabric {lost.join(" and ")} back</b> (HBA {broken.map((s) => `…${s.hop.WWPN.slice(-8)}`).join(", ")}).</li>}
            {blind > 0 && <li><b>Fix masking.</b> Add this host's initiators to the masking view of the {num(blind)} LUN{blind > 1 ? "s" : ""} it does not see.</li>}
            <li><b>Move the {num(vms.length)} VMs off.</b> {rdmVMs.length ? `${rdmVMs.length} have RDMs (${rdmVMs.slice(0, 3).map((v) => v.Name).join(", ")}${rdmVMs.length > 3 ? "…" : ""}): the target hosts must see those LUNs.` : "Target hosts must see the same datastores."}</li>
            <li><b>After the reboot,</b> open this page again: all HBAs up, both fabrics.</li>
          </ol>
        </section>
        </div>
        <section className="pn" aria-labelledby="h-vms">
          <div className="ph"><h2 id="h-vms">VMs on this host</h2><span className="note">by datastore</span></div>
          <div className="scroll">
            <table className="hst-vms">
              <thead><tr><th>Datastore</th><th>VMs</th><th className="n">Count</th></tr></thead>
              <tbody>
                {[...byDs].slice(0, allVMs ? undefined : 8).map(([ds, names]) => (
                  <tr key={ds}>
                    <td className="ds">{ds}</td>
                    <td>{names.slice(0, 6).map((n, i) => <span key={n}>{i ? ", " : ""}<Link to={`/vms/${enc(vc)}/${enc(n)}`}>{n}</Link></span>)}{names.length > 6 ? `, +${names.length - 6}` : ""}</td>
                    <td className="n">{num(names.length)}</td>
                  </tr>
                ))}
                {!vms.length && <tr><td colSpan={3} className="muted">No VMs.</td></tr>}
              </tbody>
            </table>
          </div>
          {byDs.size > 8 && (
            <div className="st-foot">
              <span>{allVMs ? num(byDs.size) : 8} of {num(byDs.size)} datastores</span>
              <button type="button" className="more" aria-expanded={allVMs} onClick={() => setAllVMs(!allVMs)}>{allVMs ? "Show fewer" : `Show all ${num(byDs.size)}`}</button>
            </div>
          )}
        </section>
      </div>

      <LogEvents params={{ host: d.Name }} title="This host's storage log" what="this host" />
      <PathChanges related={`host:${d.VC}/${d.Name}`} what="this host's storage paths" />

      {issues.length > 0 && (
        <section className="pn" aria-labelledby="h-prob">
          <div className="ph"><h2 id="h-prob">Other problems</h2></div>
          <ul className="rows">
            {[...groupBy(issues, (i) => i.Kind)].map(([kind, list]) => (
              <li key={kind}>
                <span>
                  <span className="tag crit">{issueText[kind] ?? kind}</span>{" "}
                  {list.length === 1 ? list[0].Detail : <>{list.slice(0, 8).map((i, n) => <span key={i.Object}>{n ? ", " : ""}{i.Object === d.Name ? i.Object : <Link to={`/vms/${enc(i.VC)}/${enc(i.Object)}`}>{i.Object}</Link>}</span>)}{list.length > 8 ? ` and ${list.length - 8} more` : ""}<span className="note" style={{ display: "block", marginTop: 4 }}>{list[0].Detail}</span></>}
                </span>
                <b>{num(list.length)}</b>
              </li>
            ))}
          </ul>
        </section>
      )}
    </>
  );
}

/** The page while the host loads: its name from the URL at once, the rest as placeholders. */
function HostSkeleton({ name }: { name: string }) {
  return (
    <div role="status" aria-busy="true" aria-label={`Loading ${name}`} style={{ display: "contents" }}>
      <div className="pagehead hst">
        <div>
          <div className="ttl"><h1>{name}</h1><span className="status pending">Checking…</span></div>
          <Purpose text={HOST_PURPOSE} />
          <div className="ents" aria-hidden="true">{[90, 140, 90].map((w, i) => <span key={i} className="skel" style={{ width: w, height: 32, borderRadius: 999 }} />)}</div>
        </div>
      </div>
      <div className="vstats" aria-hidden="true">
        {["HBAs", "Fabrics", "LUNs", "VMs"].map((l) => <div key={l} className="vstat"><small>{l}</small><span className="skel" style={{ width: 60, height: 22, margin: "2px 0" }} /><span>{"\u00a0"}</span></div>)}
      </div>
      <div className="cols hst-cols" aria-hidden="true">
        <section className="pn"><div className="pb"><div className="skel" style={{ height: 140, borderRadius: 10 }} /></div></section>
        <section className="pn"><div className="pb"><div className="skel" style={{ height: 140, borderRadius: 10 }} /></div></section>
      </div>
    </div>
  );
}

function groupBy<T>(v: T[], key: (x: T) => string): Map<string, T[]> {
  const m = new Map<string, T[]>();
  for (const x of v) m.set(key(x), [...(m.get(key(x)) ?? []), x]);
  return m;
}
