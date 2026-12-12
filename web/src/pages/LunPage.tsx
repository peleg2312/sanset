import { useDefMarks } from "../components/DefMarks";
import { RangePicker, chartWindow, useChartRange } from "../components/RangePicker";
import { dellPoolHref, dellUnitHref } from "../dellLinks";
import { LunPathIO } from "../components/PathIO";
import { naIgroupHref, naLIFHref, pmaxMViewHref } from "../data/objects";
import { MemberCharts } from "./ObjectPage";
import { NvmePaths } from "../components/NvmePaths";
import { WhoIsHurting } from "../components/Analysis";
import { InvestigateButton } from "../components/InvestigateButton";
import { lunHealthQ, lunQ, objLatencyQ } from "../queries";
import { LatencyChart, type ChartLine } from "../components/LatencyChart";
import "./storage.css";
import { useMemo, useState, type ReactNode } from "react";
import { Link, useParams, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { normalPhrase } from "../normalphrase";
import { countLabel } from "../format";
import { api, ApiError, aluaLine, arrayHref, arrayLabel, arrayLink, bytes, copyText, enc, ioMixText, latState, ms, notReadName, notReadShort, num, platformName, platformOf, qs, refLink, refName, type DeviceHealth, type DevicePath, type GroupHealth, type ObjPageResp, portLink, objLink } from "../api";
import { Failed } from "../components/Status";
import { median, Spark, useStat } from "../components/Stats";
import { kindTag } from "../components/kindTag";
import { unusedLabel, unusedState } from "../lunuse";
import { LogEvents } from "../components/LogEvents";
import { PathChanges } from "../components/ChangeList";
import { OntapEvents } from "../components/OntapEvents";
import { StaleNote } from "../components/Stale";
import { Purpose } from "../components/Purpose";
import { blindPractice, practice } from "../practice";
import { TeamNotes, notesQuery } from "../components/TeamNotes";
import { LiveCheck } from "../components/LiveCheck";
import { NaLunQoS } from "../components/NaLunQoS";
import { Select } from "../components/Select";
import { PathStrip } from "../components/Answer";
import { TargetPorts } from "../components/TargetPorts";
import { PathLatencyBlock } from "../components/PathLatency";
import { Plain } from "../components/Term";
import { LoadBlock } from "../components/LoadBlock";
import { bpsText, sumKnown } from "../format";
import { PageTabs } from "../components/PageTabs";
import { LunAnswer, lunStops, type LunFacts } from "./LunAnswer";
import { AsOfButton, TimeMachinePage, useAsOf } from "../components/TimeMachine";
import { Crumbs } from "../components/Crumbs";

const verdicts: Record<string, [string, string]> = {
  in_use: ["No, in use", "crit"],
  do_not_delete: ["No, used two ways", "crit"],
  remove_mapping_first: ["Not yet: remove the stale RDM mappings first", "warn"],
  unmask_first: ["Not yet: unmask it from its hosts first", "warn"],
  replicated: ["No, replicated", "crit"],
  check_first: ["Check first", "warn"],
  safe_to_unmask: ["Yes: nothing maps or uses it", "ok"],
};

type St = "crit" | "warn" | "ok" | "none";
type Layer = { name: string; where: string; measure: string; now: string; normal: string; st: St; note?: string; primary?: boolean; brief?: string; util?: string };
const verdictText: Record<St, string> = { crit: "Cause", warn: "Watch", ok: "Normal", none: "No data" };

function med(v: number[]): number | null {
  if (!v.length) return null;
  const s = [...v].sort((a, b) => a - b);
  return s[Math.floor(s.length / 2)];
}
const cap = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);
const kilo = (n: number | null | undefined) => (n == null ? "–" : num(Math.round(n)));

type Plat = "powermax" | "powerflex" | "netapp" | "other";
/** The array layer of a device: its own NetApp LUN, PowerFlex volume or PowerMax device (per-device pull), shaped as a group. */
function volLayer(h: DeviceHealth | undefined, platform: Plat): (GroupHealth & { label: string; src: string }) | undefined {
  if (platform === "other") return undefined;
  const v = (h?.Volumes ?? []).find((x) => x.Now != null && (platform === "powermax") === (x.Platform === "powermax"));
  if (!v) return undefined;
  const [label, src] = platform === "netapp" ? ["NetApp LUN", "Harvest"] : platform === "powerflex" ? ["PowerFlex volume", "PowerFlex"] : ["PowerMax device", "Unisphere"];
  return { Array: v.System, Name: v.Name, Now: v.Now, Normal: v.Normal, IOPS: v.IOPS, Read: v.Read, IOKB: v.IOKB, ReadPct: v.ReadPct, label, src: `${v.System}, ${src}` };
}

function layers(h: DeviceHealth, platform: Plat): Layer[] {
  const out: Layer[] = [];
  const vl = volLayer(h, platform);
  // The array share: the device's own latency when it has one, else its slowest storage group.
  const g = (platform === "powermax" ? vl : undefined) ?? [...(h.Groups ?? [])].sort((a, b) => (b.Now ?? 0) - (a.Now ?? 0))[0] ?? vl;
  const vms = h.VMs ?? [];
  const vNow = med(vms.flatMap((v) => (v.Write.Now == null ? [] : [v.Write.Now])));
  const vNorm = med(vms.flatMap((v) => (v.Write.Normal == null ? [] : [v.Write.Normal])));
  if (g) {
    // The host and guest share is what the VMs see above the array.
    const hostNow = vNow != null && g.Now != null ? Math.max(0, vNow - g.Now) : null;
    const hostNorm = vNorm != null && g.Normal != null ? Math.max(0, vNorm - g.Normal) : null;
    out.push({
      name: "Guest and host", where: `${num(h.VMsTotal)} ${countLabel(h.VMsTotal, "VMs")} (Aria)`, measure: "VM write latency above the array",
      now: ms(hostNow), normal: ms(hostNorm), st: latState(hostNow, hostNorm, h.SlowMs, h.SlowRatio),
    });
  } else {
    // No array numbers for this device: the VMs' own latency is the whole picture.
    out.push({
      name: "VMs", where: `${num(h.VMsTotal)} ${countLabel(h.VMsTotal, "VMs")} (Aria)`, measure: "VM write latency, median",
      now: ms(vNow), normal: ms(vNorm), st: latState(vNow, vNorm, h.SlowMs, h.SlowRatio),
    });
  }
  const ports = h.Ports ?? [];
  // PowerFlex runs over IP, so it has no fabric layer.
  if (platform !== "powerflex" || ports.length) {
    const util = Math.max(0, ...ports.map((p) => p.Util ?? 0));
    const crc = ports.reduce((s, p) => s + (p.CRC ?? 0), 0);
    const busiest = [...ports].sort((a, b) => (b.Util ?? 0) - (a.Util ?? 0))[0];
    const bad = ports.filter((p) => (p.CRC ?? 0) > 0);
    const busy = `${Math.round(util * 100)}%`;
    const at = (xs: typeof ports) => xs.slice(0, 2).map((p) => `${p.Switch} ${p.Port}`).join(", ") + (xs.length > 2 ? ` +${xs.length - 2}` : "");
    // One number per cell: CRC errors when a port has any (the likelier fault), else the busiest port's load.
    out.push(bad.length ? {
      name: "Fabric", where: `${ports.length} switch ports (MDS)`, measure: "CRC errors, last hour",
      now: num(crc), normal: "0", util: busy,
      st: util >= 0.9 || crc > 100 ? "crit" : "warn",
      note: `on ${at(bad)}; busiest port ${busy}`, brief: `${num(crc)} CRC errors on ${at(bad)}`,
    } : {
      name: "Fabric", where: ports.length ? `${ports.length} switch ports (MDS)` : "no polled switch port", measure: "Busiest port",
      now: ports.length ? busy : "–", normal: "under 70%", util: busy,
      st: !ports.length ? "none" : util >= 0.9 ? "crit" : util >= 0.7 ? "warn" : "ok",
      note: busiest ? `${busiest.Switch} ${busiest.Port}` : undefined, brief: busiest ? `${busy} busy on ${busiest.Switch} ${busiest.Port}` : undefined,
    });
  }
  for (const x of h.Groups ?? []) {
    out.push({
      name: "Storage group", where: `${x.Name} (Unisphere)`, measure: "Write response time", now: ms(x.Now), normal: x.Normal == null ? "not known yet" : ms(x.Normal),
      st: latState(x.Now, x.Normal, h.SlowMs, h.SlowRatio),
    });
  }
  if (vl) {
    out.push({ name: vl.label, where: `${vl.Name} (${vl.src})`, measure: "Write latency", now: ms(vl.Now), normal: ms(vl.Normal), st: latState(vl.Now, vl.Normal, h.SlowMs, h.SlowRatio) });
  }
  if (!(h.Groups ?? []).length && platform === "powermax") out.push({ name: "Array", where: "not polled", measure: "Write response time", now: "–", normal: "–", st: "none" });
  if (!vl && platform === "netapp") out.push({ name: "NetApp LUN", where: "no data from Harvest", measure: "Write latency", now: "–", normal: "–", st: "none" });
  // One cause: the layer that adds the milliseconds. A slow storage group explains the latency before
  // host time does, and link errors only after both; other off-normal layers are shown as "Also off".
  const primary = ["Storage group", "PowerMax device", "NetApp LUN", "PowerFlex volume", "Guest and host", "VMs", "Fabric"].map((n) => out.find((l) => l.name === n && l.st === "crit")).find(Boolean);
  if (primary) primary.primary = true;
  return out;
}

