import { forgetAnswers } from "./persist";
import { num } from "./format";
// Types mirror the Go JSON (field names as in internal/topology).
export type VMRow = { VC: string; Name: string; Cluster: string; Host: string; Datastore: string; DatastoreNAA: string; RDMs: number; Paths: number; BlindPaths: number; Fabrics: number };
export type HostRow = { VC: string; Name: string; Cluster: string; FI: string; HBAs: number; LUNs: number; VMs: number };
export type LUNRow = { NAA: string; Kind: string; RDMNoHosts: boolean; Hosts: number; Datastores: number; RDMVMs: number; VMs: number; DatastoreNames: string; SizeBytes: number; Array: string; Device: string; Group: string; RDMNames: string;
  System?: string; Volume?: string }; // NetApp cluster and svm/volume/lun, or PowerFlex system and volume
export type Target = {
  WWPN: string; Switch: string; SwitchPort: string; Zone: string; Array?: string; FEPort?: string; Vendor?: string;
  /** The ONTAP FC LIF with this WWPN, when Harvest lists it (fc_lif_labels). */
  Cluster?: string; SVM?: string; LIF?: string; HomeNode?: string; HomePort?: string; LIFState?: string;
};
/** Where a device lives: PowerMax, PowerFlex (over IP, by the SDC), NetApp ONTAP, or not known. */
export type Platform = "powermax" | "powerflex" | "netapp" | "";
export type PathRow = {
  VM: string; VC: string; Host: string; Cluster: string; FI: string; WWPN: string; NAA: string; Via: string; LUNKind: string; HostSeesLUN: boolean;
  Fabric: string; Switch: string; SwitchPort: string; VSAN: number; Targets: Target[] | null; ZonesRead: boolean; UCSDomain: string; FISide: string;
  Array: string; Device: string; StorageGroups: string[] | null;
  Platform?: Platform; FabricPolled?: boolean; PFSystem?: string; PFPool?: string; PFVolume?: string; NetAppSerial?: string;
  NetApp?: NALUN; // the ONTAP LUN behind a NetApp device (Harvest's labels, in the topology)
};
export type NALUN = { Cluster: string; SVM: string; Volume: string; LUN: string; Node: string; SizeBytes: number; Aggr: string };
export type Issue = { Kind: string; VC: string; Object: string; Detail: string };
export type VMDetail = {
  VC: string; Name: string; URL: string; Host: string; Cluster: string; FI: string; HostURL: string;
  Datastore: string; DatastoreCluster: string; DatastoreNAA: string; DatastoreSize: number;
  RDMs: string[] | null; Paths: PathRow[] | null; SharedDatastoreVMs: string[] | null; Issues: Issue[] | null;
  /** Every datastore the export names for the VM, home first; NAAs empty for NFS and vSAN. */
  Datastores?: VMDatastore[] | null;
};
export type VMDatastore = { Name: string; Cluster: string; Home: boolean; SizeBytes: number; NAAs: string[] | null; NotSAN?: string };
export type HBAHop = { WWPN: string; Fabric: string; Switch: string; Port: string; Zones: number; UCSDomain: string; FISide: string; Profile: string };
export type HostDetail = HostRow & { URL: string; WWPNs: string[] | null; Fabric: HBAHop[] | null; VMNames: string[] | null; Issues: Issue[] | null; UsedLUNs: number; SeenLUNs: number; VMList: { Name: string; Datastore: string; RDMs: number; FC?: boolean }[] | null };
export type DeleteCheck = { Verdict: string; Reason: string; Checked: string[]; Missing: string[]; Hold?: string[] };
export type PFVolume = { System: string; Name: string; Pool: string; Type: string; Snapshot: boolean; SDCs: { SDC: string; IP: string; OS: string }[] | null };
export type PVCRef = { Cluster: string; PV: string; Claim: string; Phase: string; Pods: string[] | null };
export type PMVolume = { Unisphere: string; Array: string; Device: string; Name: string; SizeBytes: number; StorageGroups: string[] | null };
export type LUNDetail = LUNRow & { PowerFlex: PFVolume | null; PowerMax: PMVolume | null; NetApp?: NALUN | null; PVCs: PVCRef[] | null; OpenShift: boolean; DatastoreRefs: string[] | null; RDMVMRefs: string[] | null; HostRefs: string[] | null; VMRefs: string[] | null; VMCountNote?: string; Delete: DeleteCheck };
export type PVRow = {
  Cluster: string; PV: string; Claim: string; Namespace: string; StorageClass: string; Driver: string; Phase: string; Backend: string; Linked: boolean;
  Handle: string; SizeBytes: number; Pods: number; PodNames: string; NAA: string; Array: string; Device: string; Group: string; PFSystem: string; PFVolume: string; PFPool: string; ONTAPVolume: string; NASVolume?: string;
};
export type OCPCluster = {
  Name: string; Collected: string; PVs: number; Bound: number; Unbound: number; NoPods: number; Unlinked: number; Pods: number; Namespaces: number; SizeBytes: number;
  Backends: Record<string, number>; BackendBytes: Record<string, number>;
};
export type OCPSummary = { Clusters: OCPCluster[] | null; Namespaces: { Cluster: string; Namespace: string; PVs: number; SizeBytes: number }[] | null; StorageClasses: { Name: string; N: number }[] | null };
/** A search hit. Ref is the object's key (vm, host, datastore, lun, pvc, vcenter) or the page to open ("/..."). System: a LUN hit's array or PowerFlex system. */
/** A search hit. Page, when set, is the page it opens (a datastore: its LUN page, with the VMs on it). */
export type Hit = { Kind: string; Ref: string; Name: string; Where?: string; System?: string; Page?: string };
/** Where a search hit opens. */
export function hitLink(h: Hit): string {
  return h.Page || refLink(h.Kind, h.Ref);
}
export type Summary = {
  Summary: { VCenters: number; Clusters: number; Hosts: number; VMs: number; Datastores: number; LUNs: number; LUNsByKind: Record<string, number>; Issues: Record<string, number>; BuiltAt: string };
  Snapshot: { SHA256: string; Loaded: string };
  /** Which kinds of source the site has (configured, or in the topology). */
  Present?: Present;
};
export type Present = { VMware: boolean; Aria: boolean; PowerMax: boolean; PowerFlex: boolean; NetApp: boolean; MDS: boolean; UCS: boolean; OpenShift: boolean };
export type Page<T> = { Rows: T[]; Total: number };
/** SAN health checks (internal/topology/checks.go, internal/api/checks.go). */
export type CheckRow = {
  ID: string; Area: string; Title: string; Severity: "crit" | "warn" | "info"; Why: string; Fix: string;
  Ran: boolean; Note: string; Findings: number; Newest: string; Open: number; Ignored: number;
  /** Snoozed or in a maintenance window now (not in Open); Acked: open and acknowledged. */
  Muted?: number; Acked?: number;
};
export type ChecksResp = { Checks: CheckRow[] | null; Open: number; Ignored: number; Muted?: number; Acked?: number; Failing: number; Passing: number; NotRun: number; BuiltAt: string };
/** What people said about a finding or root cause (docs/triage.md). */
export type MaintWindow = { id: string; object: string; from: string; to: string; reason?: string; by?: string; at?: string };
export type TriageState = {
  Ack?: boolean; AckBy?: string; AckAt?: string; Note?: string; Assignee?: string; SnoozeUntil?: string; Snoozed?: boolean; Maint?: MaintWindow;
};
export type TriageMark = { key: string; ack: boolean; ack_by?: string; ack_at?: string; note?: string; assignee?: string; snooze_until?: string; by?: string; at?: string };
export type TriageResp = {
  can_edit: boolean; why?: string; marks: TriageMark[];
  windows: (MaintWindow & { state: "active" | "planned" | "ended" })[];
  audit: { at: string; user: string; key: string; what: string }[];
};
/** One change to the triage state (POST /api/triage). */
export type TriageReq = {
  action: "ack" | "unack" | "assign" | "snooze" | "unsnooze" | "note" | "window" | "unwindow";
  key?: string; note?: string; assignee?: string; until?: string; id?: string; object?: string; from?: string; to?: string; reason?: string;
};
export async function postTriage(req: TriageReq): Promise<TriageResp> {
  const r = await fetch("/api/triage", { method: "POST", headers: { Accept: "application/json", "Content-Type": "application/json" }, body: JSON.stringify(req) });
  if (!r.ok) {
    let msg = `HTTP ${r.status}`;
    try { msg = (await r.json()).Error ?? msg; } catch { /* not JSON */ }
    throw new ApiError(r.status, msg);
  }
  return r.json() as Promise<TriageResp>;
}
/** Certificates, licences and contracts ending (/api/expiries, docs/expiry.md). */
export type ExpiryItem = { Kind: string; Name: string; Source?: string; Note?: string; Ends: string; DaysLeft: number; Level: "crit" | "warn" | "note" | "ok"; Manual?: boolean };
export type Expiries = { Items: ExpiryItem[]; Crit: number; Warn: number; Note: number; NoteDays: number; WarnDays: number; CritDays: number; Error?: string };
export type Expiry = { name: string; kind?: string; ends: string; note?: string };
/** A change in a source's answers (docs/drift.md). */
export type DriftItem = {
  Source: string; Instance: string; Version: string; Call: string; Field: string; Change: "missing" | "type" | "new"; Used: boolean;
  Detail?: string; Since: string; Severity: "crit" | "warn" | "info"; Text: string;
};
/** Storage with no copy (/api/protection, docs/protection.md). */
export type ProtGap = { Platform: string; System: string; Object: string; Bytes: number; Devices?: number; Backing?: string; Owner: string; OwnerBy: string; Why: string };
export type ProtResp = {
  Items: ProtGap[]; Total: number; Owners: { Owner: string; Gaps: number; Bytes: number }[];
  Counts: Record<string, { Checked: number; Gaps: number; Bytes: number }>; NotChecked: string[] | null; Errors?: string[]; At: string;
};
export type CheckIgnore = { check: string; object: string; reason: string; by?: string; at?: string };
export type Finding = { Check: string; Object: string; Detail: string; FirstSeen: string; Refs: string[] | null; Ignored?: CheckIgnore; Key?: string; Triage?: TriageState };
/** One recorded change: it happened between Since and At (two topology builds). */
export type Change = { ID: number; At: string; Since: string; Kind: string; Action: string; Object: string; Detail: string; Refs: string[] | null };
export type ChangePage = { Rows: Change[] | null; Total: number; Kinds: Record<string, number>; From: string };
export const changeKinds: [string, string][] = [
  ["login", "Logins"], ["port", "Ports"], ["zone", "Zoning"], ["masking", "Masking"], ["sg", "Storage groups"], ["device", "Devices"],
  ["rdm", "RDMs"], ["datastore", "Datastores"], ["vm", "VMs"], ["host", "Hosts"], ["powerflex", "PowerFlex"], ["openshift", "OpenShift"],
  ["ucs", "UCS"], ["ems", "ONTAP events"], ["version", "Versions"], ["config", "Switch config"], ["problem", "Problems"], ["source", "Sources"],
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
    case "rollout":
      return `/rollouts?id=${enc(key)}`;
  }
  return "";
}
export type Series = { Labels: Record<string, string>; Points: [number, number][] };
export type Latency = { Range: string; Step: string; Series: Record<string, Series[]> };

