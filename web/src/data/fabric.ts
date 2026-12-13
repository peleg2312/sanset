// Fabric: switches, FIs, impact, congestion, optics, replication, switch health.
// Part of the API types by area (docs/dev-areas.md); import from "../api", which re-exports every part.
import { enc } from "./client";

export type Switch = { Name: string; Fabric: string; Collected: string; ZonesRead: boolean; Ports: number; PortsUp: number; Logins: number; HostHBAs: number; Site?: string; Stale?: boolean;
  /** How its login (FLOGI) read went: read | refused | npv | failed; absent in old inventories (then loginsUnread guesses). */ FlogiState?: string; FlogiWhy?: string };
export { loginsUnread, loginsUnreadWhy, LOGINS_NOTE } from "../loginsUnread";
/** Array/ArrayPort: PowerMax serial and "FA-1D:4", or NetApp cluster and "svm/lif". FI: "domain/A" when the login is a UCS FI NPV uplink; ViaFI when it is a vHBA behind one. */
export type PortLogin = { WWPN: string; VC: string; Host: string; Zones: number; ZonesUnread?: boolean; Array?: string; ArrayPort?: string; FI?: string; ViaFI?: string };
export type SwitchPort = { Port: string; State: string; Mode: string; Speed: string; VSAN: number; Logins: PortLogin[] | null };
export type FI = { Domain: string; Side: string; VHBAs: number; Uplinks: number; UplinksUp: number; ESXiHBAs: number;
  /** Site of the UCS domain; SAN port-channel ids; speed of the uplinks that are up (Gbps, 0 when UCS reports none). */
  Site?: string; PortChannels?: string[] | null; SpeedGbps?: number };
/** One FC uplink of a fabric interconnect and the MDS port its own pWWN logged in on (internal/topology/fi.go). */
export type FIUplink = { Port: string; PortChannel: string; State: string; Speed: number; MaxSpeed: number; Xcvr: string; WWPN: string;
  Switch: string; SwitchPort: string; Fabric: string; /** vHBAs pinned here; -1 when UCS does not report pinning. */ Pinned: number };
export type FIPortChannel = { ID: string; Name: string; State: string; Speed: number; Members: number; MembersUp: number; Switch: string; SwitchPort: string; SwitchPorts?: number; Pinned: number };
/** One server vHBA on the FI. Pinned: "1/25", "pc-10", "" when not reported. Host: the ESXi host with this HBA. */
export type FIVHBA = { WWPN: string; VHBA: string; Profile: string; Server: string; VC: string; Host: string; Pinned: string; Switch: string; SwitchPort: string; LoginOnly?: boolean };
/** Live numbers of one uplink or port-channel; null when not measured. MDSTxWait is % of 15 minutes. */
export type FIPortNumbers = { RxBps: number | null; TxBps: number | null; Util: number | null; Errors: number | null;
  MDSUtil: number | null; MDSCRC: number | null; MDSTxWait: number | null; MDSCredit: number | null };
export type FIFault = { Port: string; Code: string; Severity: string; Descr: string };
/** GET /api/fabric/fi/{domain}/{side}: one fabric interconnect. Numbers keyed by uplink port ("1/25") or "pc-<id>". */
export type FIDetail = { Domain: string; Side: string; Site: string; Peer: string; PinningKnown: boolean;
  /** UCS Central cannot see this domain now: the numbers are the last good read, kept since StaleSince. */
  Stale?: boolean; StaleReason?: string; StaleSince?: string;
  Uplinks: FIUplink[] | null; PortChannels: FIPortChannel[] | null; VHBAs: FIVHBA[] | null;
  Numbers: Record<string, FIPortNumbers> | null; Faults: FIFault[] | null; StatsAvailable: boolean; Notes: string[] | null;
  /** The FI's server ports (each the cable to one IOM fabric port of a chassis); ServerStats: their counters are known (UCS Manager), else states only. */
  ServerPorts?: FIServerPort[] | null; ServerStats?: boolean;
  /** Oversubscription and "one uplink down" (internal/api/fi_load.go). */
  Load?: FIUplinkLoad | null };
