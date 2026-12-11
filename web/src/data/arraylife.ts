// Array life cycle: the decommission check (/api/arrays/{name}/decommission, docs/decommission.md)
// and the migration wave tracker (/api/migrations, docs/migration.md).
// Part of the API types by area (docs/dev-areas.md); import from "../api", which re-exports every part.
import type { ReplItem } from "./fabric";

export type DecomDevice = {
  Ref: string; NAA?: string; Groups?: string[] | null; Bytes: number; Snapshot?: boolean;
  Hosts: number; VMs: number; RDMVMs?: number; PVs?: number; Datastores?: string[] | null; Masked: number;
  Cluster?: string; OCP?: string; Namespace?: string;
  /** busy | quiet | idle | short | nodata */
  IO: string; DaysIdle?: number; PeakIOPS?: number; IOScope?: string; Owner?: string;
};
export type DecomHost = { VC: string; Host: string; Cluster: string; Devices: number; VMs: number };
export type DecomVM = { VC: string; Name: string; Cluster: string; Host: string; Datastores: string[] | null; RDMs: number; Devices: number };
export type DecomPV = { Cluster: string; Name: string; Claim: string; Namespace: string; Phase: string; Device: string; Pods: number };
export type DecomMask = { Kind: string; Name: string; Group?: string; Ports?: string; Initiators: number; Hosts?: string[] | null; Devices: number };
export type DecomZone = { Fabric: string; Site: string; VSAN: number; Name: string; ArrayPorts: string[] | null; Initiators: string[] | null; Hosts: string[] | null; Clusters: string[] | null; LoggedIn: number };
export type DecomPort = { Port: string; WWPN: string; Switch?: string; SwPort?: string; Fabric?: string; Zones: number; ZonedLoggedIn: number };
export type DecomESXPath = { VC: string; Host: string; Cluster: string; Paths: number; Active: number };
export type DecomItem = { Kind: string; Object: string; Detail: string; Next: string };
export type DecomOwner = { Owner: string; By: string; Items: DecomItem[]; Count: number };
export type DecomSnap = { Object: string; Kind: string; Count: number };
export type DecomResp = {
  Platform: string; Name: string; Site?: string;
  /** empty | not_yet | cannot_tell */
  Verdict: string; Headline: string; IdleDays: number; IdleIOPS: number;
  Counts: Record<string, number>; Owners: DecomOwner[]; Missing: string[]; Checked: string[];
  Devices: DecomDevice[]; Hosts: DecomHost[]; VMs: DecomVM[]; PVs: DecomPV[]; Masks: DecomMask[]; Zones: DecomZone[];
  Ports: DecomPort[]; ESXPaths: DecomESXPath[]; Repl: ReplItem[]; Snapshots: DecomSnap[];
  Truncated?: Record<string, number>; At: string;
};

export type MigArray = { Platform: string; Name: string };
export type Migration = { ID: string; Name: string; Old: MigArray[]; New: MigArray[]; Created: string; By: string; Note?: string };
export type MigCounts = {
  VMs: number; Old: number; Moved: number; Split: number; Gone: number; NewOnly: number;
  PVs: number; PVOld: number; PVNew: number; Slower: number; PathBad: number; Compared: number;
};
export type MigRow = Migration & { Counts: MigCounts; Error?: string };
export type MigListResp = { Migrations: MigRow[]; Where: string };
export type MigGroup = { Cluster: string; Owner: string; By: string; Kind: string; Total: number; Old: number; Moved: number; Split: number; Gone: number; Slower: number; PathBad: number; Done: number };
export type MigPoint = { At: string; Old: number; Moved: number; Split: number; Gone: number };
export type LatStats = { Median: number; P95: number; Samples: number; From: string; To: string };
export type MigPath = { Devices: number; Unseen: number; MinPaths?: number; Dead: number; Fabrics?: string[] | null; FC: boolean; Zoning: boolean };
export type MigVMRow = {
  VC: string; Name: string; Cluster: string; Host: string; Owner: string;
  /** old | moved | split | gone */
  State: string; OldDevices: number; NewDevices: number; MovedAt?: string; MovedAfter?: string;
  Path?: MigPath; PathState?: string; PathNote?: string; Before?: LatStats; After?: LatStats; LatNote?: string;
  Slower?: boolean; Layer?: string; LayerText?: string;
};
export type MigPVRow = { Cluster: string; Name: string; Claim: string; Namespace: string; Array: string; State: string; Owner: string };
export type MigStatus = {
  Migration: Migration; Start: string; HistoryFrom?: string; Counts: MigCounts; Groups: MigGroup[]; Progress: MigPoint[];
  Rows: MigVMRow[]; Total: number; PVs: MigPVRow[]; PVTotal: number; Notes: string[]; Errors: string[]; SlowRatio: number; At: string;
};

/** The words for a device's I/O over the idle window. Pure, for tests. */
export function ioWords(d: Pick<DecomDevice, "IO" | "DaysIdle" | "PeakIOPS">, days: number): string {
  switch (d.IO) {
    case "busy": return `I/O in the last day${d.PeakIOPS != null ? ` (${Math.round(d.PeakIOPS)} IOPS)` : ""}`;
    case "quiet": return `no I/O for ${d.DaysIdle} day${d.DaysIdle === 1 ? "" : "s"}`;
    case "idle": return `no I/O for ${days}+ days`;
    case "short": return `quiet, numbers for ${d.DaysIdle ?? 0} day${d.DaysIdle === 1 ? "" : "s"} only`;
    default: return "no I/O numbers";
  }
}

/** "62% moved" share of a migration's VMs that are done. Pure, for tests. */
export function migDone(c: Pick<MigCounts, "VMs" | "Moved">): number {
  return c.VMs > 0 ? c.Moved / c.VMs : 0;
}
