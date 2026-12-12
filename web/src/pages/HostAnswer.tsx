import { Answer, worst, type Check, type Stop, type Tone } from "../components/Answer";
import { Term } from "../components/Term";
import type { ReactNode } from "react";
import { arrayLink, num, type HostESXi } from "../api";
import { teamName } from "../plain";

// The ESXi host page's plain-language answer and simple path, for people who are not storage experts.

const short = (h: string) => h.split(".")[0];

export function HostAnswer({ name, known, hbas, working, unknown = 0, unknownWhy = "", fabrics, lost, blind, used, luns, vms, fcVMs, broken, ports, portsRead, issues, hbaLoad, cpu, cpuNormal, esx }: {
  name: string; known: boolean; hbas: number; working: number; unknown?: number; unknownWhy?: string; fabrics: string[]; lost: string[];
  blind: number; used: number; luns: number; vms: number; fcVMs: string; broken: string[];
  ports: { tone: "crit" | "warn" | ""; text: string }[]; portsRead: boolean; issues: number;
  /** One HBA carrying over 3x the other's MB/s (aria-paths HBAImbalance). */
  hbaLoad?: string;
  /** Host CPU usage % now (15 min) and its 7-day median (aria-paths). */
  cpu?: number; cpuNormal?: number;
  /** ESXi release and LUN / path counts against the maximum; null = not read. */ esx?: HostESXi | null;
}) {
  const h = short(name);
  const badPorts = ports.filter((p) => p.tone);
  const checks: Check[] = [
    {
      k: "hba", label: "Network cards", tone: hbas === 0 ? "none" : broken.length ? "crit" : working + unknown === hbas && unknown ? "none" : "ok",
      text: hbas === 0 ? "No FC HBA in the inventory" : <>{working} of {hbas} <Term k="hba">HBAs</Term> up{broken.length ? `: ${broken.map((b) => b.toLowerCase()).join(", ")}` : ""}{unknown ? `${broken.length ? ", " : ": "}${unknown} not known` : ""}</>,
      to: "#h-hba", open: "Paths",
    },
    {
      k: "fabrics", label: "Backup route", tone: !known || (unknown > 0 && fabrics.length < 2) ? "none" : fabrics.length >= 2 ? "ok" : "crit",
      text: !known ? (hbas === 0 ? "No FC path to judge" : "Switches not read") : unknown > 0 && fabrics.length < 2 ? `Fabric ${fabrics.join("") || "?"} only known: ${unknownWhy}` : fabrics.length >= 2 ? <>On both <Term k="fabric">fabrics</Term> (A and B)</> : <>Fabric {fabrics.join("") || "none"} only: no backup route</>,
    },
    {
      k: "luns", label: "Disks visible", tone: blind > 0 ? "crit" : used ? "ok" : "none",
      text: blind > 0 ? `Cannot see ${num(blind)} of the ${num(used)} LUNs its VMs use` : <>Sees all {num(used)} <Term k="lun">LUNs</Term> its VMs use ({num(luns)} in all)</>,
    },
    {
      k: "ports", label: "Switch ports", tone: !known ? "none" : badPorts.some((p) => p.tone === "crit") ? "crit" : badPorts.length ? "warn" : portsRead ? "ok" : "pending",
      text: !known ? "No HBA is logged in on a polled switch" : badPorts.length ? badPorts.map((p) => p.text).join("; ") : portsRead ? "No errors, optics and congestion fine" : "checking…",
    },
    ...(hbaLoad ? [{ k: "hbaload", label: "HBA load", tone: "warn" as Tone, text: hbaLoad, to: "#h-hba", open: "Paths" }] : []),
    ...(cpu != null ? [{ k: "cpu", label: "CPU", tone: (cpu >= 90 ? "crit" : cpu >= 80 ? "warn" : "ok") as Tone, text: `${cpu.toFixed(0)}% used${cpuNormal != null ? `, usually ${cpuNormal.toFixed(0)}%` : ""}` }] : []),
    {
      k: "max", label: "ESXi maximum", tone: !esx ? "none" : esx.State === "over" ? "crit" : esx.State === "near" ? "warn" : "ok",
      text: !esx ? "Not read (needs the ESXi version and LUN list)" : <>{num(esx.LUNs)} of {num(esx.MaxLUNs)} LUNs{esx.Paths == null ? ", paths not read" : `, ${num(esx.Paths)} of ${num(esx.MaxPaths)} paths`}</>,
    },
    { k: "vms", label: "VMs on it", tone: "ok", text: `${num(vms)} VM${vms === 1 ? "" : "s"}`, to: "#h-vms", open: "List" },
    { k: "setup", label: "Setup", tone: issues ? "warn" : "ok", text: issues ? `${issues} other finding${issues > 1 ? "s" : ""}` : "No setup problems found", to: issues ? "#h-prob" : undefined, open: "See" },
  ];
  let tone: Tone;
  let headline: string;
  const lines: { label: string; body: ReactNode }[] = [];
  if (!known) {
    tone = "none";
    headline = hbas === 0 ? `${h} has no FC HBA in the inventory (iSCSI, NVMe or PowerFlex over IP?): there is no fabric path to judge.`
      : `SANset cannot tell if ${h}'s storage is redundant: none of its HBAs is on a switch SANset reads.`;
    if (hbas > 0) lines.push({ label: "What to do", body: unknownWhy ? `Fix the switch source: ${unknownWhy}.` : "Check that both fabrics' switches are added in Sources." });
  } else if (fabrics.length < 2 && unknown > 0) {
    tone = "none";
    headline = `SANset cannot tell if ${h} has a second fabric: ${unknownWhy}.`;
    lines.push({ label: "What to do", body: "Fix the switch source, then check again before maintenance." });
  } else if (fabrics.length < 2) {
    tone = "crit";
    headline = fabrics.length ? `${h} reaches its storage over one fabric only. One more fault stops ${fcVMs}.` : `${h} has no working storage route: ${fcVMs} have no disks.`;
    lines.push({ label: "Who can fix it", body: teamName.san });
    lines.push({ label: "What to do", body: `Bring fabric ${lost.join(" and ")} back before any maintenance on this host, its fabric interconnect or its switches.` });
  } else if (blind > 0) {
    tone = "crit";
    headline = `${h} cannot see ${num(blind)} disk${blind > 1 ? "s" : ""} its VMs use.`;
    lines.push({ label: "What it means", body: "Those VMs reach their disks only through another host, or not at all. vMotion to this host would fail for them." });
    lines.push({ label: "Who can fix it", body: teamName.storage });
    lines.push({ label: "What to do", body: <>Ask the storage team to add this host to the <Term k="masking">masking</Term> of those LUNs, then rescan.</> });
  } else if (working + unknown < hbas || badPorts.length) {
    tone = "warn";
    headline = working + unknown < hbas ? `${h} works, with less redundancy: ${hbas - working - unknown} of its ${hbas} HBAs is down.` : `${h} works. Its switch ports need a look.`;
    lines.push({ label: "Who can fix it", body: teamName.san });
    lines.push({ label: "What to do", body: "Fix it when you can; storage survives one more single failure." });
  } else if (esx?.State === "over") {
    tone = "warn";
    headline = `${h}'s paths are fine, but it is over the ESXi maximum (${num(esx.LUNs)} of ${num(esx.MaxLUNs)} LUNs${esx.Paths != null ? `, ${num(esx.Paths)} of ${num(esx.MaxPaths)} paths` : ""}).`;
    lines.push({ label: "What it means", body: "After a reboot or rescan some LUNs or paths may not be claimed: VMs on them would not start." });
    lines.push({ label: "What to do", body: "Unmask LUNs it does not use or cut paths per LUN before rebooting it." });
  } else {
    tone = "ok";
    headline = `${h} is healthy: both storage networks are up and it sees all its disks.`;
    if (esx?.State === "near") lines.push({ label: "Watch", body: `It is near the ESXi maximum: ${num(esx.LUNs)} of ${num(esx.MaxLUNs)} LUNs${esx.Paths != null ? `, ${num(esx.Paths)} of ${num(esx.MaxPaths)} paths` : ""}.` });
    lines.push({ label: "Before a reboot", body: `Move its ${num(vms)} VM${vms === 1 ? "" : "s"} off; nothing else to fix first.` });
  }
  return <Answer tone={tone} headline={headline} lines={lines} checks={checks} />;
}