/** One FI server port: the link from the FI to IOM IOMPort of Chassis. Util 0..1 (busier direction, 15 min), Errors in the last hour at both ends. */
export type FIServerPort = { Port: string; Chassis: string; IOM: string; IOMPort: string; Up: boolean; Speed: number; Util?: number; Errors?: number };
/** The blade side of one vHBA (GET /api/hosts/{vc}/{name}/ucs-links): VIC counters, the IOM host port, the chassis' links to its FI. */
export type BladeLink = { WWPN: string; Domain: string; Side: string; Server: string; Chassis?: string; IOM?: string; HostPort?: string; HostPortUp?: boolean;
  HostPortErrors?: number; VHBAErrors?: number; VHBADropped?: number; VHBARxBps?: number; VHBATxBps?: number;
  Links: number; LinksUp: number; LinkUtil?: number; LinkErrors?: number; StatsAvailable: boolean };
export type HostBladeLinks = { Links: BladeLink[]; Notes?: string[] | null };
/** One FI uplink or SAN port-channel's load: vHBAs on it (CountedBy ucs | logins | only), nominal ratio, last week's peak and the same with one down. */
export type FILane = { Lane: string; PortChannel: boolean; State: string; SpeedGbps: number; Members?: number; MembersUp?: number; Switch?: string; Ports?: string[] | null;
  VHBAs: number; Hosts: number; CountedBy: string; VHBAGbps: number; Ratio: number; PeakUtil?: number | null;
  DownWhat: string; DownSpeedGbps: number; DownRatio?: number; DownUtil?: number | null; Over: boolean; DownNote?: string };
export type FIUplinkLoad = { Lanes: FILane[] | null; AssumedVHBAGbps: number; Issues: string[] | null; Notes: string[] | null };
/** GET /api/fabric/fi-load?switch=: each FI's lanes landing on the switch (no switch: only FIs with an issue). */
export type SwitchFILoad = { FI: string; Lanes: FILane[] | null; Issues: string[] | null };
/** The FI step of a VM's or host's SAN path (HopHealth.FIs). Util 0..1 and Errors (last hour) from UCS counters. */
export type FIHealth = { Domain: string; Side: string; PortChannel?: string; Uplinks: string[] | null; Down: string[] | null;
  Faults: FIFault[] | null; Util: number | null; Errors: number | null;
  /** The MDS end of those uplinks (UCS Central 2.0+ has no port counters): busiest landing port 0..1, CRC errors last hour. */
  MDSUtil?: number; MDSErrors?: number };
export const fiLink = (domain: string, side: string) => `/fabric/fi/${enc(domain)}/${enc(side)}`;
export type FabricOverview = { Switches: Switch[] | null; FIs: FI[] | null };
export type SwitchDetail = Switch & { PortList: SwitchPort[] | null; PortChannels?: PortChannel[] | null; PortChannelsKnown?: boolean };
/** One port-channel and its member ports ("show port-channel database", docs/portchannel.md). */
export type PortChannel = { Switch: string; Name: string; State: string; Speed: string; Members: { Port: string; State: string; Speed: string }[] | null };
export type ImpactVM = { VC: string; Name: string; Host: string; Cluster: string; Devices: number };
export type ImpactCluster = { VC?: string; Cluster: string; LoseAccess: number; LoseRedundancy: number };
export type ImpactTransit = { Switches: string[]; ISLPorts: number; Crossing: number; Checked?: boolean; Cut?: number; Note: string };
export type Impact = { Target: string; Lanes: number; Unknown: number; UnknownWhy?: "zoning" | "hba" | "ucs" | ""; Transit?: ImpactTransit | null; StaleNote?: string; Replication?: string; Takeover?: string; CheckFirst?: boolean; StaleSwitches?: string[] | null; StaleDomains?: string[] | null; ByZoning?: number; ByZoningNote?: string; LoseAccessCount: number; LoseRedundancyCount: number; LoseAccessHosts?: number; LoseAccessHostNames?: string[] | null; AlreadyDownHosts?: number; AlreadyDown?: string[] | null; LoseAccess: ImpactVM[] | null; LoseRedundancy: ImpactVM[] | null;
  Clusters: ImpactCluster[] | null; Cluster: string; LoseAccessTotal: number; LoseRedundancyTotal: number; AccessOffset: number; RedundancyOffset: number; Limit: number;
  PowerFlex?: PFImpact | null };
