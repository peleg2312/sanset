import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { settingChanges, useVmRises } from "../components/VmRises";
import { hhmm } from "../components/ChangeChart";
import { smooth } from "../base";
import { api, arrayLabel, arrayLink, enc, fmtDateTime, fmtTime, num, qs, serialsShort, type Change, type Diagnosis, type DiagHop, type HopHealth, type IncidentsResp, type VMDetail } from "../api";
import { Answer, worst, type Check, type Stop, type Tone } from "../components/Answer";
import { Plain, Term } from "../components/Term";
import type { Disk, Problem } from "../components/SanPath";
import { faultGroup, storageStopTone } from "../coldstart";
import { isNamespace } from "../vmds";
import { objLink, type ObjPageResp, type ObjVerdict } from "../data/objects";
import { ageText, useFreshness } from "../components/Stale";
import { plainCause, plainSpeed, teamName, type Team } from "../plain";

// The VM page's plain-language answer and simple path, for people who are not storage experts.
// Everything here is read from data the page already has (VM, hop health, diagnosis, changes).

const hopTone: Record<DiagHop["Status"], Tone> = { cause: "crit", suspect: "warn", confirms: "warn", ok: "ok", nodata: "none" };

/** Which plain stop a diagnosis step belongs to. */
const stopOf: Record<string, "host" | "net" | "array" | "storage"> = {
  vm: "host", "host-mp": "host", log: "host",
  "host-esx": "host", // ESXi DAVG/KAVG from Aria
  "host-port": "net", "array-port": "net", flows: "net", fi: "net",
  fe: "array", pool: "array", "na-node": "array", "pf-pool": "array", "pf-disk": "array",
  group: "storage", "pf-volume": "storage", "na-lun": "storage", "na-where": "storage", "na-events": "storage",
};

const storageKeys = new Set(Object.keys(stopOf).filter((k) => stopOf[k] === "storage"));

function stopTone(dg: Diagnosis | undefined, stop: string): Tone {
  if (!dg) return "pending";
  const hops = dg.Hops.filter((h) => (stopOf[h.Key] ?? "") === stop);
  if (!hops.length) return "none";
  // A step fed by a stale source (its Unisphere not answering) is not ticked: grey unless something is off.
  const old = (h: DiagHop) => !!h.Stale && (h.Status === "ok" || h.Status === "confirms");
  const w = worst(...hops.map((h) => (old(h) ? "none" : hopTone[h.Status])));
  return w === "ok" && hops.some(old) ? "none" : w;
}

/** The slow limit the chart shades above: the larger of the fixed limit and 2x its normal. */
export function slowLimit(h?: HopHealth): number | undefined {
  if (!h) return undefined;
  const n = h.Write.Normal ?? 0;
  return Math.max(h.SlowMs, n * h.SlowRatio);
}

const short = (host: string) => host.split(".")[0];
const fmtMs = (v: number) => (v < 10 ? `${Math.round(v * 10) / 10} ms` : `${Math.round(v)} ms`);

/** A path problem in plain words: what it means for the VM, and who fixes it. */
function plainRisk(p: Problem, host: string): { what: string; team: Team; todo: string } {
  if (p.at.startsWith("hba:")) return { what: `One of ${short(host)}'s storage network cards (HBA) is not connected. The VM runs on the other one only: if that fails too, the VM loses its disks.`, team: "san", todo: "Ask the SAN network team to check the HBA and its switch port." };
  if (p.at.startsWith("zone:")) return { what: "One of the host's storage network cards (HBA) is not allowed to reach the array (no zone on the switch). The VM has one route to its disks instead of two.", team: "san", todo: "Ask the SAN network team to zone the HBA to the array." };
  if (p.at.startsWith("pg:")) return { what: "One of the host's routes reaches array ports that are not allowed for these disks. The VM has fewer routes than it should.", team: "storage", todo: "Ask the storage team to fix the port group or the zoning." };
  // dev: is also a slow PowerFlex volume or NetApp LUN ("writes in 9 ms"): only "does not see" is a masking problem.
  if (p.at.startsWith("dev:") && p.text.includes("does not see")) return { what: "The host cannot see one of the VM's disks on some of its routes.", team: "storage", todo: "Ask the storage team to check masking; then rescan the host." };
  if (p.at.startsWith("fi:")) return { what: `The UCS fabric interconnect on one of its routes has a problem (${p.title}). The host's I/O on that side can be slower, or rely on the other side only.`, team: "san", todo: "Ask the SAN/UCS team to check the FI uplinks, their port-channel and the MDS ports they land on." };
  if (p.at.startsWith("port:")) return { what: `A SAN switch port on its path has errors (${p.title}).`, team: "san", todo: "Ask the SAN network team to check the port, cable and optic." };
  return { what: `${p.title}: ${p.text}`, team: "storage", todo: "Open the full SAN path below." };
}

