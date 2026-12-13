// Inventory: VMs, hosts, LUNs, paths, OpenShift (internal/topology).
// Part of the API types by area (docs/dev-areas.md); import from "../api", which re-exports every part.
import { enc, refLink } from "./client";
import type { ArrayUnread } from "./arrays";

// Types mirror the Go JSON (field names as in internal/topology).
export type VMRow = { VC: string; Name: string; Cluster: string; Host: string; Datastore: string; DatastoreNAA: string; RDMs: number; Paths: number; BlindPaths: number; Fabrics: number; Site?: string };
export type HostRow = { VC: string; Name: string; Cluster: string; FI: string; HBAs: number; LUNs: number; VMs: number; Site?: string;
  /** Hosts list: ESXi release and config-max state; null = not read. */ ESXi?: HostESXi | null };
export type LUNRow = {
  /** Its array or cluster is not read: array, size and groups are unknown, not absent. */
  NotRead?: ArrayUnread; NAA: string; Kind: string; RDMNoHosts: boolean; Hosts: number; Datastores: number; RDMVMs: number; VMs: number; DatastoreNames: string; SizeBytes: number; Array: string; Device: string; Group: string; RDMNames: string;
  System?: string; Volume?: string; Site?: string }; // NetApp cluster and svm/volume/lun, or PowerFlex system and volume
export type Target = {
  WWPN: string; Switch: string; SwitchPort: string; Zone: string; Array?: string; FEPort?: string; Vendor?: string;
  /** The ONTAP FC LIF with this WWPN, when Harvest lists it (fc_lif_labels). */
  Cluster?: string; SVM?: string; LIF?: string; HomeNode?: string; HomePort?: string; ALUA?: AluaState; Node?: string; LIFState?: string;
};
/** Where a device lives: PowerMax, PowerFlex (over IP, by the SDC), NetApp ONTAP, or not known. */
export type Platform = "powermax" | "powerflex" | "netapp" | "vast" | "";
export type PathRow = {
  VM: string; VC: string; Host: string; Cluster: string; FI: string; WWPN: string; NAA: string; Via: string; LUNKind: string; HostSeesLUN: boolean;
  Fabric: string; Switch: string; SwitchPort: string; VSAN: number; Targets: Target[] | null; ZonesRead: boolean; UCSDomain: string; FISide: string;
  /** The site of Switch ("" without sites): each site has its own fabrics A and B, so zone links carry it (fsite). */
  FabricSite?: string;
  FIPortChannel?: string; FIUplinks?: string[]; SwitchPCMembers?: string[];
  /** How FIUplinks was found: "ucs" (FI pinning), "logins" (matched by fabric login), "only" (the FI's only port-channel). */
  FIPinnedBy?: "ucs" | "logins" | "only" | "";
  /** Those of FIUplinks (or of the port-channel) that UCS reports not up. */
  FIUplinksDown?: string[];
  Array: string; Device: string; StorageGroups: string[] | null;
  /** The PowerMax SRP the device draws from: set only on an array with one SRP (Unisphere does not say per group). */
  SRP?: string;
  /** fc, ip (PowerFlex SDC, NetApp iSCSI/NVMe: no HBA, fabric or ports) or unknown (TransportWhy says why: no lanes). */
  Transport?: "fc" | "ip" | "unknown"; TransportWhy?: string;
  Platform?: Platform; FabricPolled?: boolean; LoginUnknown?: string; PFSystem?: string; PFPool?: string; PFVolume?: string; VASTCluster?: string; VASTVolume?: string; NetAppSerial?: string;
  NetApp?: NALUN; // the ONTAP LUN behind a NetApp device (Harvest's labels, in the topology)
  /** PowerMax masking read: the device's port groups for this HBA. Targets then holds only their ports;
   * Unmasked the zoned ports outside them (no I/O of this device). Empty Targets + Unmasked: no path. */
  PortGroups?: string[]; Unmasked?: Target[]; ReportingNodes?: string[];
  /** NVMe-oF controllers this host reaches the namespace through (ESXi's own list; docs/nvme-paths.md).
   * TCP rows have WWPN "" (no HBA, FI or switch); FC rows only the controllers of this HBA. */
  NVMe?: NVMePath[];
};
/** ANA state of an NVMe path: optimized, non-optimized, inaccessible, persistent-loss, change, or "" (not given). */
export type NVMePath = {
  Adapter: string; Transport: "fc" | "tcp" | "rdma" | ""; SubNQN: string; Controller?: string; Number: number;
  /** TCP/RDMA ip:port; FC the array port WWPN. */
  Address?: string; HostWWPN?: string; NSID: number; ANA: string;
  /** What the NQN names: ONTAP subsystem, PowerMax serial, PowerFlex system id. */
  Subsystem?: string; Vendor?: string;
};
export type NVMeSubsystem = {
  NQN: string; Vendor: string; ID: string; Array: string; Transports: string[] | null;
  Hosts: number; Namespaces: number; Paths: number; Optimized: number; NonOpt: number; Down: number; NoState: number; Unlinked: number;
};
export type NVMeRow = NVMePath & { VC: string; Host: string; Cluster: string; NAA: string; Platform: Platform; Array: string };
/** Short words for an ANA state and its tag class. */
export function anaTag(s: string): [string, string] {
  switch (s) {
    case "optimized": return ["optimized", "ok"];
    case "non-optimized": return ["non-optimized", "info"];
    case "inaccessible": return ["inaccessible", "crit"];
    case "persistent-loss": return ["lost", "crit"];
    case "change": return ["changing", "warn"];
    default: return ["state not given", "info"];
  }
}
export const nvmeTransport = (t: string): string => (t === "tcp" ? "NVMe/TCP" : t === "fc" ? "NVMe/FC" : t === "rdma" ? "NVMe/RDMA" : "NVMe");
export type NALUN = { Cluster: string; SVM: string; Volume: string; LUN: string; Node: string; SizeBytes: number; Aggr: string; NVMe?: boolean; /** LUN page: the igroups it is mapped to. */ Igroups?: string[] | null };
/** NetApp path state of one LIF for one LUN: "not known" when the LUN's node or the LIF's node is not in Harvest. */
export type AluaState = "optimized" | "non-optimized" | "not known";
export type AluaCount = { Optimized: number; NonOptimized: number; Unknown: number; Policy?: string };
export type PathCount = AluaCount & { NAA: string; Total: number; Live: number };
/**
 * One short line on how a device's live paths split by ALUA state: NetApp "2 active-optimized, 2 active-non-optimized"
 * (a LIF on the LUN's node is optimized; on another reporting node, non-optimized); PowerMax "4 active-optimized
 * (active/active)" from the count's Live paths; "" when nothing is counted.
 */
