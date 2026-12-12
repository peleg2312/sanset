import type { ReactNode } from "react";
import { Answer, type Check, type Stop, type Tone } from "../components/Answer";
import { Term } from "../components/Term";
import { arrayLink, num } from "../api";
import { plainSpeed, teamName } from "../plain";
import { detective } from "../practice";

// The LUN (and datastore) page's plain-language answer and simple path, for people who are not storage experts.

type St = "crit" | "warn" | "ok" | "none";
const tone = (s: St): Tone => s;

export type LunFacts = {
  what: string; // "Datastore CL-044-DS019" or "LUN 0004F"
  pending: boolean;
  cause?: string; // the layer that adds the time: "Storage group", "NetApp LUN", "PowerFlex volume", "Guest and host", "VMs", "Fabric"
  causeWhere?: string; // its name
  store?: { now: number | null; normal: number | null; st: St; word: string }; // group, volume or LUN numbers from the array
  vms?: { now: number | null; normal: number | null; st: St };
  fabric?: { st: St; text: string };
  paths?: { ok: number; all: number };
  sdcs?: number;
  /** io: IOPS seen on a LUN nothing in VMware or OpenShift uses (ioGroup: its storage group's, its own not read). */
  users: { vms: number; hosts: number; pvcs: number; ds: number; rdms: number; podNames?: string; io?: number; ioGroup?: boolean };
  remove: { title: string; tone: string };
  hold: number; // array holds (replication, snapshots)
  load?: string; size?: string;
};

