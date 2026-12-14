// Performance: latency series, estate, slow lists, diagnosis, heatmap, insights, neighbours.
// Part of the API types by area (docs/dev-areas.md); import from "../api", which re-exports every part.
import { num } from "../format";
import { type HostALUA, type Platform } from "./inventory";
import { type Pool } from "./capacity";
import { type TriageState } from "./changes";
import { type FIHealth } from "./fabric";

/** One part of the VM's latency (diagnose_where.go). */
export type TimeSlice = { Part: string; Where: string; Ms: number; Source: string; Cause?: boolean };
export type Series = { Labels: Record<string, string>; Points: [number, number][] };
export type Latency = { Range: string; Step: string; Series: Record<string, Series[]>;
  /** The normal band could not be read: the chart still draws without it. */
  NormalError?: string;
  /** VM chart: the first point (s) of the 20 s store's samples, drawn in place of the 5-minute line from there. */
  FineFrom?: number;
  /** VM chart: the 20 s store did not answer; the 5-minute line is drawn. */
  FineError?: string;
  /** Device page only: the storage object charted (sg | pflex | ontap), absent when the device has none. */
  Kind?: string; Label?: string; System?: string; ID?: string;
  /** VM only: some peak series (worst 20 s of each 5 min, from Aria) came; false: this Aria keeps none for the VM. */
  Peaks?: boolean };
/** One of a VM's devices as the array measures it (/api/vms/{vc}/{name}/arrayview), at the source's own resolution. */
export type ArrayDisk = { NAA: string; Disk: string; Kind: string; Label: string; System: string; ID: string;
  /** "1m" (NetApp through Harvest), "5m" (PowerMax, PowerFlex). */
  Every: string; Write: Series[] | null; Read: Series[] | null;
  /** ECT of the flows host HBA to this device's array ports (MDS SAN Analytics), when measured. */
  Fabric?: Series[] | null; FabricEvery?: string };
export type ArrayView = { Range: string; Disks: ArrayDisk[] | null; More: number };

export type HeatRow = { Platform: string; Kind?: string; Array: string; Name: string; Latency: (number | null)[]; IOPS: (number | null)[]; Baseline: number | null; Worst: number };
export type Heatmap = { Range: string; Cell: string; Cells: number[]; Rows: HeatRow[]; Total: number; Errors: string[] | null; RatioFloorMs?: number; OffNow?: number; SlowNoNormal?: number; Silent?: number; Mode?: string; Unit?: string; Notes?: string[] };
/** A row hot at the same hour of the week in 3 of the last 4 weeks (GET /api/heatmap/patterns). */
export type HeatPattern = { Platform: string; Kind?: string; Array: string; Name: string; When: string; Days: number[]; From: number; To: number; Weeks: number; PeakMs: number; NormalMs: number; Note?: string };
export type HeatPatterns = { Patterns: HeatPattern[]; Total: number; Checked: number; Weeks: number; HistoryWeeks: number; Errors?: string[] };
// Metric side of the SAN path and the estate (internal/api/estate.go).
export type Measure = { Now: number | null; Normal: number | null };
/** Average I/O size (KB) and reads as % of I/Os, 15-minute averages; left out when not reported. */
export type IOMix = { IOKB?: number; ReadPct?: number };
export type GroupHealth = Measure & IOMix & { Array: string; Name: string; IOPS: number | null; Read?: number | null; /** devices in the group (VM page: "1 of its 29 devices") */ Devices?: number };
export type VolumeHealth = Measure & IOMix & { NAA: string; Platform: Platform; System: string; Pool: string; Name: string; Node: string; Read: number | null; IOPS: number | null;
  /** NetApp LUN page (internal/api/device_why.go): the biggest delay center and its ms, the % of writes not 4 KB aligned. Absent in a detective game. */
  Delay?: string; DelayMs?: number; Misaligned?: number };