export class ApiError extends Error {
  constructor(public status: number, message: string) {
    super(message);
  }
}

export async function api<T>(path: string, signal?: AbortSignal): Promise<T> {
  const r = await fetch(path, { signal, headers: { Accept: "application/json" } });
  if (r.status === 401) window.dispatchEvent(new Event("sanset:signed-out"));
  if (!r.ok) {
    let msg = `HTTP ${r.status}`;
    try {
      msg = (await r.json()).Error ?? msg;
    } catch {
      /* not JSON */
    }
    throw new ApiError(r.status, msg);
  }
  return r.json() as Promise<T>;
}

export const enc = encodeURIComponent;

export function qs(params: Record<string, string | number | boolean | undefined>): string {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    if (v === undefined || v === "" || v === false) continue;
    p.set(k, v === true ? "1" : String(v));
  }
  const s = p.toString();
  return s ? `?${s}` : "";
}

// "vc-a/db01" -> link into the app.
/** The name in a "vc/name" ref (the name may hold "/"). */
export function refName(ref: string): string {
  const i = ref.indexOf("/");
  return i < 0 ? ref : ref.slice(i + 1);
}

export function refLink(kind: string, ref: string): string {
  if (ref.startsWith("/")) return ref; // storage groups, arrays, switches, ports, NetApp and PowerFlex objects
  if (kind === "pvc" && ref.startsWith("ocp:")) {
    // A claim with no block device: its row on the OpenShift volumes page.
    const [cluster, ...pv] = ref.slice(4).split("/");
    return `/ocp?cluster=${enc(cluster)}&q=${enc(pv.join("/"))}`;
  }
  if (kind === "lun" || kind === "pvc") return `/luns/${enc(ref)}`;
  const [vc, ...rest] = ref.split("/");
  const name = rest.join("/");
  if (kind === "vm") return `/vms/${enc(vc)}/${enc(name)}`;
  if (kind === "host") return `/hosts/${enc(vc)}/${enc(name)}`;
  // A datastore by name only (a change record): the LUN list finds LUNs by datastore name.
  if (kind === "datastore") return `/luns${qs({ q: name })}`;
  return "/";
}

