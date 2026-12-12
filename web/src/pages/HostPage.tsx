import { PageTabs } from "../components/PageTabs";
import { fiQ, hostAriaQ, hostPortsQ, hostQ } from "../queries";
import { NvmePaths } from "../components/NvmePaths";
import { useState } from "react";
import { Link, useParams } from "react-router-dom";
import { useQueries, useQuery } from "@tanstack/react-query";
import { fpinCell, hostFPINQ, type FPINResp } from "../data/fpin";
import { api, arrayLabel, arrayLink, enc, fiLink, issueText, num, type CongestionResp, type FIDetail, type HBAHop, type HostArray, type HostESXi, type OpticsResp, portLink } from "../api";
import { isUp, pinText } from "../fistate";
import { Failed } from "../components/Status";
import { loadStats } from "../components/Stats";
import { avgMaxText, bpsText, iopsText, maxWhat, splitText } from "../format";
import { HealthBadge } from "../components/HealthBadge";
import "./vm.css";
import { LogEvents } from "../components/LogEvents";
import { PathChanges } from "../components/ChangeList";
import { StaleNote } from "../components/Stale";
import { DegradedNote } from "../components/Degraded";
import { Purpose } from "../components/Purpose";
import { TeamNotes, notesQuery } from "../components/TeamNotes";
import { ObjectNotes } from "../components/Memory";
import { PathStrip } from "../components/Answer";
import { TargetPorts } from "../components/TargetPorts";
import { PathLatencyBlock } from "../components/PathLatency";
import { Term } from "../components/Term";
import { HostAnswer, hostStops } from "./HostAnswer";
import { HostPathsCard } from "./HostPaths";
import { BladeLinksCard } from "./HostBlade";
import { PathIOCard } from "../components/PathIO";
import { HostVMs } from "./HostVMs";
import { congestionCauseText, objLink } from "../api";
import { AsOfButton, TimeMachinePage, useAsOf } from "../components/TimeMachine";
import { ObjTotals } from "./ObjectPage";
import { RangePicker, useChartRange } from "../components/RangePicker";
import { Crumbs } from "../components/Crumbs";

const HOST_PURPOSE = "One ESXi host: its HBAs, both fabrics, its VMs, and if it is safe to reboot.";

type HBAState = { hop: HBAHop; ok: boolean; why: string; short: string; unknown?: boolean };