export function aluaLine(c?: (AluaCount & { Live?: number }) | null): string {
  if (!c) return "";
  if (c.Policy === "active-active") return c.Live ? `${c.Live} active-optimized (active/active)` : "";
  if (c.Policy && c.Policy !== "alua") return "";
  return [c.Optimized && `${c.Optimized} active-optimized`, c.NonOptimized && `${c.NonOptimized} active-non-optimized`, c.Unknown && `${c.Unknown} not known`].filter(Boolean).join(", ");
}
/** A host's live paths by ALUA state, from the topology (api esxpaths.go). */
export type HostALUA = { Devices: number; Optimized: number; NonOptimized: number; Unknown: number; ActiveActive: number; Live: number; Total: number; Capped?: boolean };
export type Issue = { Kind: string; VC: string; Object: string; Detail: string };
export type VMDetail = {
  VC: string; Name: string; URL: string; Host: string; Cluster: string; FI: string; HostURL: string;
  Datastore: string; DatastoreCluster: string; DatastoreNAA: string; DatastoreSize: number;
  RDMs: string[] | null; Paths: PathRow[] | null; SharedDatastoreVMs: string[] | null; Issues: Issue[] | null;
  /** Every datastore the export names for the VM, home first; NAAs empty for NFS and vSAN. */
  Datastores?: VMDatastore[] | null;
  /** Per device: its paths and, for NetApp, how many are optimized (ALUA). */
  PathCounts?: PathCount[] | null;
  /** The VM's host already runs with a path down (see HostDegraded). */
  HostDegraded?: HostDegraded | null;
};
export type VMDatastore = { Name: string; Cluster: string; Home: boolean; SizeBytes: number; NAAs: string[] | null; NotSAN?: string };
export type HBAHop = { WWPN: string; Fabric: string; Switch: string; Port: string; Zones: number; UCSDomain: string; FISide: string; Profile: string; /** UCS server of the vHBA, "chassis-1/blade-3". */ Server?: string; Model?: string; Driver?: string; Firmware?: string;
  PortState?: string; PortSpeed?: string; FIUplinks?: number; FIUplinksUp?: number; LoginUnknown?: string };