// Number, size and time formatters live in format.ts (tested under Node: web/test/format.test.ts).
export { bytes, num, ms, kilo, iopsShort, ratio, fmtTime, fmtDateTime, fmtDayMonth, fmtDate, fmtDayHeading, localDate, browserTimeZone, copyText } from "./format";

// Short device id as storage people say it: last 5 hex digits of a PowerMax NAA.
export function shortNAA(naa: string): string {
  return naa.length > 12 ? `…${naa.slice(-8)}` : naa;
}

export const issueText: Record<string, string> = {
  path_host_blind: "VM path where the host does not see the LUN",
  lun_conflict: "LUN that is both a datastore and an RDM",
  rdm_no_hosts: "RDM that no host sees (stale)",
  vm_unknown_host: "VM whose host is missing from the export",
  vm_unknown_datastore: "VM whose datastore is missing from the export",
  datastore_without_naa: "Datastore with no LUN",
  hba_not_logged_in: "HBA not logged in to any polled switch",
  hba_not_zoned: "HBA in no active zone",
  zone_member_unresolved: "Zone member without a pWWN",
  powerflex_volume_unmapped: "PowerFlex volume mapped to no SDC",
  powerflex_unmapped_in_use: "PowerFlex volume ESXi uses, mapped to no SDC",
  pv_unbound: "Released OpenShift PV still holding storage",
  single_fabric: "VM with storage on one fabric only",
  zone_member_offline: "Active zone with a member that is logged in nowhere",
};
export type Switch = { Name: string; Fabric: string; Collected: string; ZonesRead: boolean; Ports: number; PortsUp: number; Logins: number; HostHBAs: number };
export type PortLogin = { WWPN: string; VC: string; Host: string; Zones: number };
export type SwitchPort = { Port: string; State: string; Mode: string; Speed: string; VSAN: number; Logins: PortLogin[] | null };
export type FI = { Domain: string; Side: string; VHBAs: number; Uplinks: number; UplinksUp: number; ESXiHBAs: number };
export type FabricOverview = { Switches: Switch[] | null; FIs: FI[] | null };
export type SwitchDetail = Switch & { PortList: SwitchPort[] | null };
export type ImpactVM = { VC: string; Name: string; Host: string; Cluster: string; Devices: number };
export type ImpactCluster = { Cluster: string; LoseAccess: number; LoseRedundancy: number };
export type ImpactTransit = { Switches: string[]; ISLPorts: number; Crossing: number; Note: string };
export type Impact = { Target: string; Lanes: number; Unknown: number; UnknownWhy?: "zoning" | "hba" | "ucs"; Transit?: ImpactTransit | null; ByZoning?: number; ByZoningNote?: string; LoseAccessCount: number; LoseRedundancyCount: number; LoseAccess: ImpactVM[] | null; LoseRedundancy: ImpactVM[] | null;
  Clusters: ImpactCluster[] | null; Cluster: string; LoseAccessTotal: number; LoseRedundancyTotal: number; AccessOffset: number; RedundancyOffset: number; Limit: number;
  PowerFlex?: PFImpact | null };
/** PowerFlex part of an impact (internal/topology/impact_pflex.go). Verdict: survivable | check first | lose access | management only. */
export type PFImpact = { Verdict: string; Reasons: string[] | null; Domains: PFDomain[] | null; Volumes: number; VolumeList: string[] | null;
  SDCs: string[] | null; SDCCount: number; Hosts: number; VMs: number; PVs: string[] | null; PVCount: number; Note: string };
