// Health scores and problems.
// Part of the API types by area (docs/dev-areas.md); import from "../api", which re-exports every part.
import { enc } from "./client";
import { arrayLabel } from "./perf";
import { arrayHref } from "./arrays";
import { type TriageState } from "./changes";

// GET /api/problems: critical issues beyond slow storage (replication, switches, full pools, parts), from the health scores.
export type Problem = { Rule: string; Category: string; Title: string; Detail: string; Link: string; Objects: string[] | null; Count: number };
export type Problems = { Problems: Problem[]; Errors: string[]; At: string };
// Health scores (/api/health/scores): CloudIQ-style 0-100 per array, switch and host.
export type HealthKindName = "powermax" | "powerflex" | "netapp" | "switch" | "host";
export type HealthColor = "good" | "fair" | "poor";
export type HealthDeduction = {
  Category: string; Severity: "crit" | "warn" | "info"; Points: number; Rule: string; Title: string; Detail: string; Link: string;
  Triage?: TriageState;
};
export type HealthScore = {
  Kind: HealthKindName; Name: string; Label: string; Link: string; Score: number; Color: HealthColor; Worst: string;
  Categories: { Name: string; Score: number; Issues: number }[]; Issues: number; Top: string; Uncertain: boolean; Note: string;
  Deductions?: HealthDeduction[];
};
export type HealthKind = { Kind: HealthKindName; Label: string; Total: number; Good: number; Fair: number; Poor: number; Uncertain: number; Lowest: number | null };
export type HealthResp = { Scores: HealthScore[]; Total: number; Kinds: HealthKind[]; Points: Record<string, number>; Errors: string[]; At: string };
export const healthCats: Record<string, string> = {
  performance: "Performance", capacity: "Capacity", configuration: "Configuration", protection: "Data protection", components: "Components",
};
export function healthPath(kind: string, name: string): string {
  return `/api/health/scores/${enc(kind)}/${name.split("/").map(enc).join("/")}`;
}
/** One ONTAP EMS event (Harvest), GET /api/ontap/events. */
export type OntapEvent = {
  name: string; category: string; severity?: string; cluster: string; node?: string; svm?: string; volume?: string; lun?: string;
  aggr?: string; port?: string; at: string; cleared?: string; active?: boolean; before?: boolean; naas?: string[]; text: string; why?: string;
};
export type OntapEventsResp = { items: OntapEvent[]; total: number; active: number; by_category: Record<string, number>; since: string; note?: string; at: string };

// Incidents (/api/incidents, docs/incidents.md): signals that started together on one part of the SAN.
export type IncidentRow = {
  ID: string; Title: string; Element: string; Severity: "crit" | "warn" | "info"; Start: string; End?: string; Open: boolean;
  Minutes: number; VMs: number; Hosts: number; PVs: number; Signals: number; Sources: Record<string, number>;
  /** VMs reachable through its element, when more than the affected ones; VMs whose numbers a stale source makes old. */
  ReachVMs?: number; StaleVMs?: number;
  /** Game days: the player, when the incident is on test objects during a lab game (a drill). */
  Practice?: string;
};
export type IncidentsResp = {
  Incidents: IncidentRow[]; Total: number; Open: number; Computed?: string; Sources: string[]; Where: string;
  Webhook: boolean; Model: boolean; Configured: boolean;
};
export type IncidentSignal = {
  Key: string; Source: string; Title: string; Detail?: string; Severity: string; Link?: string; Element: string;
  Subjects?: string[]; Start: string; End?: string; Seen: string; Labels?: Record<string, string>;
};
export type IncidentDetail = {
  ID: string; Title: string; ModelTitle?: string; Name: string; Element: string; Severity: "crit" | "warn" | "info";
  Start: string; End?: string; Open: boolean; Minutes: number; Updated: string; Path: string[];
  Members: IncidentSignal[]; Dropped?: number;
  /** VMs, Hosts, PVs: affected (the union of its signals' own); Reach*: reachable through its element, when more. */
  Blast: { VMs: number; Hosts: number; PVs: number; ReachVMs?: number; ReachHosts?: number; StaleVMs?: number; SampleVMs?: string[]; SampleHosts?: string[]; SamplePVs?: string[] };
  /** Array-side switch ports -> the array target logged in there ("PowerMax 000197900745 FA-3D:4"). */
  Attached?: Record<string, string>;
};