function hbaState(hop: HBAHop): HBAState {
  // A switch SANset could not read may hold the login: not known, not down.
  if (!hop.Switch && hop.LoginUnknown) return { hop, ok: false, unknown: true, why: `Login not known: ${hop.LoginUnknown}`, short: "Not known" };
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
function portHealth(h: HBAHop, optics?: OpticsResp, cong?: CongestionResp, fpin?: FPINResp): PortHealth {
  const st = (h.PortState ?? "").toLowerCase();
  const parts: PortHealth[] = [];
  if (st && st !== "up" && st !== "trunking") parts.push({ text: `port ${st}`, tone: "crit", title: `The switch reports the port ${st}` });
  const o = optics?.Ports.find((p) => p.Switch === h.Switch && p.Port === h.Port);
  if (o && o.State !== "ok") parts.push({ text: `Rx ${o.State}${o.RxDBm ? ` ${o.RxDBm.toFixed(1)} dBm` : ""}`, tone: o.State === "bad" ? "crit" : "warn", title: o.Text });
  const c = cong?.Ports.find((p) => p.Switch === h.Switch && p.Port === h.Port);
  // The congestion page's words for the same port (its cause, not its role): a busy link is not slow drain.
  if (c) parts.push({ text: c.Role === "culprit" ? (congestionCauseText[c.Cause] ?? c.Cause).toLowerCase() : c.Role === "victim" ? "congested" : "congestion spreading", tone: c.Role === "culprit" ? "crit" : "warn", title: c.Text });
  const fp = fpinCell(fpin?.Rows, h.WWPN); // FPIN notices the array logged about this HBA (Unisphere 10.5)
  if (fp) parts.push({ text: fp.text, tone: fp.crit ? "crit" : "warn", title: fp.title });
  if (!parts.length) {
    // "32 Gbps" -> "32G": the cell stays one short line; the title says what was checked.
    const ok = [st, (h.PortSpeed ?? "").replace(/\s*Gbps$/i, "G")].filter(Boolean).join(" · ");
    const checked = [optics ? "optic Rx within range" : "", cong ? "no congestion" : ""].filter(Boolean).join(", ");
    return { text: ok, tone: "", title: `Port ${st || "state not known"}${checked ? `; ${checked}` : ""} (last fabric poll)` };
  }
  return { text: parts.map((x) => x.text).join(" · "), tone: parts.some((x) => x.tone === "crit") ? "crit" : "warn", title: parts.map((x) => x.title).join("\n") };
}

/**
 * How an HBA leaves its fabric interconnect, from the FI page's answer: the port-channel or uplink
 * it is pinned to and how many of its links are up. null until the FI answer is in (or no pin known).
 */
function fiPin(h: HBAHop, fi?: FIDetail): { text: string; tone: "" | "warn" | "crit"; title: string } | null {
  const v = fi?.VHBAs?.find((x) => x.WWPN.toLowerCase() === h.WWPN.toLowerCase());
  if (!fi || !v) return null;
  // No pin reported, but the FI has one port-channel and no lone uplink: every vHBA leaves through it.
  const pcs = fi.PortChannels ?? [];
  const only = pcs.length === 1 && (fi.Uplinks ?? []).every((u) => u.PortChannel === pcs[0].ID) ? `pc-${pcs[0].ID}` : "";
  const pinned = v.Pinned || only;
  if (!pinned) return null;
  const how = v.Pinned ? (fi.PinningKnown ? "pinned by UCS" : "matched by fabric login") : "the FI's only port-channel";
  if (pinned.startsWith("pc-")) {
    const id = pinned.slice(3);
    const pc = fi.PortChannels?.find((p) => p.ID === id);
    const members = (fi.Uplinks ?? []).filter((u) => u.PortChannel === id);
    const up = pc?.MembersUp ?? members.filter((u) => isUp(u.State)).length;
    const all = pc?.Members ?? members.length;
    const tone = all && up === 0 ? "crit" : up < all ? "warn" : "";
    const to = pc?.Switch ? ` to ${pc.Switch} ${pc.SwitchPort}` : "";
    return { text: `PC ${id} · ${all ? (up === all ? `${all} link${all > 1 ? "s" : ""} up` : `${up} of ${all} up`) : "links ?"}`, tone,
      title: `SAN port-channel ${id}${pc?.Speed ? `, ${pc.Speed} Gbps` : ""} (${how}): uplinks ${members.map((u) => `${u.Port} ${isUp(u.State) ? "up" : u.State}`).join(", ") || "?"}${to}` };
  }
  const u = fi.Uplinks?.find((x) => x.Port === pinned);
  const ok = u ? isUp(u.State) : true;
  return { text: `${pinText(pinned)}${u ? (ok ? " up" : ` ${u.State}`) : ""}`, tone: ok ? "" : "crit", title: `${pinText(pinned)} (${how})${u?.Switch ? ` to ${u.Switch} ${u.SwitchPort}` : ""}` };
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
  // ?at=: the host as it was then (time machine, docs/time-machine.md).
  const at = useAsOf();
  const { vc = "", name = "" } = useParams();
  if (at) return <TimeMachinePage kind="host" objKey={`${vc}/${name}`} name={name} />;
  return <HostPageNow />;
}

/** The host's own load over time (audit F51): its HBAs together, IOPS, MB/s and latency weighted by
 *  each HBA's I/O, with the usual range shaded (GET /api/obj/esx-host, internal/api/obj_totals.go). */
function HostPerf({ vc, name }: { vc: string; name: string }) {
  const [rng, setRng] = useChartRange();
  return <ObjTotals kind="esx-host" params={{ vc, host: name }} range={rng} title="Performance"
    note="Its HBAs together (Aria or vCenter): every LUN and VM on the host. Shaded: the usual range of the 7 days before."
    tools={<RangePicker value={rng} onChange={setRng} />} />;
}

function HostPageNow() {
  const { vc = "", name = "" } = useParams();
  const [allVMs, setAllVMs] = useState(false);
  const q = useQuery(hostQ(vc, name));
  // Each datastore's LUN load (array numbers for the LUN, all hosts together), one call for the table.
  const [dsSort, setDsSort] = useState<"vms" | "iops" | "mbps" | "iopsmax" | "mbpsmax">("vms");
  const dsNAAs = [...new Set((q.data?.VMList ?? []).flatMap((v) => (v.DatastoreNAA ? [v.DatastoreNAA] : [])))].sort();
  const dsStats = useQuery({ queryKey: ["hostds", dsNAAs], queryFn: ({ signal }) => loadStats(dsNAAs.map((n) => ["lun", n] as const), signal), enabled: dsNAAs.length > 0, staleTime: 60_000, retry: false });
  // The fabric's optic and congestion findings, once per page (the same cache as the Optics and Congestion pages);
  // each HBA's switch port is matched to them here.
  const onSwitch = !!q.data?.Fabric?.some((f) => f.Switch);
  const oq = useQuery({ queryKey: ["optics"], queryFn: ({ signal }) => api<OpticsResp>("/api/fabric/optics", signal), enabled: onSwitch, staleTime: 60_000 });
  const cq = useQuery({ queryKey: ["congestion"], queryFn: ({ signal }) => api<CongestionResp>("/api/fabric/congestion", signal), enabled: onSwitch, staleTime: 60_000 });
  const fq = useQuery({ ...hostFPINQ(vc, name), enabled: onSwitch });
  // Each FI this host's HBAs go through (usually two): its port-channels and pinning, for the FI column.
  const fiKeys = [...new Set((q.data?.Fabric ?? []).filter((f) => f.UCSDomain).map((f) => `${f.UCSDomain}\u0000${f.FISide}`))];
  const fiqs = useQueries({ queries: fiKeys.map((k) => { const [dom, side] = k.split("\u0000"); return fiQ(dom, side); }) });
  const fiOf = (h: HBAHop) => fiqs[fiKeys.indexOf(`${h.UCSDomain}\u0000${h.FISide}`)]?.data;
  const tq = useQuery({ ...hostPortsQ(vc, name), enabled: !!q.data?.VMList?.length });
  const aria = useQuery({ ...hostAriaQ(vc, name), enabled: !!q.data }); // HBA balance and host CPU for the answer (same cache as the Paths tab)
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
  const unknownHBAs = states.filter((s) => s.unknown);
  const broken = states.filter((s) => !s.ok && !s.unknown);
  const ready = knownFabric && fabrics.size >= 2 && blind === 0 && working.length >= 2;
  // Over the ESXi LUN or path maximum: a reboot can come back with devices missing, so never "ready" without saying it.
  const esx = d.ESXi;
  const overMax = esx?.State === "over";
  const lost = ["A", "B"].filter((f) => !fabrics.has(f));
  const vms = d.VMList ?? [];
  const arrays = d.Arrays ?? [];
  const dsNAA = new Map<string, string>(); // datastore name to its LUN; NFS has none
  for (const v of vms) if (v.DatastoreNAA && v.Datastore) dsNAA.set(v.Datastore, v.DatastoreNAA);
  const byDs = new Map<string, string[]>();
  for (const v of vms) byDs.set(v.Datastore || "no datastore", [...(byDs.get(v.Datastore || "no datastore") ?? []), v.Name]);
  const dsStat = (ds: string) => (dsNAA.has(ds) ? dsStats.data?.[`lun|${dsNAA.get(ds)}`] : undefined);
  const dsTitle = (ds: string, what: "iops" | "mbps") => {
    const st = dsStat(ds);
    if (!st) return dsNAA.has(ds) ? undefined : "NFS or no LUN: no array numbers";
    const sp = what === "iops" ? splitText(st.ReadIOPS, st.WriteIOPS, iopsText) : splitText(st.ReadBps, st.WriteBps, bpsText);
    const mx = what === "iops" ? (st.IOPSMax != null ? `max: ${maxWhat(st.IOPSMaxKind)}` : "") : (st.BpsMax != null ? `max: ${maxWhat(st.BpsMaxKind)}` : "");
    return [st.Scope === "group" ? "Whole storage group (no numbers of its own)" : "", sp, "all hosts using the LUN", "15-minute average", mx].filter(Boolean).join(", ");
  };
  // Sorted by the LUN's number, busiest first; a datastore with none goes last.
  const dsRows = [...byDs].sort((a, b) => {
    if (dsSort === "vms") return 0;
    const f = (ds: string) => { const st = dsStat(ds); return (dsSort === "iops" ? st?.IOPS : dsSort === "mbps" ? st?.Bps : dsSort === "iopsmax" ? st?.IOPSMax : st?.BpsMax) ?? -1; };
    return f(b[0]) - f(a[0]);
  });
  const rdmVMs = vms.filter((v) => v.RDMs > 0);
  // VMs a fabric fault stops: those with a disk on FC. VMs on PowerFlex only go over IP (SDC).
  const fcN = vms.filter((v) => v.FC !== false).length;
  const fcVMs = fcN === vms.length ? `${num(vms.length)} VMs` : `${num(fcN)} of its ${num(vms.length)} VMs (the rest are on PowerFlex over IP)`;
  const profile = hops.find((h) => h.Profile)?.Profile;
  // Fabric issues already show in the banner and the paths table.
  const issues = (d.Issues ?? []).filter((i) => !["single_fabric", "hba_not_logged_in", "hba_not_zoned"].includes(i.Kind));

  let headline = "";
  if (!knownFabric) {
    headline = "Fabric state unknown";
  } else if (fabrics.size < 2 && unknownHBAs.length) {
    headline = `Fabric ${[...fabrics].join("") || "?"} known, the other not: ${unknownHBAs[0].hop.LoginUnknown}`;
  } else if (fabrics.size < 2) {
    headline = `Storage runs on fabric ${[...fabrics].join("") || "none"} only`;
  } else if (blind > 0) {
    headline = `The host does not see ${num(blind)} LUN${blind > 1 ? "s" : ""} its VMs use`;
  } else if (broken.length) {
    headline = `${broken.length} HBA${broken.length > 1 ? "s" : ""} down, both fabrics still up`;
  }

  return (
    <>
      <Crumbs steps={[{ label: "Hosts and VMs", to: "/vms?view=hosts" }, { label: d.VC, to: objLink("vcenter", { name: d.VC }), title: "vCenter" }, ...(d.Cluster ? [{ label: d.Cluster, to: objLink("vm-cluster", { vc: d.VC, cluster: d.Cluster }), title: "Cluster" }] : []), { label: d.Name }]} />
      <div className="pagehead hst">
        <div>
          <div className="ttl">
            <h1>{d.Name}</h1>
            <span className={`status ${ready && !overMax ? "ok" : (fabrics.size < 2 && !unknownHBAs.length) || blind ? "" : "warn"}`} title={ready && overMax ? "Both fabrics are fine, but the host is over the ESXi LUN or path maximum: after a reboot some devices or paths may not come back" : undefined}>{ready && overMax ? "Paths ready, over the ESXi maximum" : ready ? "Ready for maintenance" : unknownHBAs.length && fabrics.size < 2 ? "Not known" : "Not ready for maintenance"}</span>
          </div>
          <div className="ents">
            <Link className="ent" to={objLink("vm-cluster", { vc: d.VC, cluster: d.Cluster })}><small>Cluster</small><b>{d.Cluster}</b></Link>
            <Link className="ent" to={objLink("vcenter", { name: d.VC })}><small>vCenter</small><b>{d.VC}</b></Link>
            {d.FI && <span className="ent static"><small>UCS</small><b>{d.FI}</b></span>}
            {profile && <span className="ent static"><small title="UCS service profile">Profile</small><b>{profile}</b></span>}
            <EsxiEnts x={esx} />
            <HealthBadge kind="host" name={`${d.VC}/${d.Name}`} />
          </div>
          <Purpose text={HOST_PURPOSE} />
        </div>
        <div className="hst-acts">
          <Link className="btn xs primary" to={`/impact?kind=host&value=${enc(`${d.VC}/${d.Name}`)}`} title="What loses its path if this host goes down">Reboot impact</Link>
          {broken[0]?.hop.Switch && <Link className="btn xs" to={portLink(broken[0].hop.Switch, broken[0].hop.Port)}>Open {broken[0].hop.Switch}</Link>}
          {d.URL && <a className="btn xs" href={d.URL} rel="noreferrer" title={`Opens the vSphere Client: search for ${d.Name}`}>Open in vCenter</a>}
          <AsOfButton />
        </div>
      </div>

      <StaleNote types={["mds"]} switches={hops.map((h) => h.Switch).filter(Boolean)} />
      <DegradedNote d={d.Degraded} />
      <HostAnswer name={d.Name} known={knownFabric} hbas={hops.length} working={working.length} fabrics={[...fabrics].sort()} lost={lost}
        unknown={unknownHBAs.length} unknownWhy={unknownHBAs[0]?.hop.LoginUnknown ?? ""} blind={blind} used={d.UsedLUNs} luns={d.LUNs} vms={vms.length} fcVMs={fcVMs} broken={broken.map((x) => x.short)}
        ports={states.filter((x) => x.hop.Switch).map((x) => portHealth(x.hop, oq.data, cq.data, fq.data))} portsRead={!!(oq.data && cq.data)} issues={issues.length}
        hbaLoad={aria.data?.HBAImbalance} cpu={aria.data?.CPUUsage} cpuNormal={aria.data?.CPUUsageNormal} esx={esx} />
      <PathStrip label="This host's storage path, simply" stops={hostStops(d.Name, d.FI, hops.map((h) => ({ fabric: h.Fabric, ok: hbaState(h).ok, sw: h.Switch, unknown: hbaState(h).unknown })), arrays.map((a) => ({ name: a.Name, label: arrayName(a), luns: a.LUNs, platform: a.Platform })), blind)} />
      <HostPerf vc={d.VC} name={d.Name} />
      <PageTabs label="About this host" first={broken.length || blind ? "paths" : "vms"} tabs={[
        { key: "vms", label: "VMs and datastores", ids: ["h-vms"], node: <>
          <HostVMs vc={d.VC} host={d.Name} vms={vms} />
        <section className="pn" aria-labelledby="h-vms">
          <div className="ph"><h2 id="h-vms">Datastores of its VMs</h2><span className="note">its VMs grouped by datastore</span></div>
          <div className="scroll">
            <table className="hst-vms">
              <thead><tr><th>Datastore</th><th>VMs</th>
                <th className="n"><button type="button" className="linkish" aria-pressed={dsSort === "vms"} onClick={() => setDsSort("vms")} title="Sort by VM count">Count</button></th>
                <th className="n"><button type="button" className="linkish" aria-pressed={dsSort === "iops" || dsSort === "iopsmax"} onClick={() => setDsSort(dsSort === "iops" ? "iopsmax" : "iops")} title="The datastore LUN's IOPS on the array, all hosts together: 15-minute average · highest array sample. Click to sort by the average, again by the max">{dsSort === "iops" ? "IOPS ▾" : dsSort === "iopsmax" ? "IOPS max ▾" : "IOPS"}</button></th>
                <th className="n"><button type="button" className="linkish" aria-pressed={dsSort === "mbps" || dsSort === "mbpsmax"} onClick={() => setDsSort(dsSort === "mbps" ? "mbpsmax" : "mbps")} title="The datastore LUN's throughput on the array, all hosts together: 15-minute average · highest array sample. Click to sort by the average, again by the max">{dsSort === "mbps" ? "MB/s ▾" : dsSort === "mbpsmax" ? "MB/s max ▾" : "MB/s"}</button></th></tr></thead>
              <tbody>
                {dsRows.slice(0, allVMs ? undefined : 8).map(([ds, names]) => (
                  <tr key={ds}>
                    <td className="ds">{ds !== "no datastore" ? <Link to={objLink("datastore", { vc: d.VC, name: ds })} title="Open the datastore">{ds}</Link> : ds}{dsNAA.has(ds) && <> <Link className="muted" to={`/luns/${enc(dsNAA.get(ds)!)}`} title="Open its LUN">LUN</Link></>}</td>
                    <td>{names.slice(0, 6).map((n, i) => <span key={n}>{i ? ", " : ""}<Link to={`/vms/${enc(vc)}/${enc(n)}`}>{n}</Link></span>)}{names.length > 6 ? `, +${names.length - 6}` : ""}</td>
                    <td className="n">{num(names.length)}</td>
                    <td className="n" title={dsTitle(ds, "iops")}>{dsNAA.has(ds) && dsStats.isPending ? "…" : avgMaxText(dsStat(ds)?.IOPS, dsStat(ds)?.IOPSMax, iopsText, dsStat(ds)?.IOPSMaxKind)}</td>
                    <td className="n" title={dsTitle(ds, "mbps")}>{dsNAA.has(ds) && dsStats.isPending ? "…" : avgMaxText(dsStat(ds)?.Bps, dsStat(ds)?.BpsMax, bpsText, dsStat(ds)?.BpsMaxKind)}</td>
                  </tr>
                ))}
                {!vms.length && <tr><td colSpan={5} className="muted">No VMs.</td></tr>}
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
        </> },
        { key: "paths", label: "Paths", ids: ["h-hba"], badge: broken.length ? { n: broken.length, tone: "crit" } : undefined, node: <>
        <section className="pn" aria-labelledby="h-hba">
          <div className="ph"><h2 id="h-hba">Storage paths by fabric</h2><span className="note">needs one working HBA per fabric</span></div>
          <div className="scroll">
            <table>
              <thead><tr><th><Term k="hba">HBA</Term></th><th><Term k="fabric">Fabric</Term></th><th>Logged in</th><th><Term k="fi">FI</Term></th><th>Switch port</th><th className="n" title={`Of the ${num(d.UsedLUNs)} LUNs this host's VMs use`}>LUNs seen</th></tr></thead>
              <tbody>
                {states.map(({ hop, ok, why, short, unknown }) => {
                  const ph = hop.Switch ? portHealth(hop, oq.data, cq.data, fq.data) : null;
                  const upl = hop.FIUplinks ?? 0;
                  const uplUp = hop.FIUplinksUp ?? 0;
                  const pin = hop.UCSDomain ? fiPin(hop, fiOf(hop)) : null;
                  return (
                  <tr key={hop.WWPN} className={(ok && ph?.tone !== "crit") || unknown ? undefined : "hot"}>
                    <td><span className="mono">{hop.WWPN}</span>{hbaText(hop) && <span className="sub" title="Model, driver and firmware from the kuparashit esx export">{hbaText(hop)}</span>}</td>
                    <td>{hop.Fabric ? <span className={`tag ${hop.Fabric === "B" ? "lane-b" : "lane-a"}`}>{hop.Fabric}</span> : "?"}</td>
                    <td style={{ whiteSpace: "nowrap" }}>{ok ? "Yes" : unknown ? <span className="muted" title={why}>{short}</span> : <b className="crit" title={why}>{short}</b>}</td>
                    <td className="hst-hop">
                      {hop.UCSDomain ? <>
                        <Link to={fiLink(hop.UCSDomain, hop.FISide)} title="Open this fabric interconnect: uplinks, port-channels, faults">{hop.UCSDomain} FI-{hop.FISide}</Link>
                        {pin ? <span className={`sub${pin.tone ? ` ${pin.tone}` : ""}`} title={pin.title}>{pin.text}</span> : upl > 0 && <span className={`sub${uplUp < upl ? (uplUp ? " warn" : " crit") : ""}`} title="FC uplinks from this fabric interconnect to the MDS (UCS Central)">{uplUp === upl ? `${upl} uplink${upl > 1 ? "s" : ""} up` : `${uplUp} of ${upl} uplinks up`}</span>}
                      </> : <span className="muted">{d.FI ? d.FI : "not UCS"}</span>}
                    </td>
                    <td className="hst-hop">
                      {hop.Switch ? <>
                        <Link to={portLink(hop.Switch, hop.Port)} title={`Open ${hop.Switch} at port ${hop.Port}`}>{hop.Switch} {hop.Port}</Link>
                        {ph?.text && <span className={`sub${ph.tone ? ` ${ph.tone}` : ""}`} title={ph.title}>{ph.text}</span>}
                      </> : <span className="muted" title={hop.LoginUnknown}>{hop.LoginUnknown ? "unknown" : hop.UCSDomain ? "no login" : "unknown"}</span>}
                    </td>
                    <td className={`n ${ok || unknown ? "" : "crit"}`}>{unknown ? <span className="muted" title={why}>?</span> : <b>{num(ok ? d.SeenLUNs : 0)} of {num(d.UsedLUNs)}</b>}</td>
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
      <BladeLinksCard vc={d.VC} name={d.Name} enabled={(d.Fabric ?? []).some((f) => f.UCSDomain && f.Server)} />
      <TargetPorts ports={tq.data?.Ports} notes={tq.data?.Notes} />
      <PathLatencyBlock host={`${d.VC}/${d.Name}`} />
      <HostPathsCard vc={d.VC} name={d.Name} />
      <PathIOCard vc={d.VC} host={d.Name} />
      <NvmePaths params={{ vc: d.VC, host: d.Name }} show={["device", "subsystem"]} title="NVMe controllers" />
        </> },
        { key: "maint", label: "Before maintenance", ids: ["h-before"], node: <>
        <section className="pn" aria-labelledby="h-before">
          <div className="ph"><h2 id="h-before">Before maintenance</h2></div>
          <ol className="pb" style={{ margin: 0, paddingLeft: 38, lineHeight: 1.6 }}>
            {fabrics.size < 2 && knownFabric && <li><b>Bring fabric {lost.join(" and ")} back</b> (HBA {broken.map((s) => `…${s.hop.WWPN.slice(-8)}`).join(", ")}).</li>}
            {blind > 0 && <li><b>Fix masking.</b> Add this host's initiators to the masking view of the {num(blind)} LUN{blind > 1 ? "s" : ""} it does not see.</li>}
            <li><b>Move the {num(vms.length)} VMs off.</b> {rdmVMs.length ? `${rdmVMs.length} have RDMs (${rdmVMs.slice(0, 3).map((v) => v.Name).join(", ")}${rdmVMs.length > 3 ? "…" : ""}): the target hosts must see those LUNs.` : "Target hosts must see the same datastores."}</li>
            <li><b>After the reboot,</b> open this page again: all HBAs up, both fabrics.</li>
          </ol>
        </section>
        </> },
        { key: "probs", label: "Other problems", hide: !issues.length, badge: { n: issues.length, tone: "crit" }, ids: ["h-prob"], node: <>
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
        </> },
        { key: "log", label: "Notes and changes", node: <>
      <ObjectNotes object={`host:${d.VC}/${d.Name}`} label="this host" />
      <TeamNotes q={notesQuery([d.Name, d.Cluster, headline, ...[...new Set(issues.map((i) => issueText[i.Kind] ?? i.Kind))], broken[0]?.hop.Switch])} />

      <LogEvents params={{ host: d.Name }} title="This host's storage log" what="this host" />
      <PathChanges related={`host:${d.VC}/${d.Name}`} what="this host's storage paths" />

        </> },
      ]} />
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
      <section className="ans pending" aria-hidden="true"><div className="ans-main"><span className="ans-mark pending" /><div className="ans-text"><p className="ans-head">Checking {name}…</p></div></div></section>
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

/** The host's ESXi release and its LUN and path counts against the ESXi configuration maximum. */
function EsxiEnts({ x }: { x?: HostESXi | null }) {
  if (!x) return <span className="ent static" title="The ESXi version and the LUN maximum come from the vCenter export"><small>ESXi</small><b className="muted">not read</b></span>;
  const tone = (n: number, m: number) => (n > m ? "crit" : n >= 0.85 * m ? "warn" : undefined);
  const why = `ESXi maximum per host: ${num(x.MaxLUNs)} LUNs, ${num(x.MaxPaths)} paths${x.LimitNote ? ` (${x.LimitNote})` : ""}. Over it, a rescan or reboot leaves devices or paths unclaimed. Counts are SAN devices SANset sees; local disks add to the LUN count.`;
  return (
    <>
      <span className="ent static" title={x.Version}><small>ESXi</small><b>{x.Release || "not read"}{x.Build && <span className="muted"> build {x.Build}</span>}</b></span>
      <Link className="ent" to={`/checks?open=${x.State === "over" ? "esx_config_max_over" : "esx_config_max_near"}`} title={why}>
        <small>LUNs and paths of max</small>
        <b><span className={tone(x.LUNs, x.MaxLUNs)}>{num(x.LUNs)} / {num(x.MaxLUNs)}</span> · {x.Paths == null ? <span className="muted">paths not read</span> : <span className={tone(x.Paths, x.MaxPaths)}>{num(x.Paths)} / {num(x.MaxPaths)}</span>}</b>
      </Link>
    </>
  );
}