export type PFDomain = { System: string; PD: string; SDSDown: string[] | null; AlreadyDown: string[] | null; SDSTotal: number; FaultSets: number; Pools: string[] | null; ReadAt: string };
// GET /api/problems: critical issues beyond slow storage (replication, switches, full pools, parts), from the health scores.
export type Problem = { Rule: string; Category: string; Title: string; Detail: string; Link: string; Objects: string[] | null; Count: number };
export type Problems = { Problems: Problem[]; Errors: string[]; At: string };
/** Pool used share that is critical: Home lists such a pool whatever its growth (server: poolFullCrit). */
export const POOL_FULL = 0.95;
export type Pool = {
  Platform: string; Array: string; Name: string; Used: number; Total: number; Subscribed: number;
  GrowthPerDay: number; DaysLeft: number | null; DaysLow: number | null; DaysHigh: number | null; History: [number, number][] | null;
};
export type GroupCap = {
  Platform: string; Array: string; Group: string; Devices: number; Bytes: number; Used: number | null; Growth: number | null;
  Owner: string; OwnerBy: string; Owners: number;
};
export type OwnerCap = { Owner: string; By: string; Bytes: number; Used: number | null; Growth: number | null; UsedOf: number; Groups: number; Devices: number };
export type CapSummary = {
  Bytes: number; Used: number | null; Growth: number | null; UsedOf: number; Owners: number; Groups: number;
  Top: OwnerCap[] | null; Growers: GroupCap[] | null; NotInUse: OwnerCap; Rules: number; MetricsErr?: string;
};
export type Capacity = { Window: string; Pools: Pool[]; Errors: string[] | null; NoData?: string[] };
// SizeBytes is provisioned; AllocBytes what the array says it holds (null: not reported).
export type ReclaimItem = { Kind: string; Ref: string; Name: string; Where: string; SizeBytes: number; AllocBytes: number | null; Detail: string; Safe: boolean; Reason: string; Array?: string; Groups?: string[] };
export type ReclaimTotal = { Count: number; Safe: number; Bytes: number; AllocBytes: number; AllocKnown: number };
export type Risk = { Kind: string; Count: number; Examples: string[] | null };
export type Reclaim = { Totals: Record<string, ReclaimTotal>; Risks: Risk[]; FabricRead: boolean; Rows: ReclaimItem[]; Total: number };
export type HeatRow = { Platform: string; Array: string; Name: string; Latency: (number | null)[]; IOPS: (number | null)[]; Baseline: number | null; Worst: number };
export type Heatmap = { Range: string; Cell: string; Cells: number[]; Rows: HeatRow[]; Total: number; Errors: string[] | null; RatioFloorMs?: number };
export type SourceStatus = {
  Name: string; Type: string; URL: string; Interval: string; Status: string; Why: string; LastSuccess: number | null;
  Duration: number | null; Objects: number | null; Calls: number | null; LagSeconds: number | null; Progress: number | null; FailuresHour: number | null; Version: string;
  MaxSessions: number; MaxCallsPerSecond: number; CallsPerMinute: number | null; BusyHour: number | null;
  CertExpiry?: number; Drift?: DriftItem[];
};
export type Sources = { Sources: SourceStatus[]; Metrics: boolean; Error: string };
/** How old each source's newest numbers are (/api/freshness, docs/freshness.md). */
export type SourceAge = {
  Type: string; Name: string; Label: string; LastSuccess: number | null; AgeSeconds: number | null; LimitSeconds: number;
  Stale: boolean; Covers: string[] | null; Note: string;
};
export type Freshness = { Now: number; StaleCount: number; Sources: SourceAge[]; Arrays: Record<string, string>; PowerFlex: Record<string, string>; Aria?: Record<string, string>; Error: string };

export type Me = { auth: boolean; user?: string; name?: string };

/** Who is signed in. null = sign-in is on and nobody is signed in. */
export async function fetchMe(): Promise<Me | null> {
  const r = await fetch("/api/me", { headers: { Accept: "application/json" } });
  if (r.status === 401) return null;
  if (!r.ok) throw new ApiError(r.status, `HTTP ${r.status}`);
  return r.json();
}

export async function signIn(username: string, password: string): Promise<void> {
  const r = await fetch("/api/login", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ username, password }) });
  if (!r.ok) {
    let msg = "Sign-in failed. Try again.";
    try {
      msg = (await r.json()).error ?? msg;
    } catch {
      /* not JSON */
    }
    throw new ApiError(r.status, msg);
  }
}

export async function signOut(): Promise<void> {
  forgetAnswers(); // no estate data left in this browser after signing out
  await fetch("/api/logout", { method: "POST" });
}

// Metric side of the SAN path and the estate (internal/api/estate.go).
export type Measure = { Now: number | null; Normal: number | null };
/** Average I/O size (KB) and reads as % of I/Os, 15-minute averages; left out when not reported. */
export type IOMix = { IOKB?: number; ReadPct?: number };
export type GroupHealth = Measure & IOMix & { Array: string; Name: string; IOPS: number | null; Read?: number | null };
export type VolumeHealth = Measure & IOMix & { NAA: string; Platform: Platform; System: string; Pool: string; Name: string; Node: string; Read: number | null; IOPS: number | null };
export type PortHealth = { Switch: string; Port: string; Util: number | null; CRC: number | null; TxWait?: number | null };
export type FEPortHealth = { Array: string; Port: string; Busy: number | null; BusyWarn: number; BusyBad: number };
export type HopHealth = {
  FEPorts?: FEPortHealth[] | null;
  Write: Measure; Read?: Measure; ReadNow: number | null; PeakNow: number | null; IOPSNow: number | null;
  Groups: GroupHealth[] | null; Volumes?: VolumeHealth[] | null; Ports: PortHealth[] | null; Errors: string[] | null; SlowMs: number; SlowRatio: number;
};
export type SlowVM = Measure & { VC: string; Name: string; Cluster: string; Host: string; Datastore: string; Fabrics: number; Cause: string };
// A root cause on Home: director (busy PowerMax front end), array (several slow groups), group, pool (PowerFlex),
// aggr (ONTAP aggregate), fabric (slow-drain or busy host ports), host (VMs slow, storage normal),
// writepend (PowerMax cache near its write-pending limit), srdf (SRDF/S write time; Group is the RDF group).
export type CauseKind = "director" | "writepend" | "srdf" | "array" | "group" | "pool" | "aggr" | "fabric" | "host";
export type Cause = Measure & {
  Key: string; Kind: CauseKind; Platform?: string; Array: string; Group: string; Host: string;
  Busy?: number; Items?: string[]; Rebuilding?: boolean; Pending?: number; RDFTime?: number; Remote?: string; Members?: string[]; Objects?: number; Hosts?: number; VMsOn?: number;
  VMs: string[] | null; Count: number; Triage?: TriageState;
};
export type ArrayHealth = { Array: string; IOPS: number; Groups: number; SlowGroups: number; Worst: string; WorstNow: number | null; Ratio: number; Busy?: number; Cause?: "director" | "writepend" | "srdf" | "array" | "group" };
export type Estate = {
  SlowMs: number; SlowRatio: number; Slow: SlowVM[] | null; SlowTotal: number; Causes: Cause[] | null;
  /** Slow in Aria but not in the vCenter exports (unread export, other name): not in SlowTotal, cannot be listed. */
  SlowOutside?: number;
  Arrays: ArrayHealth[] | null; Groups: GroupHealth[] | null; Errors: string[] | null; At: string;
  // Causes and Groups are cut on a bad day (300 causes, 2000 groups); these count them all.
  CausesTotal?: number; GroupsTotal?: number; HostSideHosts?: number; HostSideVMs?: number; StorageCauses?: number;
  // SlowCapped: only the 500 worst VMs were checked against a normal (no stored VM baselines yet): SlowTotal is a floor.
  SlowCapped?: boolean;
  // Aria down: slow VM numbers are the last known (VMsAsOf) or not known at all.
  // StaleVCs: only these vCenters' VMs (one Aria down); absent means every VM.
  VMsAsOf?: string; VMsUnknown?: boolean; StaleVCs?: string[];
  // PowerMax arrays whose Unisphere is late: their rows are its last numbers, as of that time.
  ArraysAsOf?: Record<string, string>;
};
/** /api/estate/slow: the slow VMs without root causes (Cause is empty), fast. */
export type SlowList = Pick<Estate, "SlowMs" | "SlowRatio" | "Slow" | "SlowTotal" | "SlowOutside" | "VMsAsOf" | "VMsUnknown" | "StaleVCs" | "At"> & {
  Listed?: number; // how many of the slowest are listed before the filters (Slow holds those that match)
};
export type VMStat = {
  Write: number | null; Read?: number | null; IOPS: number | null; Spark: number[] | null;
  WriteNormal?: number | null; ReadNormal?: number | null;
  IOKB?: number; ReadPct?: number; // storage groups: I/O size and read share
  // Trident ontap-san PVs (/api/ontapstats): the NVMe namespace or LUN Harvest knows by the FlexVol name.
  Kind?: string; Cluster?: string; SVM?: string; Path?: string; Subsystem?: string;
  // The FlexVol name is on more than one cluster or SVM ("cluster/svm" each), so no numbers.
  Ambiguous?: string[];
};