/** PowerFlex part of an impact (internal/topology/impact_pflex.go). Verdict: survivable | check first | lose access | management only. */
export type PFImpact = { Verdict: string; Reasons: string[] | null; Domains: PFDomain[] | null; Volumes: number; VolumeList: string[] | null;
  SDCs: string[] | null; SDCCount: number; Hosts: number; VMs: number; PVs: string[] | null; PVCount: number; Note: string };
export type PFDomain = { System: string; PD: string; SDSDown: string[] | null; AlreadyDown: string[] | null; SDSTotal: number; FaultSets: number; Pools: string[] | null; ReadAt: string };
// Fabric congestion (/api/fabric/congestion): culprit, victim and spreading ports.
export type CongestedPort = {
  Switch: string; Fabric: string; Port: string; Kind: "host" | "array" | "isl" | "fi" | "core" | "unused" | "other"; Attached: string; Host: string;
  Role: "culprit" | "victim" | "spreading"; Cause: string; Text: string;
  TxWaitPct: number; RxWaitPct: number; Util: number; CreditLoss: number; Discards: number; TxWaitPeak: number;
  /** The array and its front-end port on an array link. */
  Array?: string; ArrayPort?: string;
  /** On a UCS FI uplink (NPV): "likely slow drainer: esx-.. vHBA .. (why)", or why it is not known. */
  Drainer?: string;
};
export type CongestionResp = { Ports: CongestedPort[]; Culprits: number; Victims: number; Spreading: number; RxWait: boolean; TxWaitWarn: number; UtilWarn: number; UtilBad: number; Errors: string[] | null; At: string;
  /** Switches with load but no TxWait readings (NX-OS 8.2): slow drain not measured there. */
  NoTxWait?: string[] };