const elemKinds: Record<string, string> = {
  vm: "VM", pv: "PV", lun: "LUN", ds: "Datastore", host: "Host", port: "Switch port", sg: "Storage group", pfvol: "PowerFlex volume",
  navol: "NetApp volume", wwpn: "WWPN", director: "FE director", srdf: "RDF group", cluster: "ESXi cluster", pfpool: "PowerFlex pool",
  aggr: "Aggregate", fi: "Fabric interconnect", array: "PowerMax", switch: "Switch", pfsystem: "PowerFlex", ontap: "NetApp",
  ocp: "OpenShift", fabric: "Fabric", vcenter: "vCenter", source: "Source", alert: "Grafana alert", check: "Check",
};

/** "sg:000197900123/SG_ORA" -> ["Storage group", "SG_ORA on PowerMax 000197900123"].
 * Kind and name read together as one label: "array:000197900412" -> ["PowerMax", "000197900412"], like "NetApp ntap-01". */
export function elemName(el: string): [string, string] {
  const i = el.indexOf(":");
  const k = i < 0 ? "" : el.slice(0, i);
  const v = i < 0 ? el : el.slice(i + 1);
  const kind = elemKinds[k] ?? k;
  const [a, ...rest] = v.split("/");
  const r = rest.join("/");
  switch (k) {
    case "vm": case "host": case "ds": case "cluster": return [kind, r || v];
    case "sg": case "director": case "srdf": return [kind, `${r} on ${arrayLabel(a)}`];
    case "pfpool": case "pfvol": case "aggr": return [kind, `${r} on ${a}`];
    case "navol": return [kind, `${rest.slice(1).join("/")} on ${a}`];
    case "port": return [kind, `${a} ${r}`];
    case "fabric": return [kind, v.replace("+", " and ")];
    case "source": return [kind, r || v];
  }
  return [kind, v];
}

/** The page that shows an element, "" when none. */
export function elemLink(el: string): string {
  const i = el.indexOf(":");
  const k = el.slice(0, i);
  const v = el.slice(i + 1);
  const [a, ...rest] = v.split("/");
  const r = rest.join("/");
  switch (k) {
    case "vm": return `/vms/${enc(a)}/${enc(r)}`;
    case "host": return `/hosts/${enc(a)}/${enc(r)}`;
    case "cluster": return `/vms?vc=${enc(a)}&cluster=${enc(r)}`;
    case "vcenter": return `/vms?vc=${enc(v)}`;
    case "ds": return `/luns?vc=${enc(a)}&q=${enc(r)}`; // the VM list does not search datastore names: it listed nothing
    case "lun": return `/luns/${enc(v)}`;
    case "sg": return `/o/pmax-sg?array=${enc(a)}&sg=${enc(r)}`;
    case "array": return arrayHref(a);
    case "ontap": return arrayHref(a, undefined, "ontap");
    case "pfsystem": return `/o/pflex-system?system=${enc(a)}`;
    case "director": return `/o/pmax-director?array=${enc(a)}&director=${enc(r)}`;
    case "srdf": return `/replication?kind=srdf&array=${enc(a)}&q=${enc(r)}&show=all`;
    case "pfvol": return `/o/pflex-volume?system=${enc(a)}&volume=${enc(r)}`;
    case "pfpool": return `/o/pflex-pool?system=${enc(a)}&pool=${enc(r)}`;
    // The array page's volumes tab, searched; the ONTAP heatmap is empty without Harvest volume latency.
    case "navol": return `${arrayHref(a, "groups", "ontap")}&uq=${enc(rest[rest.length - 1] ?? "")}`;
    case "aggr": return `${arrayHref(a, "groups", "ontap")}&uq=${enc(r)}`;
    case "port": return `/fabric/${enc(a)}${r ? `?port=${enc(r)}` : ""}`;
    case "switch": return `/fabric/${enc(a)}`;
    case "fi": return r ? `/fabric/fi/${enc(a)}/${enc(r)}` : "/fabric";
    case "fabric": return "/fabric";
    case "pv": return `/ocp?cluster=${enc(a)}&q=${enc(r)}`;
    case "ocp": return `/ocp?cluster=${enc(v)}`;
    case "source": return "/sources";
    case "check": return `/checks?open=${enc(v)}`;
  }
  return "";
}

/** 95 -> "1 h 35 min". */
export function minutes(m: number): string {
  if (m < 1) return "under a minute";
  if (m < 60) return `${m} min`;
  const h = Math.floor(m / 60);
  if (h < 48) return m % 60 ? `${h} h ${m % 60} min` : `${h} h`;
  return `${Math.round(h / 24)} days`;
}
