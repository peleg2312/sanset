// Array pages: every PowerMax array, PowerFlex system and NetApp cluster (/api/arrays) and one array (/api/arrays/{name}).
// Part of the API types by area (docs/dev-areas.md); import from "../api", which re-exports every part.
import type { Pool } from "./capacity";
import type { ReplItem } from "./fabric";
import type { HealthScore } from "./health";

export type ArrayPlatform = "powermax" | "powerflex" | "ontap" | "vast";
/** An array or cluster a source lists but SANset could not read (docs/unread-arrays.md). */
export type ArrayUnread = { Platform: "powermax" | "ontap"; Array: string; Source: string; State: "failed" | "not_registered" | "pending" | "no_inventory"; Reason: string; Since?: string };
export type ArrayRow = {
  /** Set when not read: every size and count below is then null (unknown, not zero). */
  NotRead?: ArrayUnread;
  Platform: ArrayPlatform; Name: string; Source: string; Label: string;
  /** Data center (docs/sites.md); PowerMax model and code level when Unisphere gave them. */
  Site?: string; Model?: string; Code?: string;
  Groups: number; Volumes: number; LUNs: number; /** PowerFlex snapshots: not in Volumes or LUNs. */ Snapshots?: number; Bytes: number; Hosts: number; Clusters: number; /** NetApp LUNs with no serial from Harvest: their hosts are unknown. */ NoNAA?: number; Ports: number;
  Used: number; Total: number; Pools: number; DaysLeft: number | null; SoonestPool?: string;
  /** Pools with under 7 days of history (or old numbers): no date, "no trend yet". */
  NoTrend?: number;
  IOPS: number | null; /** Groups or volumes: the list's "of N" and the array page's count (arrayUnits). */ UnitCount?: number; Measured: number; Slow: number; Worst: string; WorstNow: number | null; WorstNormal: number | null; WorstRatio?: number;
  Busy?: number | null; Queue?: number | null; Cause?: string;
  Score?: number; Color?: "good" | "fair" | "poor"; Top?: string; Issues?: number; Uncertain?: boolean;
  Repl: number; ReplCrit: number; ReplWarn: number;
};
export type ArraysResp = { Arrays: ArrayRow[]; Total: number; Counts: Partial<Record<ArrayPlatform, number>>; Errors: string[]; At: string };
export type ArrayUnit = {
  ID: string; Pool?: string; Volumes: number; Bytes: number; Hosts: number;
  /** VAST: OpenShift claims on the volume or view ("cluster: ns/claim", up to 3) and how many in all. */
  Claims?: string[] | null; NClaims?: number;
  Now: number | null; Normal: number | null; IOPS: number | null; Ratio?: number; Slow?: boolean;
};
export type ArrayDirector = { ID: string; Busy: number | null; Queue: number | null; Ports: number };
export type ArrayFEPort = { Port: string; Director?: string; WWPN?: string; State?: string; Switch?: string; SwPort?: string; Fabric?: string; Busy?: number | null };
export type ArrayHostRow = { VC: string; Host: string; Cluster: string; LUNs: number };
/** A PowerFlex SDC and the ESXi host it was matched to (Host "" = none). */
/** NetApp cluster components (internal/api/netapp_ha.go): problem lines, what was not read, HA pairs, spares, aggregates. */
export type NABoxLine = { Tone: string; Text: string; Href: string; Kind: string; Node?: string; Aggr?: string };
export type NAPair = { A: string; B: string; PeakA?: number | null; PeakB?: number | null; Sum?: number | null; Metric: string; Tone: string; Text: string; NoTakeover: string; Ready: string; ReadyWhy: string };
export type NAArrayHealth = {
  Lines: NABoxLine[]; NotRead?: string[] | null; Pairs: NAPair[];
  Spares: { Cluster: string; Node: string; Type: string; Spares: number; InUse: number; Shared: boolean }[] | null;
  Aggrs: { Cluster: string; Aggr: string; Node: string; State: string; RAIDType: string; RAIDStatus: string }[] | null;
};
export type ArraySDC = { ID: string; Name: string; IPs: string; GUID: string; State: string; Version: string; OS: string; VC: string; Host: string; Cluster: string; How: string; Volumes: number; OCPCluster?: string; OCPNode?: string };
// The page sends Repl, Clusters and Hosts as lists (they replace the list row's counts).
export type ArrayPageResp = Omit<ArrayRow, "Repl" | "Clusters" | "Hosts"> & {
  Units: ArrayUnit[]; UnitsTotal: number; PoolList: Pool[]; Directors: ArrayDirector[]; FEPorts: ArrayFEPort[]; Repl: ReplItem[];
  Clusters: { VC?: string; Cluster: string; Hosts: number; LUNs: number }[]; Hosts: ArrayHostRow[]; HostsTotal: number;
  Health?: HealthScore; Errors: string[]; At: string;
  /** Not-read array: the devices ESXi and OpenShift see that point at it. */
  UnreadLUNs?: { NAA: string; Kind: string; SizeBytes: number; Hosts: number; Datastores: number; VMs: number; DatastoreNames?: string }[]; UnreadLUNsTotal?: number;
  /** Every array of this name (this one included) when the name is not unique. */
  Same?: { Platform: ArrayPlatform; Name: string; Site?: string }[];
  /** SRDF groups in trouble: the first sample in that state (last 7 days, unix seconds), by storage group. */
  ReplSince?: Record<string, number>;
  /** PowerFlex: every SDC of the system. */
  SDCs?: ArraySDC[];
  /** PowerMax: its masking views (storage group, port group, initiator group). */
  MaskingViews?: { Name: string; SG: string; PG: string; IG: string }[];
  /** NetApp: disks, aggregate and RAID state, HA pairs, LUN volumes that fill. */
  NetApp?: NAArrayHealth | null;
};

export const arrayPlatformName: Record<ArrayPlatform, string> = { powermax: "PowerMax", powerflex: "PowerFlex", ontap: "NetApp", vast: "VAST" };
/** The health score's kind for an array platform. */
export const arrayHealthKind: Record<ArrayPlatform, "powermax" | "powerflex" | "netapp" | "vast"> = { powermax: "powermax", powerflex: "powerflex", ontap: "netapp", vast: "vast" };
/** An array's own page. */
export const arrayHref = (name: string, tab?: string, platform?: string) => {
  // platform tells a NetApp cluster from a PowerFlex system of the same name; "netapp" is "ontap" here.
  const q = [tab && `tab=${encodeURIComponent(tab)}`, platform && `platform=${platform === "netapp" ? "ontap" : encodeURIComponent(platform)}`].filter(Boolean).join("&");
  return `/arrays/${encodeURIComponent(name)}${q ? `?${q}` : ""}`;
};

/** Why in a few words, for a table cell: "not read: no role on it". */
export const notReadShort = (u: ArrayUnread): string =>
  u.State === "not_registered" ? "no role on it, or not registered" : u.State === "failed" ? "its devices could not be read"
    : u.State === "pending" ? "not read yet" : "no LUN or volume labels from Harvest";
/** The array or cluster word for the platform. */
export const notReadWord = (u: ArrayUnread): string => (u.Platform === "ontap" ? "cluster" : "array");
/** "PowerMax 000120000001 not read" for a LUN row or page. */
export const notReadName = (u: ArrayUnread): string => `${arrayPlatformName[u.Platform]} ${u.Array}`;