// Slow-drain protection coverage (/api/fabric/slowdrain, docs/slow-drain-protection.md).
/** yes | no | unknown; host FPIN also "bug" (a release with the StorageFPIN bug: FPIN must stay off). */
export type SDVerdict = "yes" | "no" | "bug" | "unknown" | "";
export type SlowDrainSwitch = {
  Switch: string; Fabric: string; Site: string; Version: string; CanFPIN: SDVerdict; CanDIRL: SDVerdict; ReleaseNote?: string;
  ConfigDay: string; FPM: boolean; Policies: string[] | null; Actions: string[] | null; SendsFPIN: SDVerdict; DIRL: SDVerdict; Portguard: SDVerdict;
  SlowportMs: number; CongDropMs: number; NoCreditDropMs: number; Hosts: number; HostFPIN: Record<string, number> | null; VMs: number;
  Offenders: number; Unprotected: number; Fix: string[] | null;
};
export type SlowDrainOffender = {
  Switch: string; Fabric: string; Site: string; Port: string; Kind: "host" | "fi" | "array"; Attached: string; Host?: string; Hosts: number;
  Array?: string; ArrayPort?: string; Windows: number; Days: number; CreditLoss: number; VMsOnSwitch: number; Score: number;
  SendsFPIN: SDVerdict; DIRL: SDVerdict; Portguard: SDVerdict; HostFPIN: SDVerdict; HostFPINWhy?: string; HostFPINLink?: string;
  Coverage: "protected" | "portguard" | "unprotected" | "unknown"; How: string; Shared?: boolean;
  /** Behind a UCS FI uplink: the vHBA SAN Analytics points at as the slow drainer, or why it is not known. */
  Drainer?: string;
};
export type SlowDrainRule = { Side: string; What: string; From: string; Verdict: string; Note: string; Link: string };
export type SlowDrainFabric = { Fabric: string; Switches: number; WithDIRL: number; WithFPIN: number; WithPortguard: number; NoRelease: number; NoCopy: number; Offenders: number; Unprotected: number };
export type SlowDrainResp = {
  Switches: SlowDrainSwitch[]; Offenders: SlowDrainOffender[]; Total: number; Coverage: Record<string, number>; Fabrics: SlowDrainFabric[] | null;
  Rules: SlowDrainRule[]; MinWindows: number; MinDays: number; TxWaitWarn: number; Errors: string[] | null; At: string;
};
export type OpticPort = {
  Switch: string; Fabric: string; Port: string; Kind: string; Attached: string; Host: string; State: "bad" | "weak" | "dropping" | "ok"; Text: string;
  RxDBm: number; TxDBm: number; RxNormal: number; RxDrop: number; RxMargin: number; RxWarnLo: number; RxAlarmLo: number; TxWarnLo: number; TxAlarmLo: number;
  TempC: number; CRC24h: number;
  /** The array and its front-end port on an array link. */
  Array?: string; ArrayPort?: string;
};
export type OpticsResp = { Ports: OpticPort[]; Bad: number; Weak: number; Dropping: number; Total: number; DropDB: number; Errors: string[] | null; At: string };
/** Optics getting worse (/api/fabric/optics/forecast, docs/optics.md Forecast). Days: null = not within the horizon; 0 = already past. */
export type OpticTrend = {
  Switch: string; Fabric: string; Port: string; Kind: string; Attached: string; Host?: string; Array?: string; ArrayPort?: string;
  Metric: "rx" | "tx" | "temp"; Now: number; SlopePerDay: number; Change: number; Days: number; WarnAt: number; AlarmAt: number;
  DaysToWarn: number | null; DaysToAlarm: number | null; Points: number[] | null; CRC24h: number; Text: string;
};
export type PortErrTrend = {
  Switch: string; Fabric: string; Port: string; Kind: string; Attached: string; Host?: string; Array?: string; ArrayPort?: string;
  Counter: "crc" | "link_reset" | "timeout_discard"; ThisWeek: number; LastWeek: number; Growth: number; Daily: number[] | null; Text: string;
};
export type OpticsForecastResp = {
  Optics: OpticTrend[]; Errors: PortErrTrend[]; Fitted: number; Notes: string[] | null; At: string;
  /** Why there are no rows yet (too little history to fit); HistoryDays: the longest history found. */
  Note?: string; ErrorsNote?: string; HistoryDays: number;
  Settings: { days: number; min_days: number; min_drop_db: number; horizon_days: number; error_growth: number; min_errors: number };
};