function Mark({ st, primary }: { st: St; primary?: boolean }) {
  if (st === "crit" && !primary && !blindPractice()) return <b className="warn" style={{ whiteSpace: "nowrap" }}>◆ Also off</b>; // detective game: which one is the cause stays hidden
  const c = st === "crit" ? "crit" : st === "warn" ? "warn" : undefined;
  return <b className={c} style={{ whiteSpace: "nowrap", color: st === "ok" ? "var(--ok)" : st === "none" ? "var(--muted)" : undefined }}>{st === "crit" ? "▲ " : st === "warn" ? "◆ " : st === "ok" ? "● " : ""}{st === "crit" && practice() ? "Off" : verdictText[st]}</b>;
}

/** What a NetApp LUN's own numbers say the time goes to: misaligned writes, or the biggest delay center ("" when neither stands out). */
function naWhy(v?: { Delay?: string; DelayMs?: number; Misaligned?: number }): string {
  if (!v) return "";
  if (v.Misaligned != null && v.Misaligned >= 10)
    return ` ${Math.round(v.Misaligned)}% of its writes do not start on a 4 KB block, so ONTAP reads each block before it writes it: check the LUN's OS type and the guest's partition offset.`;
  if (v.Delay && v.DelayMs != null && v.DelayMs >= 1) return ` Most of its time inside ONTAP is ${v.Delay.replace(/^./, (c) => c.toLowerCase())} (${ms(v.DelayMs)}).`;
  return "";
}

function why(ls: Layer[], h: DeviceHealth, dev: string, blind = blindPractice()): string {
  const cause = ls.find((l) => l.primary);
  if (cause && blind) {
    // A detective game: numbers, not SANset's reading of them.
    const off = ls.filter((l) => l.st === "crit" || l.st === "warn").length;
    return `${dev} is slower than its normal. ${off === 1 ? "One layer is" : `${off} layers are`} off normal in the table below: read the numbers and decide where the time goes.`;
  }
  if (!cause) {
    // Without 3 days of history there is no normal to be within.
    if ((h.Groups ?? []).some((g) => g.Now != null && g.Normal == null)) return `Nothing is slow. The storage group's normal is not known yet: under 3 days of history.`;
    const watch = ls.filter((l) => l.st === "warn");
    if (watch.length) return `Nothing is slow yet (slow is ${h.SlowMs} ms or more and ×${h.SlowRatio} normal), but ${watch.map((l) => l.name.toLowerCase()).join(" and ")} ${watch.length > 1 ? "are" : "is"} above ${watch.length > 1 ? "their" : "its"} 4-week normal: watch it.`;
    return `Every layer is within its 4-week normal (slow is ${h.SlowMs} ms or more and ×${h.SlowRatio} normal).`;
  }
  const rest = ls.filter((l) => l !== cause && l.st === "ok").map((l) => l.name.toLowerCase());
  const also = ls.filter((l) => l !== cause && l.st === "crit");
  const tail = also.length ? ` Also off, not the cause: ${also.map((l) => `${/^(PowerMax|PowerFlex|NetApp)/.test(l.name) ? l.name : l.name.toLowerCase()} (${l.brief ?? l.note ?? l.now})`).join(", ")}.` : "";
  if (cause.name === "Storage group") {
    return `Storage group ${cause.where.replace(" (Unisphere)", "")} writes at ${cause.now} (${normalPhrase(cause.normal)}). ${dev} is in it. ${rest.length ? `${cap(rest.map((r) => (r === "guest and host" ? "hosts" : r)).join(" and "))} ${rest.length > 1 || rest[0] === "guest and host" ? "are" : "is"} normal: check the array, its other writers and write cache.` : "Check the array: its other writers and write cache."}${tail}`;
  }
  if (cause.name === "NetApp LUN" || cause.name === "PowerFlex volume") {
    const on = cause.where.replace(/ \(.*\)$/, "");
    const own = cause.name === "NetApp LUN" ? naWhy((h.Volumes ?? []).find((v) => v.Platform === "netapp")) : "";
    if (own) return `${cause.name} ${on} writes at ${cause.now} (${normalPhrase(cause.normal)}).${own}${tail}`;
    return `${cause.name} ${on} writes at ${cause.now} (${normalPhrase(cause.normal)}). ${rest.length ? `${cap(rest.map((r) => (r === "guest and host" ? "hosts" : r)).join(" and "))} ${rest.length > 1 || rest[0] === "guest and host" ? "are" : "is"} normal: ` : ""}check the ${cause.name === "NetApp LUN" ? "cluster: its node, aggregate and the other volumes there" : "pool: its SDSs and the other volumes there"}.${tail}`;
  }
  if (cause.name === "VMs") return `The VMs write at ${cause.now} (${normalPhrase(cause.normal)}). This array is not polled for latency, so check the hosts and the array itself.${tail}`;
  if (cause.name === "Fabric") return `A switch port on the path is off normal (${cause.brief ?? cause.now}). Check cable and optics, and the other devices on that port.`;
  return `The VMs see ${cause.now} more than the array reports (${normalPhrase(cause.normal)}), so the time is spent on the hosts: queue depth, a busy host, or a guest problem.`;
}

function LayerTable({ ls, children }: { ls: Layer[]; children?: ReactNode }) {
  const blind = blindPractice(); // a detective game: no row is marked as the cause
  return (
    <table className="st-tbl">
      <thead><tr><th>Layer</th><th>Measure</th><th className="n">Now</th><th className="n">Normal</th><th>Verdict</th></tr></thead>
      <tbody>
        {ls.map((l, i) => (
          <tr key={i} className={l.primary && !blind ? "hot" : undefined}>
            <td><b><Plain text={l.name} /></b><span className="sub">{l.where}</span></td>
            <td><Plain text={l.measure} />{l.note && <span className="sub">{l.note}</span>}</td>
            <td className={`n ${l.primary && !blind ? "crit" : l.st === "crit" ? "warn" : ""}`}>{l.now}</td>
            <td className="n">{l.normal}</td>
            <td><Mark st={l.st} primary={l.primary} /></td>
          </tr>
        ))}
        {children}
      </tbody>
    </table>
  );
}