export type HostDetail = HostRow & { URL: string; WWPNs: string[] | null; Fabric: HBAHop[] | null; VMNames: string[] | null; Issues: Issue[] | null; UsedLUNs: number; SeenLUNs: number; VMList: { Name: string; Datastore: string; DatastoreNAA?: string; RDMs: number; FC?: boolean }[] | null;
  Arrays?: HostArray[] | null;
  /** The host already runs with a path down (one fabric, no path, or an HBA down); absent when not, or not known. */
  Degraded?: HostDegraded | null;
  /** ESXi release and LUN / path counts against the config maximum; null = not read. */
  ESXi?: HostESXi | null };
/** Why a host is already one failure from losing storage (api topology/degraded.go). Line: one plain sentence. */
export type HostDegraded = { State: "none" | "one" | "degraded"; Line: string; Down?: DownHBA[] | null };
/** An HBA that carries no path. Switch/Port only when it logs in; UCSDomain/FISide its fabric interconnect. */
export type DownHBA = { WWPN: string; Fabric: string; Why: string; Switch?: string; Port?: string; UCSDomain?: string; FISide?: string };
/** A host's ESXi release ("8.0U3", build) and its LUNs and paths against the ESXi configuration maximum. */
export type HostESXi = { Version: string; Release: string; Build: string; LUNs: number; Paths: number | null; MaxLUNs: number; MaxPaths: number; LimitNote?: string; State: "ok" | "near" | "over" };
/** One virtual disk of a VM (GET /api/vsphere/vm-disks). */
export type VDisk = { Unit: string; Datastore: string; SizeKB: number | null; Provision: string; RDM: string; RDMMode: string; Sharing: string; BusSharing: string; Mode: string;
  /** vCenter's Limit - IOPs on the disk; absent: unlimited or not read. */ IOPSLimit?: number };
export type VMDisksResp = { Read: boolean; Disks: VDisk[] };
/** An array a host reaches (behind the LUNs it sees): PowerMax serial, NetApp cluster or PowerFlex system. */
export type HostArray = { Name: string; Platform: "powermax" | "netapp" | "powerflex"; LUNs: number };
export type DeleteCheck = { Verdict: string; Reason: string; Checked: string[]; Missing: string[]; Hold?: string[] };
export type PFVolume = { System: string; Name: string; Pool: string; Type: string; Snapshot: boolean; SDCs: { SDC: string; IP: string; OS: string }[] | null };
export type PVCRef = { Cluster: string; PV: string; Claim: string; Phase: string; Pods: string[] | null };
export type PMVolume = { Unisphere: string; Array: string; Device: string; Name: string; SizeBytes: number; StorageGroups: string[] | null; /** LUN page: the masking views of its groups. */ Masking?: { Read: boolean; Views?: string[] | null } | null;
  /** LUN page: the SRP it draws from (an array with one SRP). */ SRP?: string };
