// Capacity and reclaim: pools, owners, reclaim, NetApp sizing, idle.
// Part of the API types by area (docs/dev-areas.md); import from "../api", which re-exports every part.

/** Pool used share that is critical: Home lists such a pool whatever its growth (server: poolFullCrit). */
export const POOL_FULL = 0.95;
export type Pool = {
  Platform: string; Array: string; Name: string; Used: number; Total: number; Subscribed: number | null;
  GrowthPerDay: number; DaysLeft: number | null; DaysLow: number | null; DaysHigh: number | null; History: [number, number][] | null;
  /** Under 7 days of history: no trend yet (not "not growing"). */
  New?: boolean;
  /** No number since before yesterday: Used and Total are the last known. */
  Stale?: boolean;
  /** Newest number is this many hours old (3 or more): last known, not a reading. */
  AgeHours?: number;
  /** A used-space step from a new definition at an upgrade: the trend is fitted from it on (docs/definition-changes.md). */
  DefChange?: { At: string; Text: string; ID: string };
  /** ONTAP and VAST: subscribed, overcommit %, data reduction and thick volumes (internal/api/capacity_netapp.go); null fields not read. */
  Thin?: PoolThin | null;
};
export type PoolThin = { Subscribed?: number; Overcommit?: number; Reduction?: number; Guaranteed?: number; Thick?: number; Volumes?: number; From?: string };
export type GroupCap = {
  Platform: string; Array: string; Group: string; Devices: number; Bytes: number; Used: number | null; Growth: number | null;
  Owner: string; OwnerBy: string; Owners: number; /** A shared group's owners as one ("ocp-prod-02 (358 namespaces)"). */ Shared?: string;
};
export type OwnerCap = { Owner: string; By: string; Bytes: number; Used: number | null; Growth: number | null; UsedOf: number; Groups: number; Devices: number };
export type CapSummary = {
  Bytes: number; Used: number | null; Growth: number | null; UsedOf: number; Owners: number; Groups: number;
  Top: OwnerCap[] | null; Growers: GroupCap[] | null; NotInUse: OwnerCap; Rules: number; MetricsErr?: string;
};
export type Capacity = { Window: string; Pools: Pool[]; Errors: string[] | null; NoData?: string[] };
// SizeBytes is provisioned; AllocBytes what the array says it holds (null: not reported).
export type ReclaimItem = { Kind: string; Ref: string; Name: string; Where: string; SizeBytes: number; AllocBytes: number | null; Detail: string; Safe: boolean; Reason: string; Array?: string; Groups?: string[] };
export type ReclaimTotal = { Count: number; Safe: number; Bytes: number; AllocBytes: number; AllocKnown: number; NoGroup?: number };
export type Risk = { Kind: string; Count: number; Examples: string[] | null };
export type Reclaim = { Totals: Record<string, ReclaimTotal>; Risks: Risk[]; FabricRead: boolean; Rows: ReclaimItem[]; Total: number; Wheres?: Record<string, number> };
export type NetAppVol = {
  Cluster: string; SVM: string; Volume: string; Aggr: string; LUNs: number; LUNBytes: number; WrittenBytes: number; SizeBytes: number;
  ReservePct: number; SnapBytes: number; OverwriteBytes: number; NeedBytes: number; RightBytes: number; Dir: "shrink" | "grow"; Change: number;
  AutosizeMode: string; SnapPolicy: string; AutosizeMax: number; Autosize: boolean; Why: string; Detail: string;
};
export type NetAppSizing = {
  Checked: number; Fine: number; Shrink: { Count: number; Bytes: number }; Grow: { Count: number; Bytes: number }; GrowAuto: number; Unsure?: number;
  Rows: NetAppVol[]; Total: number; Errors: string[] | null;
};

/** No I/O for 30 days (/api/reclaim/idle): objects that hold space and did no I/O. */
export type IdleItem = {
  Platform: "powermax" | "powerflex" | "netapp"; Kind: "group" | "volume" | "lun"; Array: string; Name: string; Where: string; Ref: string;
  Devices: number; SizeBytes: number; UsedBytes: number | null; PeakIOPS: number; Hosts: number; VMs: number; PVs: number;
  Users: string[] | null; Owner: string; OwnerBy: string; Note: string;
};
export type IdleResp = {
  Totals: Record<string, { Count: number; Bytes: number }>; Young: Record<string, number>; NoData: Record<string, number>;
  Days: number; FloorIOPS: number; Rows: IdleItem[]; Total: number; Errors: string[] | null; At: string;
};