function Paths({ paths, hostsFrom, hostsTotal, hostRefs, alua, na }: { paths: DevicePath[]; hostsFrom: number; hostsTotal: number; hostRefs: string[]; alua?: string; na?: boolean }) {
  // Host name to its vCenter/name ref, to link each leg's host.
  const hostRef = useMemo(() => new Map(hostRefs.map((r) => [r.split("/").slice(1).join("/"), r])), [hostRefs]);
  // Host and fabric filters live in the URL (?mhost=, ?mfab=), so a filtered view can be shared.
  const [sp, setSp] = useSearchParams();
  const host = sp.get("mhost") ?? "";
  const fabric = sp.get("mfab") ?? "";
  const set = (k: string, v: string) => setSp((prev) => { const n = new URLSearchParams(prev); if (v) n.set(k, v); else n.delete(k); return n; }, { replace: true });
  const [all, setAll] = useState(false);
  const hosts = useMemo(() => [...new Set(paths.map((p) => p.Host))].sort(), [paths]);
  // Hosts that run VMs on this LUN: marked, the rest only see it.
  const vmHosts = useMemo(() => new Set(paths.filter((p) => !p.NoVMs).map((p) => p.Host)), [paths]);
  const legs = paths.filter((p) => (!host || p.Host === host) && (!fabric || p.Fabric === fabric));
  // One row per initiator: its legs (one per zoned array port) fold into the array-port cell.
  const byInit = new Map<string, DevicePath[]>();
  for (const p of legs) byInit.set(`${p.Host}|${p.WWPN}`, [...(byInit.get(`${p.Host}|${p.WWPN}`) ?? []), p]);
  const rows = [...byInit.values()];
  const shown = all ? rows : rows.slice(0, 12);
  const fabrics = new Map<string, Set<string>>();
  for (const p of paths) if (p.LoggedIn && p.Zoned && p.Sees) fabrics.set(p.Host, (fabrics.get(p.Host) ?? new Set()).add(p.Fabric));
  // A host with a leg whose login or zones SANset could not read may well have its second fabric: not known, not one fabric.
  const notKnown = new Set(paths.filter((p) => legState(p) === "unknown").map((p) => p.Host));
  const oneFabric = hosts.filter((h) => (fabrics.get(h)?.size ?? 0) < 2 && !notKnown.has(h));
  const reason = (p: DevicePath) => (!p.LoggedIn && !p.LoginUnknown ? "Not logged in, check HBA" : !p.Zoned && !p.ZonesUnknown ? (p.NotInPortGroup ? "Zoned to no port in the port group" : "Not zoned") : "Host does not see it");
  return (
    <section className="pn" aria-labelledby="h-mask">
      <div className="ph">
        <h2 id="h-mask">Masking and paths<span className="count">{num(rows.length)} initiators, {num(legs.length)} legs</span>{alua ? <span className="count" title="NetApp ALUA: paths through the node that owns the LUN are optimized">{alua}</span> : null}</h2>
        <div className="tools">
          <Select size="xs" label="Host" value={host} onChange={(v) => set("mhost", v)} options={[{ value: "", label: hostsTotal > hosts.length ? `${num(hosts.length)} of ${num(hostsTotal)} hosts` : `All ${num(hosts.length)} ${countLabel(hosts.length, "hosts")}` }, ...hosts.map((h) => ({ value: h, label: vmHosts.has(h) ? `${h} (runs VMs)` : h }))]} />
          <Select size="xs" label="Fabric" value={fabric} onChange={(v) => set("mfab", v)} options={[{ value: "", label: "Fabric A and B" }, { value: "A", label: "Fabric A" }, { value: "B", label: "Fabric B" }]} />
        </div>
      </div>
      <div className="scroll">
        <table className="st-tbl">
          <thead><tr><th>Host</th><th>Initiator</th><th>Fabric</th><th>Host port</th><th>Zone</th><th title="Switch ports the zoned array ports log in on, one per leg">Array-side ports</th><th>State</th></tr></thead>
          <tbody>
            {shown.map((ls, i) => {
              const p = ls[0];
              const bad = ls.filter((x) => legState(x) === "bad");
              const unk = ls.filter((x) => legState(x) === "unknown");
              const zones = [...new Set(ls.map((x) => x.Zone).filter(Boolean))];
              // A host's initiators follow each other: name it on its first row only.
              const again = i > 0 && shown[i - 1][0].Host === p.Host;
              return (
                <tr key={`${p.Host}|${p.WWPN}`} className={bad.length ? "hot" : undefined}>
                  <td>{again ? <span className="sr-only">{p.Host}</span> : <>{hostRef.has(p.Host) ? <Link to={refLink("host", hostRef.get(p.Host)!)}>{p.Host}</Link> : p.Host}{vmHosts.has(p.Host) && <span className="muted" title="Runs VMs on this LUN"> · VMs</span>}</>}</td>
                  <td className="mono">{p.WWPN}</td>
                  <td>{p.Fabric ? <span className={`tag ${p.Fabric === "B" ? "lane-b" : "lane-a"}`}>{p.Fabric}</span> : "?"}</td>
                  <td>{p.Switch ? <Link to={portLink(p.Switch, p.Port)}>{p.Switch} {p.Port}</Link> : <span className="muted">{p.LoginUnknown ? "not known" : "not logged in"}</span>}</td>
                  <td className="mono">{zones.length ? zones.join(", ") : <span className="muted">{p.ZonesUnknown || p.LoginUnknown ? "not known" : "none"}</span>}</td>
                  <td>{ls.map((x, k) => <span key={k}>{k ? ", " : ""}{x.TargetSwitch ? <Link to={portLink(x.TargetSwitch, x.TargetPort)}>{x.TargetSwitch} {x.TargetPort}</Link> : x.Target ? <span className="mono">{x.Target}</span> : "–"}{na && x.Target && <Link className="muted" to={naLIFHref(x.Target)} title="Open this NetApp FC LIF"> LIF</Link>}{x.ALUA && <span className="muted" title={`NetApp ALUA: ${x.ALUA}`}> {x.ALUA === "optimized" ? "opt" : x.ALUA === "non-optimized" ? "non-opt" : "?"}</span>}</span>)}</td>
                  <td style={{ whiteSpace: "nowrap" }}>{!bad.length && unk.length ? <span className="muted" title={p.LoginUnknown ? "Its switch is unread or not answering" : "No zoneset of its fabric was read"}>{p.LoginUnknown ? "login not known" : "zones not read"}</span>
                    : !bad.length ? <><span style={{ color: "var(--ok)" }}>OK</span>{ls.length > 1 && <span className="muted">, {ls.length} legs</span>}</>
                    : <b className="crit">{bad.length < ls.length ? `${bad.length} of ${ls.length} legs: ` : ""}{reason(bad[0])}</b>}</td>
                </tr>
              );
            })}
            {!rows.length && <tr><td colSpan={7} className="note">No leg matches these filters.</td></tr>}
          </tbody>
        </table>
      </div>
      <div className="st-foot">
        <span>
          {num(shown.length)} of {num(rows.length)} initiators{hostsFrom < hostsTotal ? `, from ${num(hostsFrom)} of ${num(hostsTotal)} hosts` : ""}
          {oneFabric.length > 0 && <>. <b className="warn">{oneFabric.slice(0, 3).join(", ")}{oneFabric.length > 3 ? ` +${oneFabric.length - 3}` : ""}</b> on one fabric only: <Link to="/impact">outage impact</Link>.</>}
        </span>
        {rows.length > 12 && <button type="button" className="more" aria-expanded={all} onClick={() => setAll(!all)}>{all ? "Show fewer" : `Show all ${num(rows.length)}`}</button>}
      </div>
    </section>
  );
}

