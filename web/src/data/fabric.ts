// Fabric: switches, FIs, impact, congestion, optics, replication, switch health.
// Part of the API types by area (docs/dev-areas.md); import from "../api", which re-exports every part.
import { enc } from "./client";

export type Switch = { Name: string; Fabric: string; Collected: string; ZonesRead: boolean; Ports: number; PortsUp: number; Logins: number; HostHBAs: number };
/** Array/ArrayPort: PowerMax serial and "FA-1D:4", or NetApp cluster and "svm/lif". FI: "domain/A" when the login is a UCS FI NPV uplink; ViaFI when it is a vHBA behind one. */
export type PortLogin = { WWPN: string; VC: string; Host: string; Zones: number; Array?: string; ArrayPort?: string; FI?: string; ViaFI?: string };
export type SwitchPort = { Port: string; State: string; Mode: string; Speed: string; VSAN: number; Logins: PortLogin[] | null };
export type FI = { Domain: string; Side: string; VHBAs: number; Uplinks: number; UplinksUp: number; ESXiHBAs: number;
  /** Site of the UCS domain; SAN port-channel ids; speed of the uplinks that are up (Gbps, 0 when UCS reports none). */
  Site?: string; PortChannels?: string[] | null; SpeedGbps?: number };
/** One FC uplink of a fabric interconnect and the MDS port its own pWWN logged in on (internal/topology/fi.go). */
export type FIUplink = { Port: string; PortChannel: string; State: string; Speed: number; MaxSpeed: number; Xcvr: string; WWPN: string;
  Switch: string; SwitchPort: string; Fabric: string; /** vHBAs pinned here; -1 when UCS does not report pinning. */ Pinned: number };
export type FIPortChannel = { ID: string; Name: string; State: string; Speed: number; Members: number; MembersUp: number; Switch: string; SwitchPort: string; Pinned: number };
/** One server vHBA on the FI. Pinned: "1/25", "pc-10", "" when not reported. Host: the ESXi host with this HBA. */
export type FIVHBA = { WWPN: string; VHBA: string; Profile: string; Server: string; VC: string; Host: string; Pinned: string; Switch: string; SwitchPort: string };
/** Live numbers of one uplink or port-channel; null when not measured. MDSTxWait is % of 15 minutes. */
export type FIPortNumbers = { RxBps: number | null; TxBps: number | null; Util: number | null; Errors: number | null;
  MDSUtil: number | null; MDSCRC: number | null; MDSTxWait: number | null; MDSCredit: number | null };
export type FIFault = { Port: string; Code: string; Severity: string; Descr: string };
/** GET /api/fabric/fi/{domain}/{side}: one fabric interconnect. Numbers keyed by uplink port ("1/25") or "pc-<id>". */
export type FIDetail = { Domain: string; Side: string; Site: string; Peer: string; PinningKnown: boolean;
  Uplinks: FIUplink[] | null; PortChannels: FIPortChannel[] | null; VHBAs: FIVHBA[] | null;
  Numbers: Record<string, FIPortNumbers> | null; Faults: FIFault[] | null; StatsAvailable: boolean; Notes: string[] | null };
/** The FI step of a VM's or host's SAN path (HopHealth.FIs). Util 0..1 and Errors (last hour) from UCS counters. */
export type FIHealth = { Domain: string; Side: string; PortChannel?: string; Uplinks: string[] | null; Down: string[] | null;
  Faults: FIFault[] | null; Util: number | null; Errors: number | null };
export const fiLink = (domain: string, side: string) => `/fabric/fi/${enc(domain)}/${enc(side)}`;
export type FabricOverview = { Switches: Switch[] | null; FIs: FI[] | null };
export type SwitchDetail = Switch & { PortList: SwitchPort[] | null; PortChannels?: PortChannel[] | null; PortChannelsKnown?: boolean };
/** One port-channel and its member ports ("show port-channel database", docs/portchannel.md). */
export type PortChannel = { Switch: string; Name: string; State: string; Speed: string; Members: { Port: string; State: string; Speed: string }[] | null };
export type ImpactVM = { VC: string; Name: string; Host: string; Cluster: string; Devices: number };
export type ImpactCluster = { Cluster: string; LoseAccess: number; LoseRedundancy: number };
export type ImpactTransit = { Switches: string[]; ISLPorts: number; Crossing: number; Note: string };
export type Impact = { Target: string; Lanes: number; Unknown: number; UnknownWhy?: "zoning" | "hba" | "ucs" | ""; Transit?: ImpactTransit | null; ByZoning?: number; ByZoningNote?: string; LoseAccessCount: number; LoseRedundancyCount: number; LoseAccessHosts?: number; LoseAccessHostNames?: string[] | null; LoseAccess: ImpactVM[] | null; LoseRedundancy: ImpactVM[] | null;
  Clusters: ImpactCluster[] | null; Cluster: string; LoseAccessTotal: number; LoseRedundancyTotal: number; AccessOffset: number; RedundancyOffset: number; Limit: number;
  PowerFlex?: PFImpact | null };
/** PowerFlex part of an impact (internal/topology/impact_pflex.go). Verdict: survivable | check first | lose access | management only. */
export type PFImpact = { Verdict: string; Reasons: string[] | null; Domains: PFDomain[] | null; Volumes: number; VolumeList: string[] | null;
  SDCs: string[] | null; SDCCount: number; Hosts: number; VMs: number; PVs: string[] | null; PVCount: number; Note: string };
export type PFDomain = { System: string; PD: string; SDSDown: string[] | null; AlreadyDown: string[] | null; SDSTotal: number; FaultSets: number; Pools: string[] | null; ReadAt: string };
// Fabric congestion (/api/fabric/congestion): culprit, victim and spreading ports.
export type CongestedPort = {
  Switch: string; Fabric: string; Port: string; Kind: "host" | "array" | "isl" | "fi" | "other"; Attached: string; Host: string;
  Role: "culprit" | "victim" | "spreading"; Cause: string; Text: string;
  TxWaitPct: number; RxWaitPct: number; Util: number; CreditLoss: number; Discards: number; TxWaitPeak: number;
  /** The array and its front-end port on an array link. */
  Array?: string; ArrayPort?: string;
};
export type CongestionResp = { Ports: CongestedPort[]; Culprits: number; Victims: number; Spreading: number; RxWait: boolean; TxWaitWarn: number; UtilWarn: number; UtilBad: number; Errors: string[] | null; At: string };
export type OpticPort = {
  Switch: string; Fabric: string; Port: string; Kind: string; Attached: string; Host: string; State: "bad" | "weak" | "dropping" | "ok"; Text: string;
  RxDBm: number; TxDBm: number; RxNormal: number; RxDrop: number; RxMargin: number; RxWarnLo: number; RxAlarmLo: number; TxWarnLo: number; TxAlarmLo: number;
  TempC: number; CRC24h: number;
  /** The array and its front-end port on an array link. */
  Array?: string; ArrayPort?: string;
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
  /** Rows per array or cluster matching every filter but array. */
  Systems?: Record<string, number>;
};
export type HealthCheck = { name: string; title: string; state: "pass" | "warn" | "fail" | "unknown"; reason: string };
export type SwitchHealth = { Switch: string; Fabric: string; State: "pass" | "warn" | "fail" | "unknown"; ReadAt: string; Checks: HealthCheck[] };
export type SwitchHealthResp = { Switches: SwitchHealth[]; Fail: number; Warn: number; Pass: number; Unread: number; FailChecks: number; WarnChecks: number; Errors: string[] | null; At: string };