/** The object the verdict blames, by name with a link to its page, and the word its open incident would carry. */
export type Culprit = { name: string; to?: string; key: string };

export function culpritOf(dg: Diagnosis | undefined, d: VMDetail, vc: string, disks: Disk[]): Culprit | undefined {
  const v = dg?.Verdict;
  if (!dg || v?.State !== "cause") return undefined;
  const items = dg.Hops.find((h) => h.Key === v.Layer)?.Items ?? [];
  const it = items.find((i) => i.Status === "bad") ?? items.find((i) => i.Status === "warn") ?? items[0];
  const one = (xs: string[]) => { const u = [...new Set(xs.filter(Boolean))]; return u.length === 1 ? u[0] : ""; };
  const L = v.Layer;
  if (L === "host-esx") return d.Host ? { name: `ESXi host ${short(d.Host)}`, to: `/hosts/${enc(vc)}/${enc(d.Host)}`, key: d.Host } : undefined;
  if (L === "vm" || L === "host-mp" || L === "log") return d.Host ? { name: `ESXi host ${short(d.Host)}`, to: `/hosts/${enc(vc)}/${enc(d.Host)}`, key: d.Host } : undefined;
  if (L === "host-port" || L === "array-port" || L === "flows" || L === "fi") {
    if (!it) return undefined;
    return { name: `${L === "fi" ? "" : "Switch port "}${it.Name}`, to: it.Link && !it.Link.startsWith("#") ? it.Link : undefined, key: it.Name.split(" ").find((w) => /^(mds|ucs)/.test(w)) ?? it.Name.split(" ")[0] };
  }
  if (L.startsWith("pf-")) {
    const sys = one(disks.map((x) => x.pfSystem));
    if (!sys) return undefined;
    const pool = one(disks.map((x) => x.pfPool));
    return { name: L === "pf-volume" && it ? `PowerFlex volume ${it.Name} on ${sys}` : pool ? `Pool ${pool} on PowerFlex ${sys}` : `PowerFlex ${sys}`, to: arrayLink(sys, "powerflex"), key: sys };
  }
  if (L.startsWith("na-")) {
    // The LUN step names its cluster, SVM and volume ("NetApp ntap-11, SVM svm_san1, volume vol_san_0000"),
    // also when the VM's paths carry no NetApp mapping.
    const m = /NetApp (\S+), SVM (\S+), volume (\S+)/.exec(dg.Hops.find((h) => h.Key === "na-lun")?.Items?.find((i) => i.Status === "bad")?.Sub
      ?? dg.Hops.find((h) => h.Key === "na-lun")?.Items?.[0]?.Sub ?? "");
    const cl = m?.[1] ?? one(disks.map((x) => x.na?.Cluster ?? ""));
    if (!cl) return undefined;
    const svm = m?.[2] ?? one(disks.map((x) => x.na?.SVM ?? ""));
    const vol = m?.[3] ?? one(disks.map((x) => x.na?.Volume ?? ""));
    if (L === "na-node" && it) return { name: `NetApp node ${it.Name}`, to: objLink("netapp-node", { cluster: cl, node: it.Name }), key: cl };
    const node = one(disks.map((x) => x.na?.Node ?? ""));
    if (node && /^na-(cpu|fcp)/.test(v.Case ?? "")) return { name: `NetApp node ${node}`, to: objLink("netapp-node", { cluster: cl, node }), key: cl };
    // Aggregate causes (headroom, disks, a noisy neighbour): the aggregate page names who else is on it and the busiest VM.
    const aggr = one(disks.map((x) => x.na?.Aggr ?? ""));
    if (aggr && /^na-(aggr|disk|neighbour|back-to-back|slow-disk|snapmirror)/.test(v.Case ?? "")) return { name: `Aggregate ${aggr} on NetApp ${cl}`, to: objLink("netapp-aggr", { cluster: cl, aggr }), key: cl };
    return vol ? { name: `Volume ${vol} on NetApp ${cl}`, to: svm ? objLink("netapp-volume", { cluster: cl, svm, volume: vol }) : arrayLink(cl, "ontap"), key: cl } : { name: `NetApp ${cl}`, to: arrayLink(cl, "ontap"), key: cl };
  }
  // PowerMax: the serial from the step (group link, director sub line), else the VM's one array.
  const serial = /(\d{9,})/.exec(`${it?.Link ?? ""} ${it?.Sub ?? ""}`)?.[1] ?? one(disks.filter((x) => x.platform === "powermax").map((x) => x.array));
  if (!serial) return undefined;
  if (L === "group" && it) return { name: `Storage group ${it.Name} on ${arrayLabel(serial)}`, to: it.Link || `/luns${qs({ group: `${serial}/${it.Name}` })}`, key: serial };
  if (L === "fe" && it) return { name: `Front end ${it.Name.split(":")[0]} on ${arrayLabel(serial)}`, to: arrayLink(serial), key: serial };
  return { name: arrayLabel(serial), to: arrayLink(serial), key: serial };
}