/** One leg: "unknown" when only the login or the zones could not be read (a switch unread), never a red failure. */
function legState(p: DevicePath): "ok" | "unknown" | "bad" {
  if (!p.Sees) return "bad"; // the host's own LUN list says it does not see it
  if (!p.LoggedIn) return p.LoginUnknown ? "unknown" : "bad";
  if (!p.Zoned) return p.ZonesUnknown ? "unknown" : "bad";
  return "ok";
}

/** The VMs on this LUN, busiest writer first: read and write IOPS (write against its normal), throughput and write latency. */
function VmTable({ vms, h, maxIOPS, tone, hostRefs }: { vms: DeviceHealth["VMs"]; h: DeviceHealth; maxIOPS: number; tone: (st: string) => string; hostRefs: string[] }) {
  const list = vms ?? [];
  const hostRef = new Map(hostRefs.map((r) => [r.split("/").slice(1).join("/"), r]));
  return (
    <div className="scroll">
      <table className="st-tbl">
        <thead><tr><th>VM</th><th>Host</th><th className="n" title="The VM's whole load (Aria): all its disks, not only this LUN">VM read IOPS</th><th className="n" title="The VM's write IOPS now, all its disks, with a bar against the busiest VM">VM write IOPS</th><th className="n" title="The VM's write IOPS in the last 4 weeks, median">Normal write IOPS</th><th className="n" title="Read plus write throughput (Aria), decimal: the VM's whole load">VM MB/s</th><th className="n">Write latency</th></tr></thead>
        <tbody>
          {list.map((v) => {
            const st = latState(v.Write.Now, v.Write.Normal, h.SlowMs, h.SlowRatio);
            const up = v.IOPS.Now != null && v.IOPS.Normal != null && v.IOPS.Now > 1.5 * v.IOPS.Normal;
            return (
              <tr key={v.VC + v.Name}>
                <td><Link to={`/vms/${enc(v.VC)}/${enc(v.Name)}`}>{v.Name}</Link></td>
                <td>{hostRef.has(v.Host) ? <Link to={refLink("host", hostRef.get(v.Host)!)}>{v.Host}</Link> : v.Host}</td>
                <td className="n">{kilo(v.ReadIOPS)}</td>
                <td className="n">
                  <span className="st-iobar" style={{ width: `${Math.max(2, ((v.IOPS.Now ?? 0) / maxIOPS) * 70)}px`, background: up ? "#d9a441" : "#d8cdbf" }} title={up ? "Well above its normal" : undefined} />
                  <b>{kilo(v.IOPS.Now)}</b>
                </td>
                <td className="n">{kilo(v.IOPS.Normal)}</td>
                <td className="n" title={v.ReadBps != null || v.WriteBps != null ? `read ${bpsText(v.ReadBps)}, write ${bpsText(v.WriteBps)}` : undefined}>{bpsText(sumKnown(v.ReadBps, v.WriteBps))}</td>
                <td className={`n ${tone(st)}`}>{ms(v.Write.Now)}</td>
              </tr>
            );
          })}
          {!list.length && <tr><td colSpan={7} className="note">No VM uses it.</td></tr>}
        </tbody>
      </table>
      <p className="st-foot" style={{ margin: 0 }}>
        <span>{num(h.VMsTotal)} VMs{h.VMsTotal > list.length ? `; busiest ${num(list.length)} shown` : ""}. VM IOPS and MB/s are each VM's whole load, all its disks (Aria has no per-disk numbers), so they add up to more than this LUN when its VMs have other disks: the LUN's own numbers are under Load.</span>
      </p>
    </div>
  );
}

export type DevicePoint = { Time: string; Values: Record<string, number> };

const objLines: ChartLine[] = [["write", "Write", "#cf3f1c", 1.5, undefined], ["read", "Read", "#4b3a9c", 1.5, undefined]];

// ObjLatency charts the device's storage group (or PowerFlex or NetApp volume) like the VM chart:
// write and read with the normal for this hour of the week and its band. Hidden when the device has no such object.
/** A line per VM on this LUN (what each feels and does), from /api/obj/lun-vms (internal/api/obj_members.go). */
function LunVMGraphs({ naa }: { naa: string }) {
  const [range, setRange] = useChartRange();
  const q = useQuery({ queryKey: ["obj", "lun-vms", naa, range], queryFn: ({ signal }) => api<ObjPageResp>(`/api/obj/lun-vms?naa=${enc(naa)}&range=${range}`, signal), refetchInterval: 120_000, retry: false });
  const sets = q.data?.Series ?? [];
  if (!sets.length) return null;
  const n = q.data?.Tables?.find((t) => t.Key === "vms")?.Total ?? 0;
  return (
    <section className="pn" aria-labelledby="h-lunvms">
      <div className="ph">
        <h2 id="h-lunvms">The VMs on it, one line each <span className="count">{n}</span></h2>
        <RangePicker value={range} onChange={setRange} className="tools" />
      </div>
      <MemberCharts sets={sets} win={chartWindow(range)} />
    </section>
  );
}

function ObjLatency({ naa, platform, system }: { naa: string; platform: string; system?: string }) {
  const [range, setRange] = useChartRange();
  const defs = useDefMarks(platform, system, "latency"); // a new definition at an upgrade (docs/definition-changes.md)
  const q = useQuery(objLatencyQ(naa, range));
  const d = q.data;
  if (!d?.Kind) return null;
  const banded = !!d.Series.normal?.length;
  return (
    <section className="pn" aria-labelledby="h-objlat">
      <div className="ph">
        <h2 id="h-objlat">{d.Label} latency<span className="count">{d.ID}</span></h2>
        <span className="note">{banded ? "Shaded: normal for this hour of the week" : "No hour-of-week normal yet (learning)"}</span>
        <RangePicker value={range} onChange={setRange} />
      </div>
      <div className="pb"><LatencyChart vc="" name={d.ID ?? naa} range={range} query={objLatencyQ(naa, range)} lines={objLines} empty={`No samples for ${d.ID}`} defMarks={defs} win={chartWindow(range)} /></div>
    </section>
  );
}