export function LunAnswer({ f, onWhy }: { f: LunFacts; onWhy: string }) {
  const s = f.store;
  const checks: Check[] = [
    {
      k: "store", label: "Storage speed", tone: f.pending ? "pending" : s ? tone(s.st) : "none",
      text: f.pending ? "checking…" : s && s.now != null ? `${s.word} answers in ${plainSpeed(s.now, s.normal)}` : "The array's own numbers are not read",
      to: onWhy, open: "Why",
    },
    !f.users.vms && f.users.pvcs ? { k: "vms", label: "Its pods", tone: f.users.podNames ? "ok" : "warn", text: f.users.podNames || "No pod uses it now" } : {
      k: "vms", label: "Its VMs feel", tone: f.pending ? "pending" : f.vms ? tone(f.vms.st) : "none",
      text: f.pending ? "checking…" : f.vms && f.vms.now != null ? `${plainSpeed(f.vms.now, f.vms.normal)} (median VM)` : f.users.vms ? "No VM speed data from Aria" : "No VMs on it",
      to: "#h-lunvms", open: "VMs",
    },
    f.sdcs != null ? { k: "paths", label: "Routes", tone: f.sdcs ? "ok" : "warn", text: f.sdcs ? <>Mapped to {num(f.sdcs)} <Term k="sdc">SDCs</Term>, over IP</> : f.users.hosts ? <>PowerFlex lists no <Term k="sdc">SDC</Term> mapping, yet {num(f.users.hosts)} host{f.users.hosts === 1 ? "" : "s"} use it: mappings not read</> : "Mapped to no SDC" }
      : {
        k: "paths", label: "Routes", tone: f.pending ? "pending" : !f.paths || f.paths.all === 0 ? "none" : f.paths.ok === 0 ? "crit" : f.paths.ok < f.paths.all ? "warn" : "ok",
        text: f.pending ? "checking…" : !f.paths || f.paths.all === 0 ? "No host route read" : f.paths.ok === f.paths.all ? `All ${num(f.paths.all)} host-to-array routes work` : `${num(f.paths.all - f.paths.ok)} of ${num(f.paths.all)} host-to-array routes do not work`,
        to: "#h-mask", open: "Paths",
      },
    {
      k: "fabric", label: "SAN network", tone: f.pending ? "pending" : f.fabric ? tone(f.fabric.st) : "none",
      text: f.pending ? "checking…" : f.fabric ? f.fabric.text : "No switch port read",
    },
    {
      k: "users", label: "Who uses it", tone: f.users.io && !f.users.ioGroup ? "warn" : "ok",
      // Nothing uses it: say so, and who still sees it, instead of "0 VMs on 16 hosts". With I/O seen,
      // someone SANset does not see uses it (a physical host, a backup proxy): never "unused" then.
      text: !f.users.ds && !f.users.rdms && !f.users.vms && !f.users.pvcs && f.users.io ? `No VMware or OpenShift user, but ${f.users.ioGroup ? "its storage group does" : "it does"} ${num(Math.round(f.users.io))} IOPS: ${f.users.ioGroup ? "its own I/O is not read" : "a user outside VMware and OpenShift"}${f.users.hosts ? `; ${num(f.users.hosts)} host${f.users.hosts === 1 ? " sees" : "s see"} it` : ""}`
        : !f.users.ds && !f.users.rdms && !f.users.vms && !f.users.pvcs ? `Nothing in VMware or OpenShift${f.users.hosts ? `; ${num(f.users.hosts)} host${f.users.hosts === 1 ? " still sees" : "s still see"} it` : ""}` : [f.users.ds ? `${f.users.ds} datastore${f.users.ds > 1 ? "s" : ""}` : "", f.users.rdms ? `RDM of ${f.users.rdms} VM${f.users.rdms > 1 ? "s" : ""}` : "", f.users.vms || !f.users.pvcs ? `${num(f.users.vms)} VM${f.users.vms === 1 ? "" : "s"} on ${num(f.users.hosts)} host${f.users.hosts === 1 ? "" : "s"}` : "", f.users.pvcs ? `${f.users.pvcs} OpenShift volume${f.users.pvcs > 1 ? "s" : ""}` : ""].filter(Boolean).join(", "),
    },
    { k: "load", label: "Load now", tone: f.load ? "ok" : "none", text: <>{f.load ?? "not read"}{f.size ? ` · ${f.size}` : ""}</> },
    { k: "remove", label: "Can I remove it", tone: f.remove.tone === "ok" ? "ok" : f.remove.tone === "warn" ? "warn" : "none", text: f.remove.title, to: "#h-del", open: "Why" },
  ];
  if (f.pending) return <Answer tone="pending" headline={`Checking ${f.what}…`} checks={checks} />;
  // Detective game: the numbers stay in the checks, but no cause, team or fix is named (as on the VM page).
  if (detective() && (f.cause || [f.store?.st, f.vms?.st, f.fabric?.st].includes("crit"))) {
    return <Answer tone="crit" headline={`Something on ${f.what}'s path is off: find it.`} lines={[{ label: "Detective game", body: "SANset keeps its answer to itself. Read the layers below and decide." }]} checks={checks} />;
  }
  const lines: { label: string; body: ReactNode }[] = [];
  let t: Tone;
  let headline: string;
  // No VM, no pod: "Its users feel it" named users it does not have. With I/O seen, whoever does that I/O.
  const users = f.users.vms ? `${num(f.users.vms)} VM${f.users.vms === 1 ? "" : "s"}` : f.users.pvcs ? "Its pods" : f.users.io ? "Whoever does its I/O" : "";
  if (f.cause === "Storage group" || f.cause === "NetApp LUN" || f.cause === "PowerFlex volume") {
    t = "crit";
    const where = f.cause === "Storage group" ? `its storage group ${f.causeWhere}` : `its ${f.cause} ${f.causeWhere}`;
    headline = `${f.what} is slow right now: ${where} is slow on the array.${users ? ` ${users} feel${users === "Whoever does its I/O" ? "s" : ""} it.` : ""}`;
    lines.push({ label: "Who can fix it", body: teamName.storage });
    lines.push({ label: "What to do", body: <>Tell the storage team the name above. If the load grew (backup, batch), it eases when the job ends: see <a href="#hurt">who is hurting it</a>.</> });
  } else if (f.cause === "Fabric") {
    t = "crit";
    headline = `${f.what} is slow: a SAN switch port on its path is off normal.`;
    lines.push({ label: "Who can fix it", body: teamName.san });
    lines.push({ label: "What to do", body: f.fabric?.text ?? "Check the switch port." });
  } else if (f.cause === "Guest and host" || f.cause === "VMs") {
    t = f.cause === "VMs" ? "crit" : "warn";
    headline = f.cause === "VMs" ? `The VMs on ${f.what} are slow, and the array is not read for its own numbers.` : `The storage itself is fine; the VMs on ${f.what} are slow above it, on their hosts.`;
    lines.push({ label: "Who can fix it", body: teamName.vmware });
    lines.push({ label: "What to do", body: "Open the slowest VMs below; their pages say why." });
  } else if (f.paths && f.paths.all > 0 && f.paths.ok < f.paths.all) {
    t = f.paths.ok === 0 ? "crit" : "warn";
    headline = f.paths.ok === 0 ? `No host has a working route to ${f.what}.` : `${f.what} works, but ${num(f.paths.all - f.paths.ok)} of its routes do not.`;
    lines.push({ label: "Who can fix it", body: `${teamName.san} (zoning) or ${teamName.storage} (masking)` });
  } else if (!s && !f.vms?.now) {
    t = "none";
    headline = `No speed data for ${f.what}.`;
  } else if (s?.st === "warn" || f.vms?.st === "warn") {
    // Above its usual but under the slow limit: never green, never red.
    t = "warn";
    const sp = s?.st === "warn" && s.now != null ? plainSpeed(s.now, s.normal) : f.vms?.now != null ? plainSpeed(f.vms.now, f.vms.normal) : "";
    headline = `${f.what} is slower than usual${sp ? ` (${sp})` : ""}, but not slow yet.`;
    lines.push({ label: "What to do", body: "Nothing urgent. If it keeps rising, the storage team can look at its storage group." });
  } else {
    t = "ok";
    headline = `${f.what} is healthy${s?.now != null ? `: it answers in ${plainSpeed(s.now, s.normal)}` : ""}.`;
  }
  return <Answer tone={t} headline={headline} lines={lines} checks={checks} />;
}