/** The VAST block volume behind a device, with the block hosts it is mapped to (ESXi: matched to an ESXi host). */
export type VASTVolume = { Cluster: string; Name: string; View: string; Tenant: string; State: string; SizeBytes: number; UsedBytes: number; Hosts: { Name: string; NQN: string; ESXi: boolean }[] | null };
export type LUNDetail = LUNRow & { VAST?: VASTVolume | null; PowerFlex: PFVolume | null; PowerMax: PMVolume | null; NetApp?: NALUN | null; PVCs: PVCRef[] | null; OpenShift: boolean; DatastoreRefs: string[] | null; RDMVMRefs: string[] | null; HostRefs: string[] | null; VMRefs: string[] | null; VMCountNote?: string; Delete: DeleteCheck };
export type PVRow = {
  Cluster: string; PV: string; Claim: string; Namespace: string; StorageClass: string; Driver: string; Phase: string; Backend: string; Linked: boolean;
  Handle: string; SizeBytes: number; Pods: number; PodNames: string; NAA: string; Array: string; Device: string; Group: string; PFSystem: string; PFVolume: string; PFPool: string; ONTAPVolume: string; NASVolume?: string;
  /** Why the device is not linked (array not read, device not on it, handle unreadable). */
  Why?: string;
  /** A VAST CSI PV: its block volume or NFS directory (Cluster empty when not found on a VAST cluster). */
  VAST?: PVVAST | null;
};
export type PVVAST = { Cluster: string; Source: string; Kind: "block" | "file"; Volume: string; View: string; Path: string; Quota: string; VIPPool: string; Why?: string };
export type OCPCluster = {
  Name: string; Collected: string; PVs: number; Bound: number; Unbound: number; NoPods: number; Unlinked: number; Pods: number; Namespaces: number; SizeBytes: number;
  Backends: Record<string, number>; BackendBytes: Record<string, number>;
  /** How the collector's last read of this cluster ended (partial, failed) and why. */
  Result?: string; Reason?: string;
};
/** A configured cluster this snapshot does not count as read; Reason: why the collector cannot read it now. */
export type OCPUnread = { Name: string; Why: string; Result?: string; Reason?: string };
export type OCPSummary = { Clusters: OCPCluster[] | null; Namespaces: { Cluster: string; Namespace: string; PVs: number; SizeBytes: number }[] | null; StorageClasses: { Name: string; N: number }[] | null; Unread?: OCPUnread[] | null };
/** A search hit. Ref is the object's key (vm, host, datastore, lun, pvc, vcenter) or the page to open ("/..."). System: a LUN hit's array or PowerFlex system. */
/** A search hit. Page, when set, is the page it opens (a datastore: its LUN page, with the VMs on it). */
export type Hit = { Kind: string; Ref: string; Name: string; Where?: string; System?: string; Page?: string };
/** Where a search hit opens. */
export function hitLink(h: Hit): string {
  return h.Page || refLink(h.Kind, h.Ref);
}
export type Summary = {
  Summary: { VCenters: number; Clusters: number; Hosts: number; VMs: number; Datastores: number; LUNs: number; /** PowerFlex snapshots seen as devices: not in LUNs. */ Snapshots?: number; LUNsByKind: Record<string, number>; Issues: Record<string, number>; BuiltAt: string };
  Snapshot: { SHA256: string; Loaded: string };
  /** Which kinds of source the site has (configured, or in the topology). */
  Present?: Present;
};
export type Present = { VMware: boolean; Aria: boolean; PowerMax: boolean; PowerFlex: boolean; NetApp: boolean; MDS: boolean; UCS: boolean; OpenShift: boolean };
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
  hba_login_unknown: "HBA login not known: a configured switch is unread",
  hba_not_zoned: "HBA in no active zone",
  zone_member_unresolved: "Zone member without a pWWN",
  zone_vsan_mismatch: "Zone member logged in on another VSAN",
  switch_two_fabrics: "Switch carries both fabrics as VSANs",
  powerflex_volume_unmapped: "PowerFlex volume mapped to no SDC",
  powerflex_unmapped_in_use: "PowerFlex volume ESXi uses, mapped to no SDC",
  pv_unbound: "Released OpenShift PV still holding storage",
  single_fabric: "VM with storage on one fabric only",
  zone_member_offline: "Active zone with a member that is logged in nowhere",
};

/** Issue kinds that are build summaries ("12 NVMe namespaces from Harvest, 10 linked"), not risks: kept for
 * Sources and Setup checks, never counted or listed as an inventory risk. */
export const infoIssues = ["nvme_namespaces", "nvme_powermax", "vast_volumes"];

/** The fabric page of a switch, opened on one port. */
export const portLink = (sw: string, port: string) => `/fabric/${enc(sw)}?port=${enc(port)}`;
/** The page of one array: a PowerMax serial, NetApp cluster or PowerFlex system. */
export const arrayLink = (name: string, platform?: string) => `/arrays/${enc(name)}${platform ? `?platform=${platform === "netapp" ? "ontap" : enc(platform)}` : ""}`;

/** GET /api/facets: the list filters' options, each counted under the other filters. */
export type Facets = {
  VCenters: { Name: string; VMs: number; Hosts: number; LUNs: number }[];
  Arrays: { Name: string; Platform: string; LUNs: number; VMs: number }[];
  Clusters: { VC: string; Name: string; VMs: number; Hosts: number }[];
};

/** GET /api/vms/{vc}/{name}/pflexlimits: the PowerFlex I/O limit each of a VM's PowerFlex disks has on its host
 * (the host's SDC), with the volume's last-hour peak. Limits: 0 = unlimited, absent = not known. */
export type PFDiskLimit = {
  NAA: string; System: string; Volume: string; SDC: string;
  LimitIOPS?: number; LimitMBps?: number; PeakIOPS?: number; PeakMBps?: number;
  /** SDCs the volume is mapped to; Exact: one, so the peak is this host's own. */
  Hosts: number; Exact: boolean;
  /** Last-hour peak IOPS or MB/s at or past 90% of the limit (only when Exact). */
  Near: boolean; Note?: string;
};
export type PFLimits = { Host: string; Disks: PFDiskLimit[] };
