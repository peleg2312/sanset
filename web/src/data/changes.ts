// Checks, change history and the change plan check.
// Part of the API types by area (docs/dev-areas.md); import from "../api", which re-exports every part.
import { enc, refLink } from "./client";

/** SAN health checks (internal/topology/checks.go, internal/api/checks.go). */
export type CheckRow = {
  ID: string; Area: string; Title: string; Severity: "crit" | "warn" | "info"; Why: string; Fix: string;
  Ran: boolean; Note: string; Findings: number; Newest: string; Open: number; Ignored: number;
};
export type ChecksResp = { Checks: CheckRow[] | null; Open: number; Ignored: number; Failing: number; Passing: number; NotRun: number; BuiltAt: string };
export type CheckIgnore = { check: string; object: string; reason: string; by?: string; at?: string };
export type Finding = { Check: string; Object: string; Detail: string; FirstSeen: string; Refs: string[] | null; Ignored?: CheckIgnore };
/** One recorded change: it happened between Since and At (two topology builds). */
export type Change = { ID: number; At: string; Since: string; Kind: string; Action: string; Object: string; Detail: string; Refs: string[] | null };
export type ChangePage = { Rows: Change[] | null; Total: number; Kinds: Record<string, number>; From: string };
export const changeKinds: [string, string][] = [
  ["login", "Logins"], ["port", "Ports"], ["zone", "Zoning"], ["masking", "Masking"], ["sg", "Storage groups"], ["device", "Devices"],
  ["rdm", "RDMs"], ["datastore", "Datastores"], ["vm", "VMs"], ["host", "Hosts"], ["powerflex", "PowerFlex"], ["openshift", "OpenShift"],
  ["ucs", "UCS"], ["ems", "ONTAP events"], ["problem", "Problems"], ["source", "Sources"],
];
/** Where a change ref ("vm:vc/name", "lun:naa", "switch:x", ...) opens in the app, or "". */
export function changeRefLink(ref: string): string {
  const i = ref.indexOf(":");
  const kind = ref.slice(0, i);
  const key = ref.slice(i + 1);
  switch (kind) {
    case "vm":
    case "host":
    case "lun":
      return refLink(kind, key);
    case "switch":
      return `/fabric/${enc(key)}`;
    case "port":
      return `/fabric/${enc(key.split("/")[0])}`;
    case "ocp":
      return `/ocp?cluster=${enc(key)}`;
  }
  return "";
}
export type PlanTarget = { Kind: string; Value: string };
export type PlanVM = { VC: string; Name: string; Host: string; Cluster: string; Devices: number };
export type PlanLUN = { NAA: string; Verdict: string; Reason: string };
export type PlanCheck = {
  N: number; Text: string; Action: string; Targets: PlanTarget[] | null; Unknown?: string[];
  Verdict: "safe" | "check" | "stop" | "unknown"; PFVerdict?: string; Finding: string; VMs?: PlanVM[]; VMsTotal?: number; OnePath?: number; LUNs?: PlanLUN[];
};
export type PlanResp = { Steps: PlanCheck[] | null; Together?: PlanCheck; Summary: string[]; ParsedBy: string; Note?: string; Ms: number };