// DeviceNow reads one PowerMax device's last hour from Unisphere when asked.
// Per-device numbers are not pulled in bulk; this goes through the
// collector's queue for that Unisphere and is cached 30 seconds.
function DeviceNow({ naa, dev }: { naa: string; dev: string }) {
  const [on, setOn] = useState(false);
  const q = useQuery({
    queryKey: ["devlat", naa],
    queryFn: ({ signal }) => api<{ Points: DevicePoint[] | null }>(`/api/luns/${enc(naa)}/device-latency`, signal),
    enabled: on,
    retry: false,
  });
  const head = <td><b>LUN</b><span className="sub">{dev}</span></td>;
  if (!on) {
    return (
      <tr>{head}<td colSpan={4}>
        <button type="button" className="btn xs" onClick={() => setOn(true)} title="Asks Unisphere for the last hour of this one LUN">Read LUN latency</button>
      </td></tr>
    );
  }
  if (q.isPending) return <tr>{head}<td colSpan={4} className="note">Asking Unisphere…</td></tr>;
  if (q.isError) {
    const busy = q.error instanceof ApiError && q.error.status === 429;
    return (
      <tr>{head}<td colSpan={4} className="note">
        {busy ? <>Many live reads of this Unisphere just now, so SANset holds back to keep the load on it low. <button type="button" className="btn xs" onClick={() => q.refetch()}>Try again</button></> : <>Unisphere did not answer: {(q.error as Error).message}</>}
      </td></tr>
    );
  }
  const pts = q.data.Points ?? [];
  const last = pts[pts.length - 1]?.Values ?? {};
  const rt = pts.map((p) => p.Values.ResponseTime ?? 0);
  const peak = rt.length ? Math.max(...rt) : null;
  return (
    <tr>
      {head}
      <td>Response time<span className="sub">read {ms(last.ReadResponseTime)}, write {ms(last.WriteResponseTime)}, {Math.round(last.IoRate ?? 0)} IOPS</span></td>
      <td className="n">{ms(last.ResponseTime)}</td>
      <td className="n">peak {ms(peak)}</td>
      <td><Spark points={rt} w={120} h={28} /></td>
    </tr>
  );
}

export function LunPage() {
  // ?at=: the LUN as it was then (time machine, docs/time-machine.md).
  const at = useAsOf();
  const { naa = "" } = useParams();
  if (at) return <TimeMachinePage kind="lun" objKey={naa} name={naa} />;
  return <LunPageNow />;
}