// Replication health (/api/replication): SRDF, SnapMirror and snapshot sprawl, problems first.
export type ReplItem = {
  /** The object's own page when the topology holds it (storage group, NetApp volume); none for a Harvest-only DR volume. */
  Href?: string;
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
export type SwitchHealth = { Switch: string; Fabric: string; State: "pass" | "warn" | "fail" | "unknown"; ReadAt: string; Checks: HealthCheck[]; Why?: string };
export type SwitchHealthResp = { Switches: SwitchHealth[]; Fail: number; Warn: number; Pass: number; Unread: number; FailChecks: number; WarnChecks: number; Errors: string[] | null; At: string };

// Port traffic history (/api/fabric/port-history): [unix seconds, value] per line.
// Rx/Tx bytes/s (average of the step), Util % of line rate, TxWait % of the step, CRC errors in the step.
export type PortHistory = {
  Switch: string; Port: string; Fabric: string; Speed: string; Range: "24h" | "7d" | "30d"; Start: number; End: number; Step: number;
  Rx: [number, number][]; Tx: [number, number][]; Util: [number, number][]; TxWait: [number, number][]; CRC: [number, number][]; Errors?: string[] | null;
  // Counted in each step; left out when the port never counted any (DIRL: lowest rate % it allowed).
  Discards?: [number, number][]; LinkResets?: [number, number][]; FEC?: [number, number][]; DIRL?: [number, number][];
};
// Top ports (/api/fabric/top): busiest or most troubled ports, one window.
export type TopPort = {
  Switch: string; Fabric: string; Port: string; Speed: string; Kind: "host" | "storage" | "isl" | "other"; Link: "host" | "array" | "isl" | "fi" | "core" | "unused" | "other";
  Attached: string; Host: string; Hosts: number; FI: string; WWPN: string; Array?: string; ArrayPort?: string;
  RxAvg: number; RxPeak: number; TxAvg: number; TxPeak: number; Util: number; UtilPeak: number; TxWaitPct: number; CRC: number;
  /** The port-channel this port is a member of (its Link, FI and hosts are the channel's). */
  Member?: string;
};
export type TopPortsResp = { PortsRead?: number;
  /** The fabric pages' one port universe (physical switch ports, as /fabric and Switch inventory) and the port-channel rows of Total (UX audit F136). */
  SwitchPorts?: number; Channels?: number;
  Ports: TopPort[]; Total: number; Kinds: Record<string, number>; By: "load" | "errors" | "txwait"; Kind: string; Window: "1h" | "24h"; Fabric: string;
  UtilWarn: number; UtilBad: number; TxWait: boolean; Errors: string[] | null; At: string;
};
// Ports off their hour-of-week normal (/api/fabric/port-normals; docs/port-normals.md).
export type PortOff = {
  Kind: "switch" | "powermax" | "netapp"; Switch?: string; Fabric?: string; Port?: string; Array?: string; ArrayPort?: string;
  Link?: string; Attached: string; Host?: string; Hosts?: number; Metric: string; What: string; Unit: string; Dir: "high" | "low";
  Now: number; Normal: number; Spread: number; Ratio: number; Score: number; Seasons: number; Also?: string[] | null; Text: string;
};
export type PortOffResp = {
  Rows: PortOff[]; Total: number; Off: number; Judged: number; Learning: number; Hour: string; Kinds: Record<string, number>;
  Unread?: string[] | null; Errors?: string[] | null; Anchor: string; At: string;
};
// Zones browser and end devices (/api/fabric/zones, /api/fabric/devices; docs/fabric-pages.md). Read-only.
export type ZoneFlag = "member_offline" | "no_target" | "no_initiator" | "single_member" | "multi_initiator" | "unresolved" | "no_role" | "wrong_role" | "roles_ignored";
export type ZoneRow = { Fabric: string; Site: string; VSAN: number; Zoneset: string; Name: string; Members: number; Initiators: number; Targets: number; LoggedIn: number; Unresolved: number; Flags: ZoneFlag[];
  /** Smart zoning on the zone's VSAN: "on", "off", "" not read. FCAliases: fcalias names its members were given by. */
  Smart: "on" | "off" | ""; FCAliases: string[] | null; WithRole: number; NoRole: number; WrongRole: number };
export type Zoneset = { Fabric: string; Site: string; VSAN: number; Name: string; Zones: number; Read: string };
export type ZonesSummary = { Zones: number; Flags: Record<string, number>; Fabrics: Record<string, number>; VSANs: Record<string, number>; Zonesets: Zoneset[]; RefsKnown: boolean };
export type ZonesResp = { Rows: ZoneRow[]; Total: number; Summary: ZonesSummary };
/** What a WWPN is: ESXi host HBA, UCS vHBA, PowerMax or NetApp port, FI uplink, or unknown. */
export type DevWho = { Kind: "host" | "storage" | "fi" | "unknown"; Initiator: boolean; VC?: string; Host?: string; HBA?: string; Server?: string; Platform?: string; Array?: string; ArrayPort?: string; FI?: string; FIPort?: string; Text: string };
export type DevLogin = { Switch: string; Fabric: string; Site: string; Port: string; VSAN: number; FCID: string; Speed: string };
export type ZoneMember = DevWho & { Role: "" | "init" | "target" | "both"; FCAlias: string; Given: "pwwn" | "fwwn" | "fcid" | "interface" | "device-alias"; GivenAs: string; Alias: string; WWPN: string; Logins: DevLogin[] | null; Zones: number };
export type SharedZone = { Fabric: string; Site: string; VSAN: number; Name: string; Shared: number; Members: number };
export type ZoneDetail = ZoneRow & { List: ZoneMember[]; Shared: SharedZone[]; SharedTotal: number; RefsKnown: boolean };
export type EndDevice = DevLogin & DevWho & { WWPN: string; Alias: string; FCAlias: string; Zones: number };
export type DevicesSummary = { Devices: number; Kinds: Record<string, number>; Fabrics: Record<string, number>; NotZoned: number; /** FI uplinks in no zone (normal), apart from NotZoned. */ NotZonedFI?: number; Switches: string[] };
export type DevicesResp = { Rows: EndDevice[]; Total: number; Summary: DevicesSummary };
// Fabric map, switch hardware and inventory (/api/fabric/map, /api/fabric/{switch}/hardware, /api/fabric/inventory; docs/fabric-map.md).
export type MapSwitch = {
  Name: string; Fabric: string; Site: string; Hostname: string; MgmtIP: string; Version: string; Model: string; Serial: string; Desc: string;
  Ports: number; PortsUp: number; Logins: number; Hosts: number; Storage: number; FIs: number; ISLsRead: boolean; HWRead: boolean;
  FanBad: number; PowerBad: number; TempHot: number; LicenceSoon: string;
};
export type MapLink = {
  A: string; APort: string; B: string; BPort: string; Speed: string; State: string; BState: string; Members: number; MembersUp: number; VSAN: number; OneSided: boolean;
  ASite: string; BSite: string; Fabric: string; RxBps: number; TxBps: number; Util: number; UtilPeak: number; CRC: number; TxWaitPct: number;
  Level: "ok" | "warn" | "bad" | "down"; Why: string;
};
export type MapISL = { Switch: string; Port: string; State: string; Speed: string; PeerName: string; PeerIP: string; PeerPort: string; PeerDomain: number; Why: string };
/** One UCS FI's uplinks landing on one MDS port (its F port-channel), with that port's load (a port-channel's: its links' sum). */
export type MapFILink = {
  FI: string; Site: string; Fabric: string; Switch: string; Port: string; Speed: string; Links: number; LinksUp: number;
  RxBps: number; TxBps: number; Util: number; UtilPeak: number; CRC: number; TxWaitPct: number; Level: "ok" | "warn" | "bad" | "down"; Why: string;
};
export type FabricMapResp = { Known: boolean; Switches: MapSwitch[]; Links: MapLink[]; Unmatched: MapISL[]; FILinks?: MapFILink[] | null; Metrics: boolean; UtilWarn: number; UtilBad: number; Errors?: string[] | null; At: string };
export type HWItem = { name: string; desc?: string; pid?: string; serial?: string };
export type EnvItem = { name: string; model?: string; status: string; ok: boolean };
export type HWTemp = { module?: string; sensor: string; celsius: number; major?: number; minor?: number; status?: string };
export type HWLicence = { feature: string; installed: boolean; count?: number; status?: string; expiry?: string };
export type HWVsan = { id: number; name?: string; state?: string; oper?: string; interop?: string; lb?: string };
export type Hardware = { at: string; items?: HWItem[]; fans?: EnvItem[]; power?: EnvItem[]; temps?: HWTemp[]; licenses?: HWLicence[]; vsans?: HWVsan[]; refused?: string[] };
export type LicenceRow = HWLicence & { Switch: string; DaysLeft: number; Ends: boolean };
export type PortUsage = { Total: number; Up: number; Free: number; ISL: number; Licensed: number; BySpeed: Record<string, number> | null };
export type HardwareResp = MapSwitch & { HW: Hardware | null; Licences: LicenceRow[] | null; Ports: PortUsage };
export type InventoryRow = MapSwitch & { Ports: PortUsage; Modules: number; Faults: string[] | null; LicenceEnd: LicenceRow | null };
export type InventoryResp = { Rows: InventoryRow[]; Licences: LicenceRow[]; Models: Record<string, number>; Releases: Record<string, number>; Ports: PortUsage; HWRead: number };
/** Two-failure sweep (/api/impact/pairs, docs/failure-pairs.md). Kind and Value as Impact takes them; hba with Value "" is "any one HBA of the host". */
export type PairElem = { Kind: string; Value: string; Label: string; Array?: string };
export type PairVM = { VC: string; Name: string; Host: string; Cluster: string };
export type FailurePair = { A: PairElem; B: PairElem; Site?: string; VMs: number; Hosts: number; PVs: number; Clusters: number;
  SampleVMs: PairVM[] | null; SampleHosts: string[] | null; TopClusters: { VC: string; Cluster: string; VMs: number }[] | null; Note?: string };
export type ClusterRisk = { VC: string; Cluster: string; Site?: string; Hosts: number; VMs: number; OneAwayHosts: number; OneAwayVMs: number; Singles?: PairElem[] | null;
  /** Per entry of Singles: the cluster's VMs it alone cuts off. */
  SingleVMs?: number[] | null;
  TwoAwayHosts: number; TwoAwayVMs: number; Pairs: number; WorstPair?: PairElem[] | null; WorstPairVMs: number };
export type PairsResp = { Rows: FailurePair[]; Total: number; Offset: number; Limit: number; Clusters: ClusterRisk[]; ClustersTotal: number; ClusterOffset: number; ClusterLimit: number;
  OneAwayHosts: number; TwoAwayHosts: number; Devices: number; Families: number; NotJudged: number; Millis: number; Notes: string[] | null; Kinds: string[]; Site: string };
/** GET /api/fabric/portmonitor: the MDS port-monitor policy audit (docs/port-monitor.md). fix: config lines, text only. */
export type PMonFinding = { switch: string; fabric: string; severity: "crit" | "warn" | "info"; kind: string; type?: string; policy?: string; counter?: string; text: string; fix: string[] };
export type PMonRefValue = { poll: number; mode: string; rising: number; rising_event: number; falling: number; falling_event: number; off: boolean };
export type PMonSwitchRow = { switch: string; fabric: string; release: string; twin: string; edge: string; core: string; enabled: boolean;
  slowport: Record<string, number>; fpm: boolean; crit: number; warn: number; info: number; top: string[] };
export type PMonResp = { available: boolean; note: string; source: string; source_url: string; overrides: number; slowport_ms: number;
  reference: { counter: string; edge: PMonRefValue; core: PMonRefValue }[]; switches: PMonSwitchRow[]; findings: PMonFinding[];
  counts: Record<string, number>; total: number };

/**
 * A congested port's cause in one or two words, the same everywhere (congestion, fabric, host and VM pages):
 * the API's congestion rule (txWaitCause) decides slow drain vs busy link, waiting on a link over the busy
 * threshold being a busy link.
 */
export const congestionCauseText: Record<string, string> = {
  "slow-drain": "Slow drain", "over-utilization": "Busy link", victim: "Held back", "isl-tx": "Far end congested", "isl-rx": "Holding credits",
  "timeout-drops": "Frames dropped",
};

/** The same rule from a port's own numbers (TxWait %, busy 0..1): waiting on a link at or over utilWarn is a busy link. */
export function txWaitCauseText(util: number | null | undefined, utilWarn = 0.7): string {
  return util != null && util >= utilWarn ? "busy link" : "slow drain";
}