/** "32 KB I/O, 70% reads": one short line, or "" when neither is known. */
export function ioMixText(m: IOMix | null | undefined): string {
  if (!m) return "";
  const kb = m.IOKB == null ? "" : `${m.IOKB < 10 ? m.IOKB.toFixed(1) : Math.round(m.IOKB)} KB I/O`;
  const rd = m.ReadPct == null ? "" : `${Math.round(m.ReadPct)}% reads`;
  return [kb, rd].filter(Boolean).join(", ");
}


/** Health of a latency against its normal: crit = slow by the API's rule, warn = drifting. */
export function latState(now: number | null | undefined, normal: number | null | undefined, slowMs = 5, ratio = 2): "crit" | "warn" | "ok" | "none" {
  if (now == null) return "none";
  const n = normal ?? 0;
  if (now >= slowMs && (n === 0 || now >= ratio * n)) return "crit";
  if (now >= slowMs / 2 && n > 0 && now >= 1.5 * n) return "warn";
  return "ok";
}

/** Short array label: PowerMax serials are long; storage people say the last 4 digits. */
/** Platform of a device from its id alone (for lists): PowerMax and NetApp by NAA prefix, PowerFlex by eui. */
export function platformOf(naa: string): Platform {
  const n = naa.toLowerCase();
  if (n.startsWith("naa.60000970")) return "powermax";
  if (n.startsWith("naa.600a0980")) return "netapp";
  if (n.startsWith("eui.")) return "powerflex";
  return "";
}
export const platformName: Record<Platform, string> = { powermax: "PowerMax", powerflex: "PowerFlex", netapp: "NetApp", "": "Other" };

export function arrayLabel(a: string): string {
  return /^\d{9,}$/.test(a) ? `PMAX …${a.slice(-4)}` : a;
}

/** Server sentences name arrays by serial ("PowerMax 000120000020"): the short label, as everywhere else. */
export function serialsShort(t: string): string {
  return t.replace(/\b(?:PowerMax )?(\d{9,})\b/g, (_, a: string) => arrayLabel(a));
}

/** A source's name for people. The collector's topology build reports as a kuparashit source named after its
 * export folder ("/var/lib/sanset/inventory/kuparashit"): beside the kuparashit API source it reads "topology build". */
export function srcName(name: string): string {
  return name.includes("/") ? "topology build" : name;
}

/** "500" or, when only the worst were checked against a normal, "500+". */
export function slowCount(e: { SlowTotal: number; SlowCapped?: boolean } | undefined): string {
  return `${num(e?.SlowTotal ?? 0)}${e?.SlowCapped ? "+" : ""}`;
}
export type VMLoad = { VC: string; Name: string; Host: string; Write: Measure; IOPS: Measure };
export type DevicePath = {
  Host: string; WWPN: string; Fabric: string; Switch: string; Port: string; Zone: string; Target: string; TargetSwitch: string; TargetPort: string;
  LoggedIn: boolean; Zoned: boolean; Sees: boolean;
};
export type DeviceHealth = {
  SlowMs: number; SlowRatio: number; Groups: GroupHealth[] | null; IOPSNormal: number | null; VMs: VMLoad[] | null; VMsTotal: number;
  Volumes?: VolumeHealth[] | null; // the NetApp LUN (Harvest) or PowerFlex volume behind the device
  Ports: PortHealth[] | null; Paths: DevicePath[] | null; PathsFrom: number; Errors: string[] | null;
};

// VM diagnosis (GET /api/vms/{vc}/{name}/diagnosis): every hop with its numbers and a verdict.
export type DiagState = "bad" | "warn" | "ok" | "nodata";
export type DiagCheck = { Label: string; Unit: "ms" | "%" | "x" | "count" | "iops" | "MB/s" | "GB" | "per s" | "KB" | "text"; Now: number | null; Peak: number | null; Normal: number | null; Warn: number; Bad: number; State: DiagState; Note: string };
export type DiagItem = { Name: string; Sub: string; Fabric: string; Link: string; Status: DiagState; Checks: DiagCheck[] };
export type DiagHop = { Key: string; Layer: string; Status: "cause" | "suspect" | "confirms" | "ok" | "nodata"; Why: string; Items: DiagItem[] | null };
export type Diagnosis = {
  VC: string; Name: string;
  VM: { WriteNow: number | null; WriteNormal: number | null; WritePeak: number | null; ReadNow: number | null; ReadNormal?: number | null; IOPSNow: number | null; Slow: boolean; SlowRead?: boolean };
  Verdict: { State: "cause" | "clean" | "nodata"; Layer: string; Case: string; Title: string; Detail: string; Next: string[] | null; Also: string[] | null };
  Hops: DiagHop[];
  Neighbours: { Array: string; Group: string; IOPS: number; Normal: number }[] | null;
  NotCollected: string[] | null;
  PathsDown: number;
  Errors: string[] | null;
};