function LunPageNow() {
  const { naa = "" } = useParams();
  const q = useQuery(lunQ(naa));
  const hq = useQuery({ ...lunHealthQ(naa), refetchInterval: 60_000 });
  const g0 = q.data?.PowerMax && (q.data.PowerMax.StorageGroups ?? [])[0];
  const gs = useStat(g0 ? `${q.data!.PowerMax!.Array}/${g0}` : "", "group");
  const pfv = q.data?.PowerFlex;
  const ps = useStat(pfv ? `${pfv.System}/${pfv.Name}` : "", "pflex");
  const [copied, setCopied] = useState(false);
  if (q.isPending) return <LunSkeleton naa={naa} />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const pm = d.PowerMax;
  const pf = d.PowerFlex;
  const plat = platformOf(d.NAA);
  const platform: Plat = d.VAST ? "other" : pm || plat === "powermax" ? "powermax" : pf || plat === "powerflex" ? "powerflex" : plat === "netapp" ? "netapp" : "other";
  const na = d.NetApp;
  const h = hq.data;
  const [vtitle, vtone] = verdicts[d.Delete.Verdict] ?? [d.Delete.Verdict, "warn"];
  const [klabel] = kindTag[d.Kind] ?? [d.Kind];
  const dev = pm ? pm.Device : pf ? pf.Name : na ? na.LUN : `…${d.NAA.slice(-8)}`;
  const title = pm ? <>LUN {pm.Device} <small>on <Link to={arrayLink(pm.Array, "powermax")}>{arrayLabel(pm.Array)}</Link></small></>
    : pf ? <>Volume {pf.Name} <small>on <Link to={arrayLink(pf.System, "powerflex")}>{pf.System}</Link></small></>
    : na ? <>LUN {na.LUN} <small>on <Link to={arrayLink(na.Cluster, "ontap")}>NetApp {na.Cluster}</Link></small></>
      : d.NotRead ? <>LUN <span className="mono">{dev}</span> <small>on <Link to={arrayLink(d.NotRead.Array)}>{notReadName(d.NotRead)}</Link> (not read)</small></>
        : <>{plat ? `${platformName[plat]} LUN` : "LUN"} <span className="mono">{dev}</span></>;
  const ls = h ? layers(h, platform) : [];
  const vl = volLayer(h, platform);
  const g = (platform === "powermax" ? vl : undefined) ?? [...(h?.Groups ?? [])].sort((a, b) => (b.Now ?? 0) - (a.Now ?? 0))[0] ?? vl;
  // The spark below the layer table is the storage group's (g0): its normal, not the device's own.
  const grpNormal = (h?.Groups ?? []).find((x) => x.Name === g0)?.Normal ?? (g && g !== vl ? g.Normal : null);
  const gWord = vl && g === vl ? (platform === "netapp" ? "LUN" : platform === "powermax" ? "Device" : "Volume") : "Group";
  // Nothing in VMware or OpenShift uses it, yet I/O is seen: a user SANset does not see. Never "Unused" then (review F28).
  const ioState = unusedState(d.Kind, g ? g.IOPS : ps.data?.IOPS, g && g !== vl ? "group" : "lun");
  const ioSeen = ioState === "io" || ioState === "group-io" ? (g ? g.IOPS : ps.data?.IOPS) ?? undefined : undefined;
  const gst = g ? latState(g.Now, g.Normal, h!.SlowMs, h!.SlowRatio) : "none";
  const vms = h?.VMs ?? [];
  const vNow = med(vms.flatMap((v) => (v.Write.Now == null ? [] : [v.Write.Now])));
  const vNorm = med(vms.flatMap((v) => (v.Write.Normal == null ? [] : [v.Write.Normal])));
  const vst = h ? latState(vNow, vNorm, h.SlowMs, h.SlowRatio) : "none";
  const pNorm = median(ps.data?.Spark ?? []);
  const pst = h ? latState(ps.data?.Write, pNorm, h.SlowMs, h.SlowRatio) : "none";
  const vmIOPS = vms.reduce((s, v) => s + (v.IOPS.Now ?? 0), 0);
  const vmIOPSNorm = vms.reduce((s, v) => s + (v.IOPS.Normal ?? 0), 0);
  const maxIOPS = Math.max(1, ...vms.map((v) => v.IOPS.Now ?? 0));
  const legs = h?.Paths ?? [];
  const okLegs = legs.filter((p) => legState(p) === "ok").length;
  const knownLegs = legs.filter((p) => legState(p) !== "unknown").length; // routes behind an unread switch are not judged
  const ds = d.DatastoreRefs ?? [];
  const rdms = d.RDMVMRefs ?? [];
  const pvcs = d.PVCs ?? [];
  const sdcs = pf?.SDCs ?? [];
  const busy = vmIOPS > 0;
  // What stops a removal, each with who uses it (the old "Used by" panel folded in, so nothing is said twice).
  const users = (
    <span className="sub">
      {d.VMCountNote ? <>{d.VMCountNote} With a path: </> : <>{num(d.VMs)} VM{d.VMs === 1 ? "" : "s"}: </>}<Refs kind="vm" refs={d.VMRefs} max={3} />
      {" · "}{num(d.Hosts)} host{d.Hosts === 1 ? "" : "s"}: <Refs kind="host" refs={d.HostRefs} max={3} />
    </span>
  );
  // A PV that is Bound or has a pod blocks removal; a Released or Failed one with no pod is a lead to check (as on Reclaim).
  const pvcInUse = pvcs.some((p) => !p.Phase || p.Phase === "Bound" || (p.Pods ?? []).length > 0);
  const pvcLine = (
    <>OpenShift volume {pvcs.map((p, i) => <span key={p.Cluster + p.PV}>{i ? ", " : ""}<Link to={`/ocp${qs({ cluster: p.Cluster, q: p.PV })}`}>{p.Cluster}/{p.Claim || p.PV}</Link>{p.Phase && p.Phase !== "Bound" ? ` (${p.Phase}: no claim bound)` : ""}</span>)}
      {pvcs.some((p) => (p.Pods ?? []).length) && <span className="sub">pods {pvcs.map((p) => (p.Pods ?? []).join(", ")).filter(Boolean).join("; ")}</span>}</>
  );
  const blockers: { k: string; body: ReactNode }[] = [
    ...(ds.length ? [{ k: "ds", body: <>Datastore {ds.map(refName).join(", ")} <span className="muted">on {[...new Set(ds.map((x) => x.split("/")[0]))].join(", ")}</span>{users}</> }] : []),
    ...(rdms.length ? [{ k: "rdm", body: <>RDM of <Refs kind="vm" refs={d.RDMVMRefs} max={3} />{!ds.length && users}</> }] : []),
    ...(pvcInUse ? [{ k: "pvc", body: pvcLine }] : []),
    ...(busy ? [{ k: "io", body: <>Active I/O: {kilo(vmIOPS)} write IOPS from its VMs now</> }] : []),
    // Replication, snapshots, no storage group: what the arrays say, one sentence each.
    ...(d.Delete.Hold ?? []).map((h, i) => ({ k: `hold${i}`, body: <>{h}</> })),
  ];
  // Still masked or mapped although nothing in VMware uses it: say to whom, without a cross.
  const facts: { k: string; body: ReactNode }[] = [
    ...(pvcs.length && !pvcInUse ? [{ k: "pvc", body: <>{pvcLine}. No pod uses it: ask the namespace owner, a Retain PV may hold data on purpose.</> }] : []),
    ...(!ds.length && !rdms.length && d.Hosts > 0 ? [{ k: "hosts", body: <>Masked to {num(d.Hosts)} host{d.Hosts === 1 ? "" : "s"}: <Refs kind="host" refs={d.HostRefs} max={4} /></> }] : []),
    ...(sdcs.length ? [{ k: "sdc", body: <>Mapped to {num(sdcs.length)} SDC{sdcs.length === 1 ? "" : "s"}: {sdcs.slice(0, 4).map((m) => m.SDC).join(", ")}{sdcs.length > 4 ? `, +${sdcs.length - 4}` : ""}</> }] : []),
  ];
  // I/O evidence for a removal: what is read now, and the 30-day idle list on Reclaim for the same object.
  const idleName = pm ? g0 || "" : pf ? pf.Name : na ? na.LUN : "";
  const idleLink = idleName ? <> · <Link to={`/reclaim${qs({ idq: idleName })}#idle`}>Idle for 30 days? (Reclaim)</Link></> : null;
  if (!busy && h) {
    const io = g && g !== vl ? <>I/O: {g.Name} does {kilo(g.IOPS)} IOPS now, for all LUNs in this storage group (per-device numbers are off for this Unisphere, Settings &gt; Sources). <a href="#why">Read LUN latency</a> shows this LUN's last hour.</>
      : g ? <>I/O: {kilo(g.IOPS)} IOPS now on {dev}.</>
      : ps.data?.IOPS != null ? <>I/O: {kilo(ps.data.IOPS)} IOPS now on {dev}.</>
      : <>I/O: no VM writes to it now; the array's own I/O for it is not read.</>;
    facts.push({ k: "io", body: <>{io}{idleLink}</> });
  }
  const passes = [
    ...(ds.length ? [] : ["Not a VMware datastore"]),
    ...(rdms.length ? [] : ["Not an RDM of any VM"]),
    ...(d.OpenShift && !pvcs.length ? ["Not an OpenShift volume"] : []),
  ];
  const cause = ls.find((l) => l.primary);
  const fab = ls.find((l) => l.name === "Fabric" && l.st !== "none");
  const copy = () => { copyText(d.NAA).then((ok) => { if (ok) { setCopied(true); setTimeout(() => setCopied(false), 1200); } }); };
  const tone = (st: string) => (st === "crit" ? "crit" : st === "warn" ? "warn" : "");
  const lf: LunFacts = {
    what: ds.length ? `Datastore ${refName(ds[0])}` : pvcs.length ? `OpenShift volume ${pvcs[0].Claim || pvcs[0].PV}${pvcs.length > 1 ? ` (+${pvcs.length - 1})` : ""}` : pf ? `Volume ${pf.Name}` : `LUN ${dev}`,
    pending: hq.isPending,
    cause: cause?.name, causeWhere: cause?.where.replace(/ \(.*\)$/, ""),
    store: g ? { now: g.Now, normal: g.Normal, st: gst, word: gWord === "Group" ? "Its storage group" : gWord === "LUN" ? "The NetApp LUN" : gWord === "Device" ? "The LUN" : "The volume" }
      : ps.data?.Write != null ? { now: ps.data.Write, normal: pNorm, st: pst, word: "The volume" } : undefined,
    vms: h ? { now: vNow, normal: vNorm, st: vst } : undefined,
    fabric: fab ? { st: fab.st, text: fab.brief ? cap(fab.brief) : `Busiest port ${fab.util ?? fab.now} busy, no errors` } : undefined,
    paths: knownLegs ? { ok: okLegs, all: knownLegs } : undefined,
    sdcs: pf ? sdcs.length : undefined,
    users: { vms: d.VMs, hosts: d.Hosts, pvcs: pvcs.length, ds: ds.length, rdms: rdms.length, podNames: pvcs.flatMap((p) => p.Pods ?? []).join(", "), io: ioSeen, ioGroup: ioState === "group-io" },
    remove: { title: vtitle, tone: vtone },
    hold: (d.Delete.Hold ?? []).length,
    load: g ? [g === vl ? `${kilo(g.IOPS)} IOPS` : `Storage group ${kilo(g.IOPS)} IOPS`, g === vl || h?.IOPSNormal == null ? "" : `normal ${kilo(h.IOPSNormal)}`, ioMixText(g)].filter(Boolean).join(" · ")
      : ps.data?.IOPS != null ? `${kilo(ps.data.IOPS)} IOPS` : h ? `${kilo(vmIOPS)} write IOPS from its VMs (normal ${kilo(vmIOPSNorm)})` : undefined,
    size: d.SizeBytes ? bytes(d.SizeBytes) : undefined,
  };
  // Nothing in VMware uses it (unused, no host, stale RDM, OpenShift only): removal is the question, so answer it first.
  const removeFirst = (!d.VMs || d.RDMNoHosts) && !busy;
  const removal = (
    <section className="pn lun-use" aria-labelledby="h-del">
      <div className="ph"><h2 id="h-del">Can I remove it?</h2><span className={`status ${vtone === "ok" ? "ok" : vtone === "warn" ? "warn" : ""}`}>{vtitle}</span></div>
      <ul className="st-checks">
        {/* The reason says what the ✕ lines below already list; keep it only when there are none. */}
        {!blockers.length && <li>{d.Delete.Reason}</li>}
        {blockers.map((b) => <li key={b.k} className="ck"><b className="crit" aria-label="Blocks removal">✕</b><span>{b.body}</span></li>)}
        {facts.map((b) => <li key={b.k} className="ck"><span className="muted" aria-hidden="true">•</span><span>{b.body}</span></li>)}
        {passes.map((b) => <li key={b} className="ck"><b style={{ color: "var(--ok)" }} aria-label="Clear">✓</b><span>{b}</span></li>)}
        {(d.Delete.Checked ?? []).length > 0 && <li className="note">Checked: {(d.Delete.Checked ?? []).join(", ")}.</li>}
        {(d.Delete.Missing?.length ?? 0) > 0 && <li className="note">Not checked: {(d.Delete.Missing ?? []).join(", ")}.</li>}
      </ul>
      {pm && g0 && <div className="lc-bar"><LiveCheck kind="sg" params={{ Name: g0, Array: pm.Array }} what={`storage group ${g0}`} /></div>}
    </section>
  );
  return (
    <>
      <Crumbs steps={[{ label: "LUNs", to: "/luns" }, ...(pm ? [{ label: arrayLabel(pm.Array), to: arrayHref(pm.Array, undefined, "powermax") }] : na ? [{ label: `NetApp ${na.Cluster}`, to: arrayHref(na.Cluster, undefined, "ontap") }] : pf ? [{ label: `PowerFlex ${pf.System}`, to: arrayHref(pf.System, undefined, "powerflex") }] : d.VAST ? [{ label: `VAST ${d.VAST.Cluster}`, to: objLink("vast-cluster", { cluster: d.VAST.Cluster }) }] : []), { label: pm ? `LUN ${pm.Device}` : pf ? `Volume ${pf.Name}` : na ? `LUN ${na.LUN}` : d.VAST ? `Volume ${d.VAST.Name}` : `LUN ${dev}` }]} />
      {/* One object header on every object page (VM, host, LUN): title, actions on the title line, purpose, labelled fields. */}
      <header className="vmhead lunhead">
        <div className="vmtitle"><h1 className="st-title">{title}</h1></div>
        <div className="vmacts">
          <InvestigateButton req={{ Kind: "lun", Name: d.NAA }} label="Investigate" />
          <AsOfButton />
        </div>
        <Purpose text="Who uses this LUN, why it is slow, and if you can remove it." />
        <div className="st-meta">
          <span className="lun-naa"><span className="mono">{d.NAA}</span>
          <button type="button" className="btn xs" onClick={copy} aria-live="polite" title="Copy the NAA">{copied ? "Copied" : "Copy"}</button></span>
          <span>{[ds.length ? "" : unusedLabel(ioState) || klabel, d.SizeBytes ? bytes(d.SizeBytes) : "", pm?.Name && !ds.some((x) => x.endsWith(`/${pm.Name}`)) ? pm.Name : ""].filter(Boolean).join(" · ")}</span>
          {d.RDMNoHosts && <b className="crit">stale RDM, no host sees it</b>}
          {d.NotRead && <Link className="ent" to={arrayLink(d.NotRead.Array)} title={d.NotRead.Reason}><small>Array</small><b className="warn">{d.NotRead.Array} not read</b></Link>}
          {pm && <Link className="ent" to={arrayHref(pm.Array, "groups", "powermax")} title={`PowerMax ${pm.Array}: its storage groups`}><small>Array</small><b>{arrayLabel(pm.Array)}</b></Link>}
          {pm && <Link className="ent" to={dellPoolHref("powermax", pm.Array, pm.SRP ?? "")} title="The array's storage resource pool: capacity and the busiest groups"><small>SRP</small><b>{pm.SRP || "pool"}</b></Link>}
          {(pm?.StorageGroups ?? []).map((sg) => <Link key={sg} className="ent" to={dellUnitHref("powermax", pm!.Array, sg)} title={`Storage group ${sg}: its numbers, host I/O limit, devices and VMs`}><small>Group</small><b>{sg}</b></Link>)}
          {(pm?.Masking?.Views ?? []).slice(0, 3).map((v) => <Link key={v} className="ent" to={pmaxMViewHref(pm!.Array, v)} title={`Masking view ${v}: which hosts see this group, over which ports`}><small>Masking view</small><b>{v}</b></Link>)}
          {ds.slice(0, 2).map((x) => <Link key={x} className="ent" to={objLink("datastore", { vc: x.slice(0, x.indexOf("/")), name: refName(x) })}><small>Datastore</small><b>{refName(x)}</b></Link>)}
          {pf && <Link className="ent" to={objLink("pflex-system", { system: pf.System })}><small>PowerFlex</small><b>{pf.System}</b></Link>}
          {pf && <Link className="ent" to={dellPoolHref("powerflex", pf.System, pf.Pool)} title={`Pool ${pf.Pool}: rebuild, capacity, the volumes and VMs that share it`}><small>Pool</small><b>{pf.Pool}</b></Link>}
          {pf && <Link className="ent" to={dellUnitHref("powerflex", pf.System, pf.Name)}><small>Volume</small><b>{pf.Name}</b></Link>}
          {na && <Link className="ent" to={objLink("netapp-volume", { cluster: na.Cluster, svm: na.SVM, volume: na.Volume })} title={`Open volume ${na.Volume}: its QoS, numbers, the other LUNs, datastores and VMs in it`}><small>Volume</small><b>{na.Volume}</b></Link>}
          {na?.Aggr && <Link className="ent" to={objLink("netapp-aggr", { cluster: na.Cluster, aggr: na.Aggr })} title={`Open aggregate ${na.Aggr}: how busy it is and who else is on it`}><small>Aggregate</small><b>{na.Aggr}</b></Link>}
          {na?.Node && <Link className="ent" to={objLink("netapp-node", { cluster: na.Cluster, node: na.Node })} title={`Open node ${na.Node}`}><small>Node</small><b>{na.Node}</b></Link>}
          {na && <Link className="ent" to={objLink("netapp-svm", { cluster: na.Cluster, svm: na.SVM })} title={`Open SVM ${na.SVM}`}><small>SVM</small><b>{na.SVM}</b></Link>}
          {(na?.Igroups ?? []).slice(0, 3).map((g) => <Link key={g} className="ent" to={naIgroupHref(na!.Cluster, na!.SVM, g)} title={`Initiator group ${g}: its hosts, its LUNs and the LIFs they reach`}><small>Igroup</small><b>{g}</b></Link>)}
          {d.VAST && <Link className="ent" to={arrayHref(d.VAST.Cluster, "groups", "vast")} title={`VAST cluster ${d.VAST.Cluster}`}><small>VAST</small><b>{d.VAST.Cluster}</b></Link>}
          {d.VAST && <Link className="ent" to={dellUnitHref("vast", d.VAST.Cluster, d.VAST.Name)} title={[d.VAST.View && `subsystem view ${d.VAST.View}`, d.VAST.Tenant && `tenant ${d.VAST.Tenant}`].filter(Boolean).join(", ")}><small>Volume</small><b>{d.VAST.Name}</b></Link>}
          {d.VAST?.Hosts?.length ? <span className="ent static" title={d.VAST.Hosts.map((x) => `${x.Name}${x.ESXi ? " (ESXi)" : ""}`).join(", ")}><small>Mapped to</small><b>{d.VAST.Hosts.length === 1 ? d.VAST.Hosts[0].Name : `${num(d.VAST.Hosts.length)} hosts`}</b></span> : null}
          {pm && <span className="ent static"><small>Unisphere</small><b>{pm.Unisphere}</b></span>}
          <a className="ent" href="#h-del" title="Can I remove it?"><small>Remove?</small><b className={vtone === "ok" ? undefined : vtone}>{vtitle.split(":")[0]}</b></a>
        </div>
      </header>

      {d.NotRead && (
        <div className="pn pb note warn" role="status">
          Array {d.NotRead.Array} is not read ({notReadShort(d.NotRead)}), so its masking, storage groups, replication and size are not known here. This is not an orphan or an unmapped LUN: ESXi or OpenShift uses it. <Link className="more" to={arrayLink(d.NotRead.Array)}>Why it is not read</Link>
        </div>
      )}
      <StaleNote types={["aria", "unisphere", "powerflex", "mds", "kuparashit", ...(pvcs.length || !d.VMs ? ["openshift"] : [])]} arrays={pm ? [pm.Array] : []} systems={pf ? [pf.System] : []}
        switches={legs.map((p) => p.Switch).filter(Boolean)} />
      <LunAnswer f={lf} onWhy={h && g ? "#why" : "#why"} />
      <PathStrip label="This LUN's path, simply" stops={lunStops(lf, pm ? { name: pm.Array, label: pm.Array, title: "PowerMax array" } : pf ? { name: pf.System, label: `PowerFlex ${pf.System}` } : na ? { name: na.Cluster, label: `NetApp ${na.Cluster}` } : null,
        pm ? g0 || "" : pf ? pf.Pool : na ? `${na.SVM}/${na.Volume}` : "", pm ? "Storage group" : pf ? "Pool" : "Volume", dev)} />
      <PageTabs label="About this LUN" first={cause ? "why" : removeFirst ? "remove" : "load"} tabs={[
        { key: "why", label: cause ? "Why slow" : "Latency", ids: ["why", "hurt", "h-lunvms"], badge: cause ? { n: 1, tone: "crit" } : undefined, node: <>
      {hq.isPending && (
        <section className="pn" aria-label="Checking latency by layer" aria-busy="true">
          <div className="ph"><h2>Latency by layer</h2><span className="note">checking…</span></div>
          <div className="pb vmp-sk" role="status">
            <div className="skel" style={{ height: 44, borderRadius: 10 }} />
            {[72, 64, 58, 50].map((w) => <div key={w} className="skel" style={{ height: 18, width: `${w}%` }} />)}
          </div>
        </section>
      )}
      {h && g && (
        <section className="pn" id="why" aria-labelledby="h-why">
          <div className="ph"><h2 id="h-why">{cause ? `Why ${ms(g.Now)}` : "Latency by layer"}</h2><span className="note">vs 4-week normal</span></div>
          <div className={`callout slim st-why ${cause ? "crit" : ls.some((l) => l.st === "warn") ? "warn" : "ok"}`}><p>{why(ls, h, dev)}</p></div>
          <div className="scroll">
            <LayerTable ls={ls}>{pm && <DeviceNow naa={d.NAA} dev={dev} />}</LayerTable>
          </div>
          {gs.data?.Spark?.length ? (
            <div className="lun-trend">
              <small className="note">Group write, last 24 h{grpNormal != null ? `, normal ${ms(grpNormal)}` : ""}</small>
              <Spark points={gs.data.Spark} state={gst} w={1100} h={44} />
            </div>
          ) : null}
          <h3 className="lun-subh" id="h-lunvms">VMs on {dev}<small>{num(h.VMsTotal)}, busiest first</small></h3>
          <VmTable vms={vms} h={h} maxIOPS={maxIOPS} tone={tone} hostRefs={d.HostRefs ?? []} />
        </section>
      )}
      <div id="hurt">{cause && (pm && g0 ? <WhoIsHurting q={{ kind: "sg", array: pm.Array, sg: g0 }} />
        : pf ? <WhoIsHurting q={{ kind: "pf-volume", system: pf.System, volume: pf.Name }} />
        : na ? <WhoIsHurting q={{ kind: "na-lun", cluster: na.Cluster, svm: na.SVM, volume: na.Volume, lun: na.LUN }} /> : null)}</div>
      {h && !g && (
        <section className="pn" id="why" aria-labelledby="h-why">
          <div className="ph"><h2 id="h-why">VMs on it<span className="count">{num(h.VMsTotal)}</span></h2><span className="note">{ps.data?.Write != null ? "VM numbers from Aria" : platform === "netapp" ? "VM numbers from Aria; no LUN numbers from Harvest" : `VM numbers from Aria; ${platform === "powerflex" ? "PowerFlex" : plat ? platformName[plat] : "this array"} latency is not polled`}{fab ? `. Fabric ${verdictText[fab.st].toLowerCase()}, busiest port ${fab.util ?? fab.now}` : ""}</span></div>
          {cause && <div className="callout slim st-why crit"><p>{why(ls, h, dev)}</p></div>}
          <VmTable vms={vms} h={h} maxIOPS={maxIOPS} tone={tone} hostRefs={d.HostRefs ?? []} />
        </section>
      )}

          <ObjLatency naa={d.NAA} platform={pm ? "powermax" : pf ? "powerflex" : na ? "ontap" : ""} system={pm?.Array ?? pf?.System ?? na?.Cluster} />
        </> },
        { key: "load", label: "Load and VMs", node: <>
          <LoadBlock naa={d.NAA} h={h} kind={ds.length ? "datastore" : rdms.length ? "rdm" : "other"} vmRefs={rdms.length && !ds.length ? d.RDMVMRefs : d.VMRefs} />
          {na && !na.NVMe && <NaLunQoS naa={d.NAA} />}
          <LunVMGraphs naa={d.NAA} />
        </> },
        { key: "paths", label: "Paths", ids: ["h-mask"], node: <>
          <TargetPorts ports={h?.TargetPorts} notes={h?.PortNotes} />
          <PathLatencyBlock lun={d.NAA} />
          <NvmePaths params={{ naa: d.NAA }} show={["host", "subsystem"]} title="NVMe paths" note="Each host's NVMe controllers for this namespace. NVMe/TCP paths have no HBA, FI or switch." />
          {legs.length > 0 && h && <Paths na={!!d.NetApp} paths={legs} hostsFrom={h.HostsFrom ?? new Set(legs.map((p) => p.Host)).size} hostsTotal={h.HostsTotal ?? d.Hosts} hostRefs={d.HostRefs ?? []} alua={aluaLine(h.ALUA)} />}
          {legs.length > 0 && platform !== "powerflex" && !d.VAST && <LunPathIO naa={naa} hostRefs={d.HostRefs ?? []} />}
        </> },
        { key: "remove", label: "Can I remove it?", ids: ["h-del"], node: removal },
        { key: "log", label: "Notes and changes", node: <>
          <TeamNotes q={notesQuery([...(pm?.StorageGroups ?? []), pm?.Array, pm?.Device, pf?.System, pf?.Name, na?.Cluster, na?.Volume, na?.LUN, "LUN removal", d.Delete.Verdict.replace(/_/g, " ")])} />
          {platform === "netapp" && <OntapEvents naa={naa} />}
          <LogEvents params={{ naa }} title="Host logs for this LUN" what="this LUN" />
          <PathChanges related={`lun:${naa}`} what="this LUN" />
        </> },
      ]} />
    </>
  );
}