export type PortHealth = { Switch: string; Port: string; Util: number | null; CRC: number | null; TxWait?: number | null };
export type FEPortHealth = { Array: string; Port: string; Busy: number | null; BusyWarn: number; BusyBad: number };
/** One array target port a path reaches (internal/api/portperf.go): NetApp LIF or PowerMax front-end port. */
export type TargetPort = {
  Platform: "netapp" | "powermax"; System: string; Name: string; Sub?: string; WWPN: string; Fabric?: string;
  LatMs: number | null; ReadMs?: number | null; WriteMs?: number | null; Busy: number | null; MBps: number | null; BusyWarn: number; BusyBad: number;
  Switch?: string; SwitchPort?: string; MDSUtil?: number | null; MDSTxWait?: number | null; State: "ok" | "warn" | "bad" | "nodata"; Of: number;
  /** NetApp: the node the LIF is on now, and its ALUA state for the LUNs behind it. */
  Node?: string; ALUA?: "optimized" | "non-optimized";
};
export type PortPerf = { Ports: TargetPort[]; Notes: string[] | null };
export type HopHealth = {
  TargetPorts?: TargetPort[] | null; PortNotes?: string[] | null;
  FEPorts?: FEPortHealth[] | null;
  Write: Measure; Read?: Measure; ReadNow: number | null; PeakNow: number | null; IOPSNow: number | null;
  Groups: GroupHealth[] | null; Volumes?: VolumeHealth[] | null; Ports: PortHealth[] | null; Errors: string[] | null; SlowMs: number; SlowRatio: number;
  /** UCS fabric interconnects on the path (internal/api/fi.go). */
  FIs?: FIHealth[] | null;
};
export type SlowVM = Measure & { VC: string; Name: string; Cluster: string; Host: string; Datastore: string; Fabrics: number; Cause: string };
// A root cause on Home: director (busy PowerMax front end), array (several slow groups), group, pool (PowerFlex),
// aggr (ONTAP aggregate), fabric (slow-drain or busy host ports), host (VMs slow, storage normal),
// writepend (PowerMax cache near its write-pending limit), srdf (SRDF/S write time; Group is the RDF group).
export type CauseKind = "director" | "writepend" | "srdf" | "array" | "group" | "pool" | "aggr" | "fabric" | "fi" | "host";
export type Cause = Measure & {
  Key: string; Kind: CauseKind; Platform?: string; Array: string; Group: string; Host: string;
  Busy?: number; Items?: string[]; Rebuilding?: boolean; Pending?: number; RDFTime?: number; Remote?: string; Members?: string[]; Objects?: number; Hosts?: number; VMsOn?: number;
  VMs: string[] | null; Count: number; Triage?: TriageState;
};
/** A NetApp cause with exactly one slow volume: that volume (Members hold "svm/volume"); null otherwise. Mirrors naLoneVolume in Go. */
export function naLoneVolume(c: Cause): { svm: string; volume: string } | null {
  if (c.Kind !== "aggr" || c.Objects !== 1 || c.Members?.length !== 1) return null;
  const m = c.Members[0];
  const i = m.indexOf("/");
  return i < 0 ? { svm: "", volume: m } : { svm: m.slice(0, i), volume: m.slice(i + 1) };
}
export type ArrayHealth = { Array: string; IOPS: number; Groups: number; SlowGroups: number; Worst: string; WorstNow: number | null; Ratio: number; Busy?: number; Cause?: "director" | "writepend" | "srdf" | "array" | "group";
  /** In the topology but no storage group latency now (a missing metric field, a broken array): listed, not dropped. */
  NoNumbers?: boolean };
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
  /** VM devices sit on known arrays but no array has a latency reading yet (first minutes after a start). */
  ArraysUnread?: boolean;
  /** Array platforms the site has with no latency reading yet ("PowerMax", "PowerFlex", "NetApp"). */
  ArraysNotIn?: string[];
};
/** /api/estate/slow: the slow VMs without root causes (Cause is empty), fast. */
export type SlowList = Pick<Estate, "SlowMs" | "SlowRatio" | "Slow" | "SlowTotal" | "SlowCapped" | "SlowOutside" | "VMsAsOf" | "VMsUnknown" | "StaleVCs" | "At"> & {
  Listed?: number; // how many of the slowest are listed without filters (at most 200)
  Matched?: number; // with filters: slow VMs that match them (Slow holds the slowest 200 of those)
  Offset?: number; // where Slow starts in the whole list (?offset=&limit=, internal/api/slowvms.go)
};
export type VMStat = {
  Write: number | null; Read?: number | null; IOPS: number | null; Spark: number[] | null;
  /** Read/write IOPS and bytes per second (decimal MB/s when shown); absent: not known (never 0 for unknown). */
  ReadIOPS?: number | null; WriteIOPS?: number | null; ReadBps?: number | null; WriteBps?: number | null; Bps?: number | null;
  /**
   * The highest point of the same window next to the average (docs/sources.md, "Peaks"). The kind says what it is:
   * "peak" Aria's worst 20 s of a 5-min cycle, "avg5" the highest 5-min average (no Aria peaks), "array" the highest
   * of the array's own samples (Harvest), "array5" the highest 5-min sample (PowerMax, PowerFlex).
   */
  IOPSMax?: number | null; ReadIOPSMax?: number | null; WriteIOPSMax?: number | null;
  BpsMax?: number | null; ReadBpsMax?: number | null; WriteBpsMax?: number | null;
  IOPSMaxKind?: MaxKind; BpsMaxKind?: MaxKind;
  WriteNormal?: number | null; ReadNormal?: number | null;
  /** The 28-day normal could not be read just now: no normal here is not "no history". */
  NormalUnreadable?: boolean;
  IOKB?: number; ReadPct?: number; // storage groups: I/O size and read share
  // Trident ontap-san PVs (/api/ontapstats): the NVMe namespace or LUN Harvest knows by the FlexVol name.
  Kind?: string; Cluster?: string; SVM?: string; Path?: string; Subsystem?: string;
  // The FlexVol name is on more than one cluster or SVM ("cluster/svm" each), so no numbers.
  Ambiguous?: string[];
  // /api/lunstats: "lun" when the numbers are the LUN's own, "group" when they are its PowerMax storage group's.
  Scope?: "lun" | "group";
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

/** Platform of a device from its id alone (for lists): PowerMax and NetApp by NAA prefix, PowerFlex by eui. */
export function platformOf(naa: string): Platform {
  const n = naa.toLowerCase();
  if (n.startsWith("naa.60000970")) return "powermax";
  if (n.startsWith("naa.600a0980") || n.startsWith("ontap.")) return "netapp"; // ontap.: a NetApp LUN Harvest gives no serial for
  if (n.startsWith("eui.")) return "powerflex";
  return "";
}
export const platformName: Record<Platform, string> = { powermax: "PowerMax", powerflex: "PowerFlex", netapp: "NetApp", vast: "VAST", "": "Other" };

/** Array label: a PowerMax by its full serial ("PowerMax 000120000560"; Gilad 2026-12-08: no "…0560"). */
export function arrayLabel(a: string): string {
  return /^\d{9,}$/.test(a) ? `PowerMax ${a}` : a;
}

/** Server sentences name arrays by serial ("PowerMax 000120000020"): the same label, as everywhere else. */
export function serialsShort(t: string): string {
  // Never the digits of a NAA ("naa.6000097000019790…" read "naa.PowerMax 6000…" on Home): only a serial on its own.
  return t.replace(/(?<![.\w])(?:PowerMax )?(\d{9,})\b/g, (_, a: string) => arrayLabel(a));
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
export type VMLoad = { VC: string; Name: string; Host: string; Write: Measure; IOPS: Measure; ReadIOPS?: number; ReadBps?: number; WriteBps?: number };
/** What a datastore's (or RDM's) VMs do together, from Aria. Missing = not reported. */
export type VMsLoad = { VMs: number; ReadIOPS?: number; WriteIOPS?: number; ReadBps?: number; WriteBps?: number };
/** GET /api/luns/{naa}/load: one LUN's (or its PowerMax group's, Scope "group") read/write IOPS and bytes per second, now and normal. */
export type LunLoad = {
  Source: string; Scope: "lun" | "group" | ""; Object: string; Range: string; Step: string;
  IOPS?: Measure; ReadIOPS?: Measure; WriteIOPS?: Measure; Bps?: Measure; ReadBps?: Measure; WriteBps?: Measure;
  Series: Record<string, Series[]>;
  /** Highest sample of the last 15 min and of the range, by quantity ("iops", "read_bps"...); series "<quantity>_max". */
  Max?: Record<string, number>; RangeMax?: Record<string, number>; MaxKind?: MaxKind;
};
/** What a max is: see VMStat.IOPSMax. */
export type MaxKind = "peak" | "avg5" | "array" | "array5";
export type DevicePath = {
  Host: string; WWPN: string; Fabric: string; Switch: string; Port: string; Zone: string; Target: string; TargetSwitch: string; TargetPort: string;
  LoggedIn: boolean; Zoned: boolean; Sees: boolean; NotInPortGroup?: boolean; LoginUnknown?: boolean; ZonesUnknown?: boolean;
  NoVMs?: boolean; // the host sees the LUN but runs no VM on it
  ALUA?: "optimized" | "non-optimized" | "not known"; // NetApp: this LIF's state for the LUN
};
export type DeviceHealth = {
  SlowMs: number; SlowRatio: number; Groups: GroupHealth[] | null; IOPSNormal: number | null; VMs: VMLoad[] | null; VMsTotal: number; VMsLoad?: VMsLoad;
  Volumes?: VolumeHealth[] | null; // the NetApp LUN (Harvest) or PowerFlex volume behind the device
  TargetPorts?: TargetPort[] | null; PortNotes?: string[] | null;
  Ports: PortHealth[] | null; Paths: DevicePath[] | null; ALUA?: { Optimized: number; NonOptimized: number; Unknown: number; Policy?: string } | null; PathsFrom: number; HostsTotal?: number; HostsFrom?: number; Errors: string[] | null;
};

// One candidate cause of a VM's latency, ranked (internal/api/diagnose_hypo.go).
export type Hypothesis = {
  Case: string; Where: string; Title: string; Role: "cause" | "contributor" | "side-effect"; Of?: string;
  ShareMs: number; SharePct: number; Timing?: string; Confidence: "high" | "medium" | "low"; Evidence?: string[] | null; Why?: string;
};

// VM diagnosis (GET /api/vms/{vc}/{name}/diagnosis): every hop with its numbers and a verdict.
export type DiagState = "bad" | "warn" | "ok" | "nodata";
export type DiagCheck = { Label: string; Unit: "ms" | "%" | "x" | "count" | "iops" | "MB/s" | "GB" | "per s" | "KB" | "text"; Now: number | null; Peak: number | null; Normal: number | null; Warn: number; Bad: number; State: DiagState; Note: string };
export type DiagItem = { Name: string; Sub: string; Fabric: string; Link: string; Status: DiagState; Checks: DiagCheck[] };
export type DiagHop = {
  Key: string; Layer: string; Status: "cause" | "suspect" | "confirms" | "ok" | "nodata"; Why: string; Items: DiagItem[] | null;
  /** Its numbers come from a source past its stale limit ("PowerMax 000197900523, numbers 25 min old (Unisphere unis04 not answering)"). */
  Stale?: string;
};
export type Diagnosis = {
  VC: string; Name: string;
  VM: { WriteNow: number | null; WriteNormal: number | null; WritePeak: number | null; ReadPeak?: number | null; ReadNow: number | null; ReadNormal?: number | null; IOPSNow: number | null; Slow: boolean; SlowRead?: boolean };
  Verdict: { State: "cause" | "clean" | "nodata"; Layer: string; Case: string; Title: string; Detail: string; Next: string[] | null; Also: string[] | null;
    Where?: string; WhereText?: string; Evidence?: string[] | null; Budget?: TimeSlice[] | null;
    // Rigor (diagnose_rank.go): how sure, every candidate ranked, what was ruled out, what is missing.
    Confidence?: "high" | "medium" | "low"; Hypotheses?: Hypothesis[] | null; RuledOut?: string[] | null; Missing?: string[] | null };
  Hops: DiagHop[];
  Neighbours: { Array: string; Group: string; IOPS: number; Normal: number }[] | null;
  NotCollected: string[] | null;
  PathsDown: number;
  Errors: string[] | null;
  /** The VM's LUNs are on known arrays but no array step has numbers yet (first minutes after a start). */
  ArrayUnread?: boolean;
  ArrayWhy?: string; // NetApp LUN matched to no Harvest LUN: no first pull will fix it
  /** The VM's latency split into host, path, array and unexplained, and the layer at fault (latency_budget.go). */
  Layers?: LayerSplit | null;
  /** One line per array or system of the VM whose numbers are old (docs/freshness.md): never a "fine" verdict then. */
  Stale?: string[] | null;
};

// Latency budget (internal/api/latency_budget.go, docs/latency-budget.md).
export type LayerKey = "host" | "path" | "array" | "unexplained";
export type Layer = { Key: LayerKey; Name: string; Ms: number | null; Source?: string; Trimmed?: number };
export type LayerSplit = { TotalMs: number; Layers: Layer[]; Owner: LayerKey | ""; OwnerMs: number; NotMeasured?: LayerKey[] | null; Text: string };
export type BudgetSeries = { Key: LayerKey; Name: string; Source: string; Measured: boolean; Ms: (number | null)[] };
export type BudgetHistory = {
  Range: string; Step: string; Kind: "write" | "read"; Times: number[]; VM: (number | null)[]; Layers: BudgetSeries[];
  Owner: LayerKey | ""; OwnerMs: number; MeanMs: number; Text: string; Now?: LayerSplit; Worst?: LayerSplit; WorstAt?: number;
  Host: string; Devices: number; Notes?: string[] | null;
};
export type IncidentLayers = { Text: string; Owner?: LayerKey; VM?: string; Agree: number; Slow: number; Read: number; VMs: { VM: string; Slow: boolean; Layers?: LayerSplit }[] | null };

export type OffNormal = { Kind: "sg" | "pflex" | "ontap"; Label: string; System: string; ID: string; NowMs: number; NormalMs: number; Ratio: number; NoNormal?: boolean;
  /** Judged against the normal for this hour of the week (Score: anomaly score; BandMs: top of the normal band). */
  Seasonal?: boolean; Score?: number; BandMs?: number;
  /** Too little history for an hour-of-week normal: judged by the 4-week median. */
  Learning?: boolean };
export type OwnerOff = { Owner: string; By: string; Off: number; Seasonal: number; Kinds: Record<string, number>; Worst: OffNormal };
export type Insights = {
  SlowMs: number; SlowRatio: number; Seasonal?: number; AnomalyZ?: number; LearnDays?: number; OffNormal: OffNormal[]; OffNormalTotal: number;
  // Off-normal objects no open problem covers (all of them counted, the worst sent); absent: Home filters OffNormal itself.
  Outside?: OffNormal[]; OutsideTotal?: number; OffNormalByKind: Record<string, number> | null;
  /** Off-normal objects per owner (capacity owner rule), most first; ByOwnerTotal counts owners. */
  ByOwner?: OwnerOff[]; ByOwnerTotal?: number;
  FillingUp: Pool[]; Days: number; BaselineFrom: "stored" | "computed"; Errors: string[] | null; At: string;
};

// Noisy neighbours (/api/neighbours): shared resources under stress, who grew and who is hurt.
export type Consumer = { Kind: "sg" | "pflex" | "navol" | "host"; System: string; ID: string; Unit: "" | "%"; IOPS: number; IOPSNormal: number; Share: number; LatMs: number; LatNormal: number; VMs: number };
export type Resource = {
  Kind: "array" | "director" | "port" | "pool" | "aggr" | "isl"; Platform: "powermax" | "powerflex" | "ontap" | "mds"; System: string; Fabric?: string; ID: string;
  Stress: { Label: string; Unit: string; Now: number; Normal: number; Warn: boolean; Bad: boolean; Note?: string } | null;
  Members: number; IOPS: number; Greedy: Consumer[]; Top: Consumer[]; Victims: Consumer[]; VictimsTotal: number; Verdict: string;
};
export type NeighboursResp = { Resources: Resource[]; Arrays: number; Pools: number; Groups: number; Aggrs: number; ISLs: number; Unmapped: number; SlowMs: number; SlowRatio: number; IOPSJump: number; Errors: string[] | null; At: string };

/** GET /api/hosts/{vc}/{name}/aria-paths: the host's paths, HBA and per-LUN latency from Aria (aria hosts.go). */
export type ESXHBA = { HBA: string; WWPN: string; Fabric: string; ReadMs: number | null; WriteMs: number | null; ReadIOPS: number | null; WriteIOPS: number | null; QueueMs: number | null;
  /** MB/s through the HBA (Aria storageAdapter read/write). */
  ReadMBps?: number | null; WriteMBps?: number | null };
export type ESXLUN = { NAA: string; DeviceMs: number | null; KernelMs: number | null; QueueMs: number | null; TotalMs: number | null };
export type ESXPaths = { Read: boolean; Paths: number | null; Active: number | null; Policy: string; HBAs: ESXHBA[]; LUNs: ESXLUN[]; LUNNote: string; ALUA?: HostALUA;
  /** Host page only: host CPU usage % now and its 7-day median, each VM's CPU ready % now, and an HBA imbalance (one HBA over 3x the other's MB/s). */
  CPUUsage?: number; CPUUsageNormal?: number; VMReady?: Record<string, number>; HBAImbalance?: string };

// Workload fingerprints (internal/fingerprint, docs/fingerprints.md): /api/fingerprints and /api/fingerprints/{kind}/{system}/{id}.
export type FPContribution = { feature: string; label: string; base: number; now: number; z: number; share: number };
export type FPRow = { kind: string; system: string; id: string; group: string; name: string; site?: string; z: number; distance: number; impact: number; share: number;
  iopsNow: number; iopsBase: number; mbNow: number; mbBase: number; since?: string; top: FPContribution[] | null; explain: string[] | null; typeNow?: string; typeBase?: string };
export type FPType = { id: number; name: string; medoid: { Kind: string; System: string; ID: string }; count: number;
  typical: { writePct: number; readKB: number; writeKB: number; busy: string; burst: number } };
export type FPList = { at: string; objects: number; learning: number; tiny: number; changed: number; byKind: Record<string, number> | null; types: FPType[];
  k: number; silhouette: number; rows: FPRow[]; total: number; runMs: number;
  params: { ZEnter: number; ZExit: number; MinIOPS: number; MinMBps: number; RecentDays: number; BaselineDays: number } };
export type FPFeatureRow = { feature: string; label: string; base: number; now: number; unit: string; z: number; share: number };
export type FPChangePoint = { feature: string; up: boolean; start: string; detected: string; end?: string; sigma: number; before: number; after: number; text?: string };
export type FPDetail = { kind: string; system: string; id: string; group: string; status: "ok" | "changed" | "learning" | "tiny" | "no_data"; at: string;
  z: number; distance: number; features: number; shrinkage: number; impact: number; share: number; since?: string;
  featureRows: FPFeatureRow[] | null; contributions: FPContribution[] | null; profile: number[]; baseProfile: number[]; days: (number | null)[];
  changePoints: FPChangePoint[]; explain: string[] | null; busyNow: string; busyBase: string; typeNow?: string; typeBase?: string;
  looksLike: { kind: string; system: string; id: string; dist: number; status: string }[] };
/** One element the graph walk ranks (GET /api/rootcause/walk, docs/graph-rca.md). */
export type WalkCause = {
  Rank: number; Element: string; Members?: string[]; Kind: string; Label: string; Name: string; Link?: string; Score: number;
  SlowVMs: number; SlowPct: number; AllVMs?: number; OfItPct: number; Measured: boolean; Metric?: string;
  Now?: number; Normal?: number; Z?: number; Anomaly: number; Corr?: number; Text: string;
};
export type WalkResp = {
  Window: string; Start: string; End: string; Focus: string; StepSec: number; Site?: string; Incident?: string;
  SlowVMs: number; Capped?: boolean; Elements: number; Edges: number; Iter: number; Converged: boolean; Clear: boolean;
  Causes: WalkCause[]; Bubble?: WalkCause; Agreement?: "agree" | "near" | "differ"; Verdict: string;
  Queries: number; Errors?: string[]; NotCovered: string[]; TookMs: number; ReadMs: number; GraphMs: number; WalkMs: number; At: string;
};

// Slow decay report (GET /api/decay, docs/decay.md): what got slowly worse over 5 weeks.
export type DecayRow = {
  Measure: string; Kind: string; KindLabel: string; What: string; Unit: string; System: string; Object: string;
  Points: (number | null)[]; Then: number; Now: number; Change: number; Ratio: number; Trend: number; UpWeeks: number; Steady: boolean;
};
export type DecayMeasure = { ID: string; Kind: string; KindLabel: string; What: string; Unit: string; MinAbs: number; MinRel: number; Top: number; Checked: number };
export type DecayReport = { Rows: DecayRow[]; Total: number; Kinds: Record<string, number>; Weeks: string[]; Measures: DecayMeasure[]; Errors: string[]; At: string;
  /** Rows left out: their rise is a definition change at an upgrade (docs/definition-changes.md). */
  DefChanged?: string[] };

/** One path's numbers from SAN Analytics ITL rows (internal/api/pathlatency.go, docs/path-latency.md). */
export type PathEnd = { FCID: string; WWPN: string; Switch: string; Port: string; VC: string; Host: string; Cluster: string; VMs: number; Array?: string; FEPort?: string };
export type PathLat = {
  Fabric: string; Switch: string; Side: string; Proto: string; VSAN: number; Initiator: PathEnd; Target: PathEnd; IOPS: number;
  ECTMs: number | null; ReadMs: number | null; WriteMs: number | null; DALMs: number | null; PathMs: number | null;
  MBps: number | null; IOKB: number | null; Outstanding: number | null; ErrorsPerMin: number | null;
  WriteHostDelayMs?: number | null; WriteArrayDelayMs?: number | null; SiblingMs: number | null; Imbalanced: boolean;
  Verdict: "path" | "array" | "normal" | "idle"; Source: "itl" | "it";
};
export type PathLUN = { Switch: string; Fabric: string; VSAN: number; Initiator: string; Target: string; InitiatorWWPN: string; TargetWWPN: string; Host: string; Array: string; LUN: string; IOPS: number; ECTMs: number | null; DALMs: number | null };
export type PathLatency = {
  Window: string; Paths: PathLat[] | null; Total: number; LUNs?: PathLUN[] | null;
  ECTMs: number | null; DALMs: number | null; PathMs: number | null; Owner: "" | "path" | "array" | "none";
  Imbalanced: number; Wanted: number; Covered: number; Measured?: number; Note?: string; Errors: string[] | null;
  /** VM or device: each LUN and how many of its host-to-array-port paths have numbers. */
  Disks?: { NAA: string; Array: string; Vendor: string; Wanted: number; Covered: number; ECTMs?: number | null }[] | null;
};