/** POST JSON to the API and read JSON back. */
export async function postJSON<T>(path: string, body: unknown, signal?: AbortSignal): Promise<T> {
  const r = await fetch(path, { method: "POST", signal, headers: { Accept: "application/json", "Content-Type": "application/json" }, body: JSON.stringify(body) });
  if (r.status === 401) window.dispatchEvent(new Event("sanset:signed-out"));
  if (!r.ok) {
    let msg = `HTTP ${r.status}`;
    try {
      msg = (await r.json()).Error ?? msg;
    } catch {
      /* not JSON */
    }
    throw new ApiError(r.status, msg);
  }
  return r.json() as Promise<T>;
}

// The assistant (internal/api/ai.go). By is the model's name, or "sanset"
// when the answer was written without a model.
export type AIStatus = { Model: string; Examples: string[]; Brain?: AIBrain };
// The team brain Ask SANset uses (internal/api/ai.go); absent when there is none.
export type AIBrain = { Name: string; Project: string; Commit: string; Skills: number; Notes: number; Servers: string[] | null };
export type AskStep = { Tool: string; Args: Record<string, unknown> | null; Ms: number; Error: boolean };
export type AskTable = { List: "vms" | "luns" | "pvs" | "reclaim"; Title: string; Params: Record<string, string>; API: string; Open: string; Total: number };
export type ChartSeries = { Labels: Record<string, string>; Points: [number, number][]; Max: number; Last: number };
export type AskChart = { Title: string; Query: string; Unit: string; Start: number; End: number; Step: number; Series: ChartSeries[]; Total: number };
export type AskAnswer = { Answer: string; Steps: AskStep[]; By: string; Note?: string; Table?: AskTable; Chart?: AskChart };

export type AlertDraft = { Name: string; Query: string; Op: ">" | "<"; Value: number; For: string; Severity: string; Summary: string; Unit?: string; From?: string };
export type Firing = { Labels: Record<string, string>; Start: number; End: number; Peak: number; Link?: string };
export type Backtest = { Expr: string; For: string; Days: number; Step: string; Fired: number; Series: number; PerDay: number; Verdict: "never" | "quiet" | "ok" | "noisy"; Firings: Firing[]; Truncate?: boolean };
export type DraftAnswer = { Draft: AlertDraft; By: string; Note?: string; Backtest?: Backtest; Prom: string; Grafana: string };
export type AlertTemplate = { Key: string; Label: string; Op: ">" | "<"; Unit: string; Value: number; Labels: string[] };
export type AlertsInfo = { Model: string; Templates: AlertTemplate[]; Examples: string[] };
export type NoiseRule = { Name: string; Group: string; Severity: string; Expr: string; For: string; Fired: number; Series: number; PerDay: number; Verdict: string; Error?: string };
export type NoiseState = { Running: boolean; Done: number; Total: number; At?: string; Days: number; Rules: NoiseRule[] };
export type ChatTurn = { Role: "user" | "assistant"; Text: string };

export type OffNormal = { Kind: "sg" | "pflex" | "ontap"; Label: string; System: string; ID: string; NowMs: number; NormalMs: number; Ratio: number; NoNormal?: boolean;
  /** Judged against the normal for this hour of the week (Score: anomaly score; BandMs: top of the normal band). */
  Seasonal?: boolean; Score?: number; BandMs?: number;
  /** Too little history for an hour-of-week normal: judged by the 4-week median. */
  Learning?: boolean };
export type Insights = {
  SlowMs: number; SlowRatio: number; Seasonal?: number; AnomalyZ?: number; LearnDays?: number; OffNormal: OffNormal[]; OffNormalTotal: number; OffNormalByKind: Record<string, number> | null;
  FillingUp: Pool[]; Days: number; BaselineFrom: "stored" | "computed"; Errors: string[] | null; At: string;
};

export type PlanTarget = { Kind: string; Value: string };
export type PlanVM = { VC: string; Name: string; Host: string; Cluster: string; Devices: number };
export type PlanLUN = { NAA: string; Verdict: string; Reason: string };
export type PlanCheck = {
  N: number; Text: string; Action: string; Targets: PlanTarget[] | null; Unknown?: string[];
  Verdict: "safe" | "check" | "stop" | "unknown"; PFVerdict?: string; Finding: string; VMs?: PlanVM[]; VMsTotal?: number; OnePath?: number; LUNs?: PlanLUN[];
};
export type PlanGap = { Kind: string; Severity: "stop" | "check"; Steps?: number[]; Text: string };
export type QuietWindow = { Start: string; End: string; Label: string; LoadPct: number };
export type QuietResp = { Windows: QuietWindow[] | null; Objects: string[] | null; Basis: string; Note?: string };
export type PlanResp = { Steps: PlanCheck[] | null; Together?: PlanCheck; Summary: string[]; ParsedBy: string; Gaps: PlanGap[] | null; Quiet?: QuietResp; Note?: string; Ms: number };
// Saved plans and their follow-up (internal/api/followup.go).
export type SavedPlan = { ID: string; Ticket: string; Text: string; From: string; To: string; By: string; Saved: string; Steps: PlanCheck[] | null; ParsedBy: string };
export type PlanRow = { ID: string; Ticket: string; From: string; To: string; By: string; Saved: string; Steps: number; Status: "scheduled" | "in window" | "ended"; Result?: string; Worst?: "ok" | "partly" | "not done" | "regression" };
export type PlanList = { Plans: PlanRow[]; Where?: string; Off?: string };
export type FollowStep = { N: number; Text: string; Verdict: "done" | "partly" | "not done" | "no trace" | "not checked"; Detail: string; Changes?: Change[] };
export type FollowReport = {
  Plan: SavedPlan; Status: PlanRow["Status"]; Steps: FollowStep[] | null; Unplanned: Change[]; UnplannedTotal: number;
  Regressions: { What: string; Detail: string }[]; Latency?: { Object: string; Before: number; After: number; Off: boolean }[];
  Gaps?: PlanGap[]; Quiet?: QuietResp; Summary: string; Worst: string; Note?: string; Ms: number;
};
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