/** Who uses it, the SAN network, the array, the storage group or pool, the LUN itself. */
export function lunStops(f: LunFacts, array: { name: string; label: string; title?: string } | null, group: string, groupWord: string, dev: string): Stop[] {
  const stops: Stop[] = [];
  stops.push({ key: "users", title: "Used by", name: !f.users.vms && f.users.pvcs ? `${f.users.pvcs} OpenShift claim${f.users.pvcs > 1 ? "s" : ""}` : `${num(f.users.vms)} VM${f.users.vms === 1 ? "" : "s"}`, sub: !f.users.vms && f.users.pvcs ? f.users.podNames || "no pod" : `${num(f.users.hosts)} host${f.users.hosts === 1 ? "" : "s"}${f.users.pvcs ? `, ${f.users.pvcs} PVC` : ""}`, tone: f.pending ? "pending" : f.vms ? f.vms.st : "none", to: "#h-lunvms" });
  if (f.sdcs != null) stops.push({ key: "net", title: "IP network", term: "sdc", name: "PowerFlex SDC", sub: f.sdcs || !f.users.hosts ? `${num(f.sdcs)} mapped` : "mappings not read", tone: f.sdcs || !f.users.hosts ? "ok" : "warn" });
  else stops.push({ key: "net", title: "SAN network", term: "san", name: f.paths ? `${num(f.paths.ok)} of ${num(f.paths.all)} routes` : "not read", sub: f.fabric?.text, tone: f.pending ? "pending" : f.fabric?.st === "crit" || (f.paths && f.paths.ok === 0 && f.paths.all > 0) ? "crit" : f.fabric?.st === "warn" || (f.paths && f.paths.ok < f.paths.all) ? "warn" : f.fabric || f.paths ? "ok" : "none", to: "#h-mask" });
  if (array) stops.push({ key: "array", title: array.title ?? "Array", name: array.label, tone: "ok", to: arrayLink(array.name) });
  if (group) stops.push({ key: "group", title: groupWord, term: groupWord === "Storage group" ? "sg" : undefined, name: group, tone: f.pending ? "pending" : f.store ? f.store.st : "none", to: "#why" });
  stops.push({ key: "lun", title: "This LUN", term: "lun", name: dev, tone: f.store ? f.store.st : "none" });
  return stops;
}