/** The open incident for the culprit: SANset groups slow VMs by cause, so the team may already be on it. */
function useCulpritIncident(c: Culprit | undefined) {
  const q = useQuery({
    queryKey: ["incidents", "culprit", c?.key ?? ""],
    queryFn: ({ signal }) => api<IncidentsResp>(`/api/incidents${qs({ state: "open", q: c!.key, sort: "-blast", limit: 5 })}`, signal),
    enabled: !!c?.key, retry: false, staleTime: 60_000,
  });
  const rows = q.data?.Incidents ?? [];
  return rows.find((r) => r.Element.endsWith(c?.key ?? "\u0000") || r.Element.includes(`${c?.key}/`)) ?? rows[0];
}

export function VmAnswer({ d, dg, dgPending, hops, hopsPending, noAria, vmSt, top, topLink, disks, hbas, upHBAs, unknownHBAs = 0, fabrics, noSwitches, pathBad, recent, chgPending, chgFrom, issues, problems, open }: {
  d: VMDetail; dg?: Diagnosis; dgPending: boolean; hops?: HopHealth; hopsPending: boolean; noAria: boolean;
  vmSt: "crit" | "warn" | "ok" | "none"; top?: Problem; topLink?: { to: string; label: string };
  disks: Disk[]; hbas: number; upHBAs: number; unknownHBAs?: number; fabrics: string[]; noSwitches: boolean; pathBad: boolean;
  recent: Change[]; chgPending?: boolean; chgFrom?: string; issues: number; problems: number; open: (tab: string) => void;
}) {
  const name = d.Name;
  const rises = useVmRises(d.VC, d.Name);
  const w = hops?.Write;
  // Writes, and reads too where they matter (slow, off their normal, or well over writes): a VM that is
  // slow on reads only must not read "as usual" from its write number.
  const speed = vmSpeedText(w, hops?.Read, !!dg?.VM.SlowRead);
  const slow = !!dg?.VM.Slow || vmSt === "crit";
  const v = dg?.Verdict;
  const culprit = slow ? culpritOf(dg, d, dg?.VC ?? "", disks) : undefined;
  const inc = useCulpritIncident(culprit);
  const onIt = useObjVerdict(culprit?.to);
  // The Aria that reports this VM's vCenter, when it is stale or never answered:
  // "no speed data yet" read as a new VM, not as Aria being down.
  const fresh = useFreshness().data;
  const ariaSrc = fresh?.Sources.find((s) => s.Type === "aria" && s.Name === fresh.Aria?.[d.VC]);
  const ariaDown = ariaSrc?.Stale
    ? `No speed data: Aria ${ariaSrc.Name} ${ariaSrc.AgeSeconds != null ? `has sent nothing new for ${ageText(ariaSrc.AgeSeconds)}` : "has never answered"}${ariaSrc.Reason ? ` (${ariaSrc.Reason})` : ""}`
    : "";

  // The checks: one line each, so nothing important hides in the specialist tabs.
  const checks: Check[] = [];
  checks.push({
    k: "speed", label: "Speed now", tone: hopsPending ? "pending" : vmSt,
    text: hopsPending ? "checking…" : w?.Now != null ? <>Disks answer{/^(reads|writes) /.test(speed) ? ": " : " in "}{speed}</> : noAria ? "No speed data: Aria is not set up" : ariaDown || "Aria has no samples for it (powered off, a template, or just added)",
    onOpen: () => open("why"), open: "Why",
  });
  // Writes and reads: a VM slow on reads only must not read "1.4 ms at its worst" next to 14 ms reads now.
  const wPeak = dg?.VM.WritePeak ?? null, rPeak = dg?.VM.ReadPeak ?? null;
  const readWorse = rPeak != null && (wPeak == null || rPeak > wPeak);
  const peak = readWorse ? rPeak : wPeak;
  const lim = slowLimit(hops);
  checks.push({
    k: "peak", label: "Worst in 24 h", tone: dgPending ? "pending" : peak == null ? "none" : lim != null && peak >= lim ? "warn" : "ok",
    text: dgPending ? "checking…" : peak == null ? "not known" : <span title="Aria's 5-minute samples. The chart's 20 s peak line runs higher.">{fmtMs(peak)} {rPeak != null ? (readWorse ? "per read " : "per write ") : ""}at its worst (5-min average){lim != null && peak >= lim ? ", over the slow limit" : ""}</span>,
  });
  const ip = disks.some((x) => x.ip);
  const fcFabrics = fabrics.length;
  checks.push({
    k: "redundancy", label: "Backup routes", tone: hbas === 0 ? (ip ? "ok" : "none") : pathBad || upHBAs < hbas ? "crit" : noSwitches || unknownHBAs > 0 ? "warn" : fcFabrics >= 2 ? "ok" : "warn",
    text: hbas === 0 ? (ip ? "PowerFlex over the IP network (no SAN switches)" : !d.Host && d.Datastore ? "Not known: the inventory names no host for this VM" : "No storage route in the inventory")
      : noSwitches ? <>{upHBAs} of {hbas} <Term k="hba">HBAs</Term> up; logins not known</>
        // A switch is unread: an HBA seen on no switch may be logged in there, so "no backup route" would be a guess.
        : unknownHBAs > 0 && fcFabrics < 2 ? <>{upHBAs - unknownHBAs} of {hbas} <Term k="hba">HBAs</Term> logged in{fcFabrics === 1 ? ` on fabric ${fabrics[0]}` : ""}; {unknownHBAs} login not known (a switch is unread)</>
        : fcFabrics >= 2 && upHBAs === hbas ? <>{upHBAs} of {hbas} <Term k="hba">HBAs</Term> up, on both <Term k="fabric">fabrics</Term></>
          : <>{upHBAs} of {hbas} <Term k="hba">HBAs</Term> up{fcFabrics === 1 ? `, fabric ${fabrics[0]} only: no backup route` : ""}</>,
    onOpen: () => open("path"), open: "Path",
  });
  const blind = disks.filter((x) => x.seen < x.paths);
  const lost = disks.filter((x) => x.seen === 0);
  checks.push({
    k: "disks", label: "Disks visible", tone: lost.length ? "crit" : blind.length ? "warn" : disks.length ? "ok" : "none",
    text: lost.length ? `The host does not see ${lost.length} of its ${disks.length} disks`
      : blind.length ? `${blind.length} of ${disks.length} disks missing on some routes`
        : disks.length === 1 ? "The host sees its disk" : disks.length ? `The host sees all ${disks.length} disks` : !d.Host && d.Datastore ? `Not known: no host in the inventory (datastore ${d.Datastore})` : "No SAN disks",
    onOpen: () => open("disks"), open: "Disks",
  });
  // Settings someone changed (QoS policy, host I/O limit, queue depth, path policy) come from "What changed", not
  // the inventory history: without them this line said "Nothing changed" right above "Setting changed at 14:50".
  const cfg = settingChanges(rises.data);
  const cfgAt = cfg.length ? Math.max(...cfg.map((c) => c.Since)) : 0;
  checks.push({
    k: "changes", label: "Changes, 24 h", tone: chgPending ? "pending" : (recent.length || cfg.length) && slow ? "warn" : chgFrom && !cfg.length ? "none" : "ok",
    // History younger than 24 h: "nothing changed" only covers the time since, so no green tick for the whole day.
    text: chgPending ? "checking…" : recent.length ? `${recent.length} change${recent.length > 1 ? "s" : ""} on its path, last at ${fmtTime(recent[0].At)}${cfg.length ? `, and ${cfg.length} setting${cfg.length > 1 ? "s" : ""} changed` : ""}${slow ? ": could be related" : ""}`
      : cfg.length ? `${cfg.length} setting${cfg.length > 1 ? "s" : ""} changed on its path, last at ${hhmm(cfgAt)}${slow ? ": could be related" : ""}`
      : chgFrom ? `Nothing on its path since ${fmtDateTime(chgFrom)} (history starts then)` : "Nothing changed on its path",
    onOpen: recent.length ? () => open("changes") : cfg.length ? () => document.getElementById("vm-rises")?.scrollIntoView({ behavior: smooth() }) : undefined, open: "See",
  });
  checks.push({
    k: "setup", label: "Setup", tone: issues ? "warn" : problems ? "warn" : "ok",
    text: issues ? `${issues} setup finding${issues > 1 ? "s" : ""} in the inventory` : problems ? `${problems} thing${problems > 1 ? "s" : ""} to look at on the path` : "No setup problems found",
    onOpen: issues ? () => open("issues") : problems ? () => open("path") : undefined, open: "See",
  });

  if (hopsPending || dgPending) return <Answer tone="pending" headline={`Checking ${name}…`} checks={checks} />;

  const lines: { label: string; body: ReactNode }[] = [];
  let tone: Tone;
  let headline: ReactNode;
  if (slow) {
    tone = "crit";
    if (v?.State === "cause") {
      const pc = plainCause(v.Case, v.Layer);
      headline = <>{name} is slow right now. {pc.what}</>;
      lines.push({ label: "Speed", body: speed || "–" });
      if (culprit) lines.push({ label: "Where", body: culprit.to ? <Link to={culprit.to}>{culprit.name}</Link> : culprit.name });
      // What is wrong on that object, in its own page's words (QoS or I/O limit and how close it is, rebuild, noisy neighbour).
      if (onIt && culprit?.to) lines.push({ label: "The problem", body: <span className={onIt.Tone === "crit" ? "ans-prob crit" : "ans-prob"}>{onIt.Title.replace(/^(Not normal|Worth a look): /, "")}{onIt.Lines?.[1] ? <span className="muted"> {onIt.Lines[1].Text}</span> : null} <Link to={culprit.to}>Open it</Link></span> });
      lines.push({ label: "Who can fix it", body: teamName[pc.team] });
      lines.push({ label: "What to do", body: pc.todo });
      if (inc) lines.push({ label: "Incident", body: <><Link to={`/incidents/${enc(inc.ID)}`}>{serialsShort(inc.Title)}</Link>{inc.VMs > 1 ? <span className="muted">{` · ${num(inc.VMs)} VMs`}</span> : null}</> });
      lines.push({ label: "In SAN terms", body: <span className="ans-tech"><Plain text={v.Title} /> <button type="button" className="linkish" onClick={() => open("why")}>Step by step</button></span> });
    } else if (dg?.ArrayUnread) {
      headline = <>{name} is slow right now. {dg.ArrayWhy ? "Its array's numbers cannot be read" : "Its array is not measured yet"}, so SANset cannot tell the storage from the host.</>;
      lines.push({ label: "Speed", body: speed || "–" });
      lines.push({ label: "What to do", body: dg.ArrayWhy ? "Read this VM's LUN latency on the array itself; ask the team to send the LUN serial from Harvest." : "Wait a few minutes for the array's numbers, or read this VM's LUN latency on the array itself." });
    } else if (v?.State === "nodata" || dg?.Hops.some((h) => h.Status === "suspect" || h.Status === "cause")) {
      // The latency chart says slow, but the step-by-step check has no latency for it yet (Aria's first
      // samples, a cached answer) or it names no cause: never "the path looks fine" while a step is off.
      headline = <>{name} is slow right now. SANset has not tied it to one cause yet.</>;
      lines.push({ label: "Speed", body: speed || "–" });
      if (v?.Also?.length) lines.push({ label: "Off on its path", body: <Plain text={v.Also.join("; ")} /> });
      lines.push({ label: "What to do", body: <>Read the steps one by one; this check refreshes within a minute. <button type="button" className="linkish" onClick={() => open("why")}>Step by step</button></> });
    } else {
      headline = <>{name} is slow right now, and the storage path looks fine.</>;
      lines.push({ label: "Speed", body: speed || "–" });
      lines.push({ label: "Who can fix it", body: teamName.app });
      lines.push({ label: "What to do", body: "Check the app and the guest OS first. Every storage step SANset can read is within its normal." });
    }
    if (top && pathBad) lines.push({ label: "Also", body: plainRisk(top, d.Host).what });
  } else if (top && (pathBad || top.state === "crit")) {
    const r = plainRisk(top, d.Host);
    tone = "warn";
    headline = <>{name} works, but it is at risk.</>;
    lines.push({ label: "What is wrong", body: r.what });
    lines.push({ label: "Who can fix it", body: teamName[r.team] });
    lines.push({ label: "What to do", body: <>{r.todo}{topLink ? <> <Link to={topLink.to}>{topLink.label}</Link></> : null}</> });
  } else if (w?.Now == null && hops?.Read?.Now == null) {
    tone = "none";
    headline = noAria ? <>SANset cannot tell how fast {name} is: Aria is not set up.</> : <>No speed data for {name}: Aria has no samples for it. It may be powered off, a template, or just added.</>;
    lines.push({ label: "What it means", body: "The storage path is checked below, but not the VM's own speed." });
  } else if (dg?.Stale?.length) {
    // Its array's numbers are old (Unisphere not answering): a hung Unisphere in an outage is exactly when
    // the array may be the problem, so no green verdict on them.
    tone = "none";
    headline = <>{name} is not slow from the VM side, but SANset cannot say its storage is fine: the array's numbers are old.</>;
    lines.push({ label: "Speed", body: speed });
    lines.push({ label: "Old numbers", body: dg.Stale.join("; ") });
    lines.push({ label: "What to do", body: "If users say it is slow, read the array on Unisphere itself. This answer updates within a minute of the source answering again." });
  } else if (vmSt === "warn" || problems > 0 || issues > 0) {
    tone = "warn";
    headline = vmSt === "warn" ? <>{name} is a bit slower than usual, not slow.</> : <>{name} is working normally. A few things to look at.</>;
    lines.push({ label: "Speed", body: speed });
  } else {
    tone = "ok";
    headline = <>{name} is working normally.</>;
    lines.push({ label: "Speed", body: speed });
    lines.push({ label: "What to do", body: dg?.ArrayUnread ? (dg.ArrayWhy ? "Nothing now. Its array's numbers cannot be read, so the storage side is not measured." : "Nothing now. Its array's numbers are not in yet, so the storage side is not measured.") : "Nothing. If users say it is slow, the cause is likely inside the VM or the app." });
  }
  if (dg?.ArrayUnread) lines.push({ label: "Storage", body: dg.ArrayWhy || "Not measured yet: the first array pull lands within minutes of a start." });
  return <Answer tone={tone} headline={headline} lines={lines} checks={checks} />;
}