function Refs({ kind, refs, max }: { kind: string; refs: string[] | null; max: number }) {
  const r = refs ?? [];
  if (!r.length) return <span className="muted">none</span>;
  return <>{r.slice(0, max).map((x, i) => <span key={x}>{i ? ", " : ""}<Link to={refLink(kind, x)}>{refName(x)}</Link></span>)}{r.length > max ? `, +${num(r.length - max)}` : ""}</>;
}

/** A number tile while LUN health loads. */

/** The page while the LUN loads: its NAA at once, tiles and panels as placeholders. */
function LunSkeleton({ naa }: { naa: string }) {
  return (
    <div role="status" aria-busy="true" aria-label={`Loading ${naa}`} style={{ display: "contents" }}>
      <div className="st-head" style={{ flexDirection: "column", alignItems: "stretch", gap: 8 }}>
        <h1 className="st-title"><span className="skel" style={{ width: 220, height: 30, borderRadius: 8 }} /></h1>
        <div className="st-meta"><span className="mono">{naa}</span></div>
      </div>
      <section className="ans pending" aria-hidden="true"><div className="ans-main"><span className="ans-mark pending" /><div className="ans-text"><p className="ans-head">Checking…</p></div></div></section>
      <section className="pn" aria-hidden="true"><div className="pb vmp-sk"><div className="skel" style={{ height: 44, borderRadius: 10 }} />{[72, 64, 58].map((w) => <div key={w} className="skel" style={{ height: 18, width: `${w}%` }} />)}</div></section>
      <section className="pn" aria-hidden="true"><div className="pb"><div className="skel" style={{ height: 120, borderRadius: 10 }} /></div></section>
    </div>
  );
}
