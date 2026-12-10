import { Answer, worst, type Check, type Stop, type Tone } from "../components/Answer";
import { Term } from "../components/Term";
import type { ReactNode } from "react";
import { arrayLink, num } from "../api";
import { teamName } from "../plain";

// The ESXi host page's plain-language answer and simple path, for people who are not storage experts.

const short = (h: string) => h.split(".")[0];

export function HostAnswer({ name, known, hbas, working, fabrics, lost, blind, used, luns, vms, fcVMs, broken, ports, portsRead, issues }: {
  name: string; known: boolean; hbas: number; working: number; fabrics: string[]; lost: string[];
  blind: number; used: number; luns: number; vms: number; fcVMs: string; broken: string[];
  ports: { tone: "crit" | "warn" | ""; text: string }[]; portsRead: boolean; issues: number;
}) {
  const h = short(name);
  const badPorts = ports.filter((p) => p.tone);
  const checks: Check[] = [
    {
      k: "hba", label: "Network cards", tone: hbas === 0 ? "none" : working === hbas ? "ok" : "crit",
      text: hbas === 0 ? "No HBA in the inventory" : <>{working} of {hbas} <Term k="hba">HBAs</Term> up{broken.length ? `: ${broken.map((b) => b.toLowerCase()).join(", ")}` : ""}</>,
      to: "#h-hba", open: "Paths",
    },
    {
      k: "fabrics", label: "Backup route", tone: !known ? "none" : fabrics.length >= 2 ? "ok" : "crit",
      text: !known ? "No HBA is logged in on a polled switch" : fabrics.length >= 2 ? <>On both <Term k="fabric">fabrics</Term> (A and B)</> : <>Fabric {fabrics.join("") || "none"} only: no backup route</>,
    },
    {
      k: "luns", label: "Disks visible", tone: blind > 0 ? "crit" : used ? "ok" : "none",
      text: blind > 0 ? `Cannot see ${num(blind)} of the ${num(used)} LUNs its VMs use` : <>Sees all {num(used)} <Term k="lun">LUNs</Term> its VMs use ({num(luns)} in all)</>,
    },
    {
      k: "ports", label: "Switch ports", tone: !known ? "none" : badPorts.some((p) => p.tone === "crit") ? "crit" : badPorts.length ? "warn" : portsRead ? "ok" : "pending",
      text: !known ? "No HBA is logged in on a polled switch" : badPorts.length ? badPorts.map((p) => p.text).join("; ") : portsRead ? "No errors, optics and congestion fine" : "checking…",
    },
    { k: "vms", label: "VMs on it", tone: "ok", text: `${num(vms)} VM${vms === 1 ? "" : "s"}`, to: "#h-vms", open: "List" },
    { k: "setup", label: "Setup", tone: issues ? "warn" : "ok", text: issues ? `${issues} other finding${issues > 1 ? "s" : ""}` : "No setup problems found", to: issues ? "#h-prob" : undefined, open: "See" },
  ];
  let tone: Tone;
  let headline: string;
  const lines: { label: string; body: ReactNode }[] = [];
  if (!known) {
    tone = "none";
    headline = `SANset cannot tell if ${h}'s storage is redundant: none of its HBAs is logged in on a switch it polls.`;
    lines.push({ label: "What to do", body: "Check the HBAs' links and the switch they log in to. If that switch is an NPV edge or is not added in Sources, add the core switch it connects to." });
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
  } else if (working < hbas || badPorts.length) {
    tone = "warn";
    headline = working < hbas ? `${h} works, with less redundancy: ${hbas - working} of its ${hbas} HBAs is down.` : `${h} works. Its switch ports need a look.`;
    lines.push({ label: "Who can fix it", body: teamName.san });
    lines.push({ label: "What to do", body: "Fix it when you can; storage survives one more single failure." });
  } else {
    tone = "ok";
    headline = `${h} is healthy: both storage networks are up and it sees all its disks.`;
    lines.push({ label: "Before a reboot", body: `Move its ${num(vms)} VM${vms === 1 ? "" : "s"} off; nothing else to fix first.` });
  }
  return <Answer tone={tone} headline={headline} lines={lines} checks={checks} />;
}

/** Host, its HBAs, the SAN network (fabric A and B), its arrays. */
export function hostStops(name: string, fi: string, hbas: { fabric: string; ok: boolean; sw: string }[], arrays: { name: string; label: string; luns: number }[], blind: number): Stop[] {
  const up = hbas.filter((x) => x.ok).length;
  const fabs = [...new Set(hbas.map((x) => x.fabric).filter(Boolean))].sort();
  const lanes = fabs.map((f) => {
    const mine = hbas.filter((x) => x.fabric === f);
    const ok = mine.filter((x) => x.ok).length;
    return { label: f, tone: (ok === 0 ? "crit" : ok < mine.length ? "warn" : "ok") as Tone, text: ok === 0 ? "down" : ok < mine.length ? `${ok} of ${mine.length} up` : "up" };
  });
  const stops: Stop[] = [
    { key: "host", title: "ESXi host", term: "esxi", name: short(name), sub: fi ? `UCS ${fi}` : undefined, tone: blind > 0 ? "crit" : "ok" },
    { key: "hba", title: "Network cards", term: "hba", name: `${up} of ${hbas.length} HBAs up`, tone: hbas.length === 0 ? "none" : up === hbas.length ? "ok" : "crit", to: "#h-hba" },
    { key: "net", title: "SAN network", term: "san", name: fabs.length >= 2 ? `Fabric ${fabs.join(" + ")}` : fabs.length ? `Fabric ${fabs[0]} only` : "not known", lanes, tone: lanes.length ? worst(...lanes.map((l) => l.tone), fabs.length < 2 ? "crit" : "ok") : "none" },
  ];
  if (arrays.length) {
    stops.push({ key: "arrays", title: arrays.length === 1 ? "Array" : "Arrays", name: arrays.length === 1 ? arrays[0].label : `${arrays.length} arrays`,
      sub: arrays.length === 1 ? `${num(arrays[0].luns)} LUNs` : arrays.map((a) => a.label).join(", "), tone: blind > 0 ? "crit" : "ok", to: arrays.length === 1 ? arrayLink(arrays[0].name) : undefined });
  }
  return stops;
}
