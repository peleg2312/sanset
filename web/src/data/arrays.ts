// Array pages: every PowerMax array, PowerFlex system and NetApp cluster (/api/arrays) and one array (/api/arrays/{name}).
// Part of the API types by area (docs/dev-areas.md); import from "../api", which re-exports every part.
import type { Pool } from "./capacity";
import type { ReplItem } from "./fabric";
import type { HealthScore } from "./health";

export type ArrayPlatform = "powermax" | "powerflex" | "ontap";
export type ArrayRow = {
  Platform: ArrayPlatform; Name: string; Source: string; Label: string;
  /** Data center (docs/sites.md); PowerMax model and code level when Unisphere gave them. */
  Site?: string; Model?: string; Code?: string;
  Groups: number; Volumes: number; LUNs: number; /** PowerFlex snapshots: not in Volumes or LUNs. */ Snapshots?: number; Bytes: number; Hosts: number; Clusters: number; /** NetApp LUNs with no serial from Harvest: their hosts are unknown. */ NoNAA?: number; Ports: number;
  Used: number; Total: number; Pools: number; DaysLeft: number | null; SoonestPool?: string;
  /** Pools with under 7 days of history (or old numbers): no date, "no trend yet". */
  NoTrend?: number;
  IOPS: number | null; Measured: number; Slow: number; Worst: string; WorstNow: number | null; WorstNormal: number | null; WorstRatio?: number;
  Busy?: number | null; Queue?: number | null; Cause?: string;
  Score?: number; Color?: "good" | "fair" | "poor"; Top?: string; Issues?: number; Uncertain?: boolean;
  Repl: number; ReplCrit: number; ReplWarn: number;
};
export type ArraysResp = { Arrays: ArrayRow[]; Total: number; Counts: Partial<Record<ArrayPlatform, number>>; Errors: string[]; At: string };
export type ArrayUnit = {
  ID: string; Pool?: string; Volumes: number; Bytes: number; Hosts: number;
  Now: number | null; Normal: number | null; IOPS: number | null; Ratio?: number; Slow?: boolean;
};
export type ArrayDirector = { ID: string; Busy: number | null; Queue: number | null; Ports: number };
export type ArrayFEPort = { Port: string; Director?: string; WWPN?: string; State?: string; Switch?: string; SwPort?: string; Fabric?: string; Busy?: number | null };
export type ArrayHostRow = { VC: string; Host: string; Cluster: string; LUNs: number };
// The page sends Repl, Clusters and Hosts as lists (they replace the list row's counts).
export type ArrayPageResp = Omit<ArrayRow, "Repl" | "Clusters" | "Hosts"> & {
  Units: ArrayUnit[]; UnitsTotal: number; PoolList: Pool[]; Directors: ArrayDirector[]; FEPorts: ArrayFEPort[]; Repl: ReplItem[];
  Clusters: { VC?: string; Cluster: string; Hosts: number; LUNs: number }[]; Hosts: ArrayHostRow[]; HostsTotal: number;
  Health?: HealthScore; Errors: string[]; At: string;
  /** Every array of this name (this one included) when the name is not unique. */
  Same?: { Platform: ArrayPlatform; Name: string; Site?: string }[];
  /** SRDF groups in trouble: the first sample in that state (last 7 days, unix seconds), by storage group. */
  ReplSince?: Record<string, number>;
};

export const arrayPlatformName: Record<ArrayPlatform, string> = { powermax: "PowerMax", powerflex: "PowerFlex", ontap: "NetApp" };
/** The health score's kind for an array platform. */
export const arrayHealthKind: Record<ArrayPlatform, "powermax" | "powerflex" | "netapp"> = { powermax: "powermax", powerflex: "powerflex", ontap: "netapp" };
/** An array's own page. */
export const arrayHref = (name: string, tab?: string, platform?: string) => {
  // platform tells a NetApp cluster from a PowerFlex system of the same name; "netapp" is "ontap" here.
  const q = [tab && `tab=${encodeURIComponent(tab)}`, platform && `platform=${platform === "netapp" ? "ontap" : encodeURIComponent(platform)}`].filter(Boolean).join("&");
  return `/arrays/${encodeURIComponent(name)}${q ? `?${q}` : ""}`;
};