/** Capacity surge (internal/api/surge.go): GET /api/capacity/surges. */
export type SurgeBy = { Kind: "sg" | "volume"; Name: string; Grew: number; Claims?: string[]; Namespaces?: string[] };
export type Surge = { Platform: string; Array: string; Pool: string; Grew: number; Usual: number; Used: number; Total: number; Top: SurgeBy[]; Share: number; Text: string };
export type Surges = { Surges: Surge[]; Pools: number; SurgeTB: number; SurgePct: number; Errors: string[] | null; At: string };
/** PVC fullness (internal/api/pvcfull.go): GET /api/ocp/pvcfull. */
export type PVCFull = { Cluster: string; Namespace: string; Claim: string; Used: number; Capacity: number; Pct: number; Array?: string };
export type PVCFullResp = { Full: PVCFull[]; Empty: PVCFull[]; FullN: number; EmptyN: number; FullBy?: Record<string, number>; EmptyBy?: Record<string, number>; Claims: number; Clusters: string[]; FullPct: number; EmptyPct: number; EmptyGiB: number; At: string };

/** Capacity search (internal/api/capfind.go): GET /api/capacity/find and /api/capacity/overview. */
export type CapKind = "array" | "pool" | "group" | "owner" | "datastore" | "dscluster" | "volume" | "quota";
export type CapRow = {
  Kind: CapKind; Platform: string; Name: string; Array: string; VC?: string; Parent?: string;
  Size: number; Used: number | null; Free: number | null; Pct: number | null; Growth: number | null; DaysLeft: number | null;
  Count: number; VMs?: number; NAA?: string; UsedBy?: string; Trend?: "new" | "stale";
  /** Array rows with more than one pool: the pool DaysLeft is for (the array's first pool to fill). */
  FirstPool?: string;
  /** NetApp LUN volume and VAST quota rows: why it is listed, and how bad (crit, warn). */
  Note?: string; Tone?: string;
  /** Datastores with vSphere's numbers (UsedBy "vsphere"): what the array holds for the LUN, what thin disks may grow to, and that over Size. */
  ArrayUsed?: number | null; Provisioned?: number | null; Overcommit?: number | null;
};
export type CapFind = { Rows: CapRow[]; Total: number; Kinds: Partial<Record<CapKind, number>>; Errors?: string[] };
export type CapOverview = {
  Used: number; Total: number; Free: number; Pools: number; Arrays: number; Soon: CapRow[]; Full: number;
  /** Pools full within Warn days (Soon holds the first 8). */ SoonN?: number;
  Growers: CapRow[]; Shrinkers: number; Datastores: number; DatastoreBytes: number; Warn: number; Errors?: string[];
  /** Pools with no runway yet (too new, or old numbers). */
  NoTrend?: number;
  /** Arrays and clusters sources list but SANset could not read: not in Arrays, not zero capacity. */
  NotRead?: number;
};
/** Performance headroom (GET /api/capacity/headroom, docs/headroom.md). Busy: the busiest daily p95 of the last 7 days. */
export type HeadroomRow = {
  Platform: string; Kind: "director" | "port" | "node" | "aggr" | "pool"; Array: string; Name: string; Unit: string;
  Busy: number; Limit: number; Left: number; GrowthPerMonth: number | null; DaysLeft: number | null; New?: boolean;
  Hosts?: number; MoreHosts?: number | null; State: "ok" | "warn" | "bad"; Daily?: number[];
};
export type HeadroomArray = { Platform: string; Array: string; Hosts: number; MoreHosts?: number | null; Limiting?: string; DaysLeft?: number | null; Soonest?: string; Over: number };
export type Headroom = {
  Window: string; Rows: HeadroomRow[]; Total: number; Kinds: Record<string, number>; Arrays: HeadroomArray[] | null;
  Limits: Record<string, number>; Errors?: string[]; NotRead?: string[]; Text?: string[];
};