// Noisy neighbours (/api/neighbours): shared resources under stress, who grew and who is hurt.
export type Consumer = { Kind: "sg" | "pflex" | "navol" | "host"; System: string; ID: string; Unit: "" | "%"; IOPS: number; IOPSNormal: number; Share: number; LatMs: number; LatNormal: number; VMs: number };
export type Resource = {
  Kind: "array" | "director" | "port" | "pool" | "aggr" | "isl"; Platform: "powermax" | "powerflex" | "ontap" | "mds"; System: string; Fabric?: string; ID: string;
  Stress: { Label: string; Unit: string; Now: number; Normal: number; Warn: boolean; Bad: boolean; Note?: string } | null;
  Members: number; IOPS: number; Greedy: Consumer[]; Top: Consumer[]; Victims: Consumer[]; VictimsTotal: number; Verdict: string;
};
export type NeighboursResp = { Resources: Resource[]; Arrays: number; Pools: number; Groups: number; Aggrs: number; ISLs: number; Unmapped: number; SlowMs: number; SlowRatio: number; IOPSJump: number; Errors: string[] | null; At: string };

// Fabric congestion (/api/fabric/congestion): culprit, victim and spreading ports.
export type CongestedPort = {
  Switch: string; Fabric: string; Port: string; Kind: "host" | "array" | "isl" | "fi" | "other"; Attached: string; Host: string;
  Role: "culprit" | "victim" | "spreading"; Cause: string; Text: string;
  TxWaitPct: number; RxWaitPct: number; Util: number; CreditLoss: number; Discards: number; TxWaitPeak: number;
};
export type CongestionResp = { Ports: CongestedPort[]; Culprits: number; Victims: number; Spreading: number; RxWait: boolean; TxWaitWarn: number; UtilWarn: number; UtilBad: number; Errors: string[] | null; At: string };
export type OpticPort = {
  Switch: string; Fabric: string; Port: string; Kind: string; Attached: string; Host: string; State: "bad" | "weak" | "dropping" | "ok"; Text: string;
  RxDBm: number; TxDBm: number; RxNormal: number; RxDrop: number; RxMargin: number; RxWarnLo: number; RxAlarmLo: number; TxWarnLo: number; TxAlarmLo: number;
  TempC: number; CRC24h: number;
};
export type OpticsResp = { Ports: OpticPort[]; Bad: number; Weak: number; Dropping: number; Total: number; DropDB: number; Errors: string[] | null; At: string };

// Replication health (/api/replication): SRDF, SnapMirror and snapshot sprawl, problems first.
export type ReplItem = {
  Kind: "srdf" | "snapmirror" | "snapshots"; Platform: "PowerMax" | "NetApp"; Severity: "crit" | "warn" | "ok"; Problem: string; Text: string;
  System: string; Object: string; Source: string; Remote: string; Group: string; Mode: string; State: string; Schedule: string;
  LagSec: number | null; LimitSec?: number; LastTransfer: number | null; TransferBytes: number | null; Tracks: number | null;
  Snapshots: number | null; SnapPct: number | null;
};
export type ReplCount = { Total: number; Crit: number; Warn: number };
export type ReplicationResp = {
  Items: ReplItem[]; Total: number; SRDF: ReplCount; SnapMirror: ReplCount; Snapshots: ReplCount;
  SRDFLagWarn: number; SRDFLagCrit: number; SnapWarn: number; Errors: string[] | null; At: string;
};
export type HealthCheck = { name: string; title: string; state: "pass" | "warn" | "fail" | "unknown"; reason: string };
export type SwitchHealth = { Switch: string; Fabric: string; State: "pass" | "warn" | "fail" | "unknown"; ReadAt: string; Checks: HealthCheck[] };
export type SwitchHealthResp = { Switches: SwitchHealth[]; Fail: number; Warn: number; Pass: number; Unread: number; FailChecks: number; WarnChecks: number; Errors: string[] | null; At: string };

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
/** Daily health and capacity report (internal/api/report.go). */
export type ReportCount = { Label: string; N: number; Unit?: string; Text?: string; Level: "crit" | "warn" | "ok" | "info" | "unknown" };
export type ReportTable = { Title: string; Cols: string[]; Rows: string[][] | null; Links?: string[] | null; Total: number; Link: string };
export type ReportSection = { ID: string; Title: string; Link: string; Summary: string; Counts: ReportCount[] | null; Tables: ReportTable[] | null; Note: string; OnlyToday: boolean };
export type Report = {
  Date: string; Today: boolean; From: string; To: string; At: string; BuiltAt: string;
  Fresh: number; Stale: string[]; Unreported?: string[]; FreshNote?: string; Problems: number; Headline: ReportCount[]; Sections: ReportSection[];
  SlowMs: number; SlowRatio: number; RunwayWarn: number;
};
/** Morning brief (internal/api/brief.go): GET /api/brief?hours=12. */
export type BriefItem = { Text: string; Level: "crit" | "warn" | "ok" | "info"; Link?: string; Start?: string; End?: string; Open: boolean };
export type Brief = {
  Hours: number; From: string; To: string; At: string; Headline: string;
  Broke: BriefItem[]; BrokeN?: number; Changes: BriefItem[]; ChangesN: number; Runway: BriefItem[]; Surges?: BriefItem[]; Checks: BriefItem[]; ChecksN: number;
  Stale: BriefItem[]; Events?: BriefItem[] | null; EventsN?: number; Todo: BriefItem[]; Logs?: BriefItem[]; Notes?: string[]; NoRunway?: boolean;
  Expiring?: BriefItem[]; Muted?: number;
};
/** One ONTAP EMS event (Harvest), GET /api/ontap/events. */
export type OntapEvent = {
  name: string; category: string; severity?: string; cluster: string; node?: string; svm?: string; volume?: string; lun?: string;
  aggr?: string; port?: string; at: string; cleared?: string; active?: boolean; before?: boolean; naas?: string[]; text: string; why?: string;
};
export type OntapEventsResp = { items: OntapEvent[]; total: number; active: number; by_category: Record<string, number>; since: string; note?: string; at: string };