type Lat = { Now: number | null; Normal: number | null } | undefined;

/** Reads matter next to writes: slow, 1.5 times their normal or more, or 1.5 times the writes (and 1 ms or more). */
export function readMatters(r: Lat, writeNow: number | null | undefined, slowRead: boolean): boolean {
  if (r?.Now == null) return false;
  if (slowRead) return true;
  if (r.Normal != null && r.Normal > 0 && r.Now / r.Normal >= 1.5 && r.Now >= 1) return true;
  return writeNow != null && r.Now >= 1 && r.Now >= 1.5 * writeNow;
}

/** "0.8 ms, as usual (1 ms)", with reads named next to writes where they matter. */
export function vmSpeedText(w: Lat, r: Lat, slowRead: boolean): string {
  const ws = plainSpeed(w?.Now, w?.Normal);
  // Reads are always named when read: a summary with writes only hid them (both are what the VM feels).
  if (r?.Now == null && !readMatters(r, w?.Now, slowRead)) return ws;
  const rs = plainSpeed(r?.Now, r?.Normal);
  if (!ws) return `reads ${rs}`;
  return slowRead ? `reads ${rs}; writes ${ws}` : `writes ${ws}; reads ${rs}`;
}

/** The simple path: VM, ESXi host, SAN network (fabric A and B), array, storage. */
export function vmStops(d: VMDetail, vc: string, disks: Disk[], plats: string[], fabrics: string[], hbas: number, upHBAs: number,
  fc: VMDetail["Paths"], dg: Diagnosis | undefined, vmSt: "crit" | "warn" | "ok" | "none", pending: boolean, openPath: () => void,
  groupSize?: (array: string, group: string) => number | undefined): Stop[] {
  const stops: Stop[] = [];
  const t = (k: string): Tone => (pending ? "pending" : stopTone(dg, k));
  const w = dg?.VM.WriteNow, r = dg?.VM.ReadNow;
  const readsToo = r != null; // writes and reads both, whenever reads were read
  stops.push({ key: "vm", title: "VM", name: d.Name, sub: w != null ? `${fmtMs(w)} per write${readsToo ? `, ${fmtMs(r)} per read` : ""}` : r != null ? `${fmtMs(r)} per read` : "no speed data", tone: pending ? "pending" : vmSt });
  stops.push({ key: "host", title: "ESXi host", term: "esxi", name: short(d.Host), sub: d.Cluster, tone: t("host"), to: `/hosts/${enc(vc)}/${enc(d.Host)}` });
  const ip = disks.some((x) => x.ip);
  if (hbas > 0) {
    const rows = fc ?? [];
    const all = [...new Set(rows.map((p) => p.Fabric || p.FISide).filter(Boolean))].sort();
    const lanes = all.map((f) => {
      const mine = new Set(rows.filter((p) => (p.Fabric || p.FISide) === f).map((p) => p.WWPN));
      const up = new Set(rows.filter((p) => (p.Fabric || p.FISide) === f && p.HostSeesLUN && p.Switch).map((p) => p.WWPN));
      // HBAs seen on no switch while a switch is unread: not known, not down.
      const unk = new Set(rows.filter((p) => (p.Fabric || p.FISide) === f && !p.Switch && p.FabricPolled === false).map((p) => p.WWPN));
      if (up.size === 0 && unk.size > 0) return { label: f, tone: "warn" as Tone, text: "login not known" };
      return { label: f, tone: (up.size === 0 ? "crit" : up.size < mine.size ? "warn" : "ok") as Tone, text: up.size === 0 ? "down" : up.size < mine.size ? `${up.size} of ${mine.size} up` : "up" };
    });
    const laneTone = worst(...lanes.map((l) => l.tone));
    const fiHop = dg?.Hops.find((h) => h.Key === "fi" && (h.Status === "cause" || h.Status === "suspect"));
    stops.push({
      key: "net", title: "SAN network", term: "san", name: all.length >= 2 ? `Fabric ${all.join(" + ")}` : all.length ? `Fabric ${all[0]} only` : "not connected",
      sub: fiHop ? `UCS ${fiHop.Why}` : undefined,
      lanes, tone: pending ? "pending" : worst(t("net") === "none" ? "ok" : t("net"), laneTone, upHBAs < hbas || fabrics.length < 2 ? "warn" : "ok"), onOpen: openPath,
    });
  } else if (ip) {
    stops.push({ key: "net", title: "IP network", term: "sdc", name: "PowerFlex SDC", sub: "no SAN switches", tone: t("net") === "none" ? "ok" : t("net"), onOpen: openPath });
  }
  const arrays = [...new Set(disks.map((x) => (x.platform === "powerflex" ? x.pfSystem : x.platform === "netapp" ? x.na?.Cluster ?? "" : x.array)).filter(Boolean))];
  if (arrays.length) {
    stops.push({ key: "array", title: plats.length === 1 ? `${plats[0]} array` : "Arrays", name: arrays.length === 1 ? (plats.length === 1 ? arrays[0] : arrayLabel(arrays[0])) : `${arrays.length} arrays`,
      sub: arrays.length === 1 ? undefined : arrays.map(arrayLabel).join(", "), tone: t("array"), to: arrays.length === 1 ? arrayLink(arrays[0]) : undefined,
      // Several arrays: each name opens its own array page.
      links: arrays.length > 1 ? arrays.map((a) => {
        const x = disks.find((y) => (y.platform === "powerflex" ? y.pfSystem : y.platform === "netapp" ? y.na?.Cluster : y.array) === a);
        return { label: arrayLabel(a), to: arrayLink(a, x?.platform === "netapp" ? "ontap" : x?.platform) };
      }) : undefined });
  }
  const groupOf = (x: (typeof disks)[number]) => (x.platform === "powerflex" ? x.pfPool : x.platform === "netapp" ? x.na?.Volume ?? "" : x.group) ?? "";
  const groupHref = (x: (typeof disks)[number]) => x.platform === "powerflex" ? objLink("pflex-pool", { system: x.pfSystem, pool: x.pfPool })
    : x.platform === "netapp" ? objLink("netapp-volume", { cluster: x.na?.Cluster, svm: x.na?.SVM, volume: x.na?.Volume })
    : objLink("pmax-sg", { array: x.array, sg: x.group });
  const groups = [...new Set(disks.map(groupOf).filter(Boolean))];
  // No numbers for its storage yet (array not pulled yet): grey "not measured yet", never a green tick.
  const sst = storageStopTone(t("storage"), dg?.ArrayUnread, pending);
  if (disks.length) {
    const one = plats.length === 1 ? plats[0] : "";
    const what = one === "PowerFlex" ? "Pool" : one === "NetApp" ? "Volume" : one === "PowerMax" ? "Storage group" : "Storage";
    const home = disks.find((x) => x.via === "datastore");
    // The stop opens the group's own page (storage group, NetApp volume, PowerFlex pool), not a LUN page.
    // It leads with the group the diagnosis blames (a red card never names a healthy group first:
    // the na-throttle case VM's cause is the NetApp volume at its QoS limit, not its PowerMax home group), else the
    // home disk's group; "and N more" for the rest.
    const blamed = pending ? "" : faultGroup(dg?.Hops, storageKeys, groups);
    const first = (blamed ? disks.find((x) => groupOf(x) === blamed) : undefined)
      ?? disks.find((x) => x.via === "datastore" && groupOf(x)) ?? disks.find((x) => groupOf(x));
    const gName = first ? groupOf(first) : "";
    const more = groups.length - 1;
    stops.push({ key: "storage", title: what, term: one === "PowerMax" ? "sg" : one === "NetApp" ? "volume" : undefined,
      name: gName ? (more > 0 ? `${gName} and ${more} more` : gName) : `${disks.length} ${disks.every(isNamespace) ? "namespace" : "LUN"}${disks.length > 1 ? "s" : ""}`,
      sub: sst.unread ? "not measured yet" : `${groupSub(disks, first, gName, groupOf, groupSize)}${disks.some((x) => x.via === "rdm") ? `, ${disks.filter((x) => x.via === "rdm").length} RDM` : ""}`,
      tone: sst.tone, to: first ? groupHref(first) : home ? `/luns/${enc(home.naa)}` : undefined, onOpen: first || home ? undefined : openPath });
  }
  return stops;
}