/** Host, its HBAs, the SAN network (fabric A and B), its arrays. */
export function hostStops(name: string, fi: string, hbas: { fabric: string; ok: boolean; sw: string; unknown?: boolean }[], arrays: { name: string; label: string; luns: number; platform?: string }[], blind: number): Stop[] {
  const up = hbas.filter((x) => x.ok).length;
  const fabs = [...new Set(hbas.map((x) => x.fabric).filter(Boolean))].sort();
  const lanes = fabs.map((f) => {
    const mine = hbas.filter((x) => x.fabric === f);
    const ok = mine.filter((x) => x.ok).length;
    const unk = mine.filter((x) => x.unknown).length;
    if (ok === 0 && unk > 0) return { label: f, tone: "none" as Tone, text: "not known" };
    return { label: f, tone: (ok === 0 ? "crit" : ok + unk < mine.length ? "warn" : "ok") as Tone, text: ok === 0 ? "down" : ok + unk < mine.length ? `${ok} of ${mine.length} up` : "up" };
  });
  const stops: Stop[] = [
    { key: "host", title: "ESXi host", term: "esxi", name: short(name), sub: fi ? `UCS ${fi}` : undefined, tone: blind > 0 ? "crit" : "ok" },
    { key: "hba", title: "Network cards", term: "hba", name: `${up} of ${hbas.length} HBAs up`, tone: hbas.length === 0 ? "none" : up === hbas.length ? "ok" : "crit", to: "#h-hba" },
    { key: "net", title: "SAN network", term: "san", name: fabs.length >= 2 ? `Fabric ${fabs.join(" + ")}` : fabs.length ? `Fabric ${fabs[0]} only` : "not known", lanes, tone: lanes.length ? worst(...lanes.map((l) => l.tone), fabs.length < 2 ? "crit" : "ok") : "none" },
  ];
  if (arrays.length) {
    stops.push({ key: "arrays", title: arrays.length === 1 ? "Array" : "Arrays", name: arrays.length === 1 ? arrays[0].label : `${arrays.length} arrays`,
      sub: arrays.length === 1 ? `${num(arrays[0].luns)} LUNs` : arrays.map((a) => a.label).join(", "), tone: blind > 0 ? "crit" : "ok", to: arrays.length === 1 ? arrayLink(arrays[0].name, arrays[0].platform) : undefined,
      links: arrays.length > 1 ? arrays.map((a) => ({ label: a.label, to: arrayLink(a.name, a.platform) })) : undefined });
  }
  return stops;
}