/** Capacity surge (internal/api/surge.go): GET /api/capacity/surges. */
export type SurgeBy = { Kind: "sg" | "volume"; Name: string; Grew: number; Claims?: string[]; Namespaces?: string[] };
export type Surge = { Platform: string; Array: string; Pool: string; Grew: number; Usual: number; Used: number; Total: number; Top: SurgeBy[]; Share: number; Text: string };
export type Surges = { Surges: Surge[]; Pools: number; SurgeTB: number; SurgePct: number; Errors: string[] | null; At: string };
/** PVC fullness (internal/api/pvcfull.go): GET /api/ocp/pvcfull. */
export type PVCFull = { Cluster: string; Namespace: string; Claim: string; Used: number; Capacity: number; Pct: number; Array?: string };
export type PVCFullResp = { Full: PVCFull[]; Empty: PVCFull[]; FullN: number; EmptyN: number; Claims: number; Clusters: string[]; FullPct: number; EmptyPct: number; EmptyGiB: number; At: string };

// Incidents (/api/incidents, docs/incidents.md): signals that started together on one part of the SAN.
export type IncidentRow = {
  ID: string; Title: string; Element: string; Severity: "crit" | "warn" | "info"; Start: string; End?: string; Open: boolean;
  Minutes: number; VMs: number; Hosts: number; PVs: number; Signals: number; Sources: Record<string, number>;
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
  Blast: { VMs: number; Hosts: number; PVs: number; SampleVMs?: string[]; SampleHosts?: string[]; SamplePVs?: string[] };
};

const elemKinds: Record<string, string> = {
  vm: "VM", pv: "PV", lun: "Device", ds: "Datastore", host: "Host", port: "Switch port", sg: "Storage group", pfvol: "PowerFlex volume",
  navol: "NetApp volume", wwpn: "WWPN", director: "FE director", srdf: "RDF group", cluster: "ESXi cluster", pfpool: "PowerFlex pool",
  aggr: "Aggregate", fi: "Fabric interconnect", array: "PowerMax", switch: "Switch", pfsystem: "PowerFlex", ontap: "NetApp",
  ocp: "OpenShift", fabric: "Fabric", vcenter: "vCenter", source: "Source", alert: "Grafana alert", check: "Check",
};

/** "sg:000197900123/SG_ORA" -> ["Storage group", "SG_ORA on 0123"]. */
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
    case "array": return [kind, arrayLabel(v)];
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
    case "ds": return `/vms?vc=${enc(a)}&q=${enc(r)}`;
    case "lun": return `/luns/${enc(v)}`;
    case "sg": return `/luns?group=${enc(v)}`;
    case "array": case "director": case "srdf": return `/luns?array=${enc(a)}`;
    case "pfvol": return `/luns?pfvolume=${enc(v)}`;
    case "pfpool": case "pfsystem": return `/heatmap?platform=powerflex&array=${enc(a)}`;
    case "navol": case "aggr": case "ontap": return `/heatmap?platform=ontap&array=${enc(a)}`;
    case "port": case "switch": return `/fabric/${enc(a)}`;
    case "fabric": case "fi": return "/fabric";
    case "pv": return `/ocp?cluster=${enc(a)}&q=${enc(r)}`;
    case "ocp": return `/ocp?cluster=${enc(v)}`;
    case "source": return "/sources";
    case "check": return `/checks?check=${enc(v)}`;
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

/** /api/rollouts: version changes grouped into rollouts, with fault rates on each side (docs/rollouts.md). */
export type RolloutScore = {
  Kind: string; Label: string; Measured: boolean; Note: string;
  Votes: number; Vetoes: number; NewHours: number; OldHours: number;
  Expected: number; Ratio: number; P: number; Verdict: "fine" | "watch" | "stop";
  NewObjects: number; OldObjects: number;
};
export type RolloutMember = { Ref: string; Name: string; Place: string; At: string; Faults: number };
export type Rollout = {
  ID: string; Component: string; From: string; To: string; Kind: string; Noun: string;
  Upgraded: number; Total: number; Started: string; Last: string; Hours: number; Downgrade: boolean;
  Scores: RolloutScore[] | null; Verdict: "fine" | "watch" | "stop"; Reason: string; Early: string;
  Members: RolloutMember[] | null; Pending: RolloutMember[] | null; MembersMore: number; PendMore: number;
};
export type RolloutsResp = {
  Rollouts: Rollout[]; Stops: number; From: string; Now: string;
  Measured: Record<string, string>; Labels: Record<string, string>; Metrics: boolean; Errors: string[] | null; Versions: number;
};

// What if: workload simulation and placement (internal/api/whatif.go).
export type WhatIfReq = {
  Objects?: string[]; Action: "scale" | "move" | "clone" | "new"; Factor?: number; Target?: string;
  IOPS?: number; MBs?: number; SizeGB?: number; Cluster?: string;
};
export type WIState = "ok" | "warn" | "bad" | "nodata" | "info";
export type WIRow = {
  Kind: "pool" | "fedir" | "feport" | "wp" | "isl" | "srdf"; Side: string; System: string; ID: string; Fabric?: string; Label: string; Unit: string;
  Before: number | null; After: number | null; PeakAt?: string; Warn?: number; Bad?: number; State: WIState;
  DaysBefore?: number; DaysAfter?: number; Note?: string;
};
export type WIObjectLoad = {
  Kind: string; System: string; Name: string; Pool: string; SVM?: string; Bytes: number; Alloc: number; Devices: number;
  PeakIOPS?: number; PeakMBs?: number; WriteShare?: number; Hosts?: number;
};
export type WIArray = {
  Platform: string; System: string; Pool: string; Role: string; State: string;
  CapBefore?: number; CapAfter?: number; DirBefore?: number; DirAfter?: number; PortBefore?: number; PortAfter?: number;
};
export type WICandidate = WIArray & { Rank: number; Headroom: number; Fit: "both" | "one" | "none" | "n/a"; FitNote?: string; Why: string };
export type WhatIfResp = {
  Action: string; Verdict: "fits" | "tight" | "over" | "unknown"; VerdictText: string; Objects?: WIObjectLoad[]; Resolved?: string[];
  Rows: WIRow[]; Arrays?: WIArray[]; Placement?: WICandidate[]; NotCounted?: string[]; Model: string[]; Limits: Record<string, [number, number]>; Errors?: string[]; Ms: number;
};
export type WIOption = { Kind: string; System: string; Name: string; Extra?: string };
export type WhatIfExample = { Title: string; Req: WhatIfReq };