/** The verdict of the object page the cause points at (/o/...): its limit, its rebuild, its noisy neighbour. */
function useObjVerdict(to?: string): ObjVerdict | undefined {
  const obj = to?.startsWith("/o/") ? to : undefined;
  const q = useQuery({
    queryKey: ["objverdict", obj],
    queryFn: ({ signal }) => api<ObjPageResp>(`/api${obj!.replace(/^\/o\//, "/obj/")}&range=1h`, signal),
    enabled: !!obj, retry: false, staleTime: 60_000,
  });
  const v = q.data?.Verdict;
  return v && v.Tone !== "ok" && v.Tone !== "unknown" ? v : undefined;
}

/** The storage stop's line: "1 of its 29 devices" when the group's size is known (a PowerMax storage group),
 *  so one VM disk is not read as the group's only device; else the VM's disk count. */
export function groupSub<D extends { platform: string; array: string }>(disks: D[], first: D | undefined, gName: string, groupOf: (x: D) => string,
  groupSize?: (array: string, group: string) => number | undefined): string {
  const n = first && gName && first.platform === "powermax" ? groupSize?.(first.array, gName) : undefined;
  if (n && n > 0) {
    const mine = disks.filter((x) => groupOf(x) === gName).length;
    return `${mine} of its ${n} device${n > 1 ? "s" : ""}`;
  }
  return `${disks.length} disk${disks.length > 1 ? "s" : ""}`;
}
