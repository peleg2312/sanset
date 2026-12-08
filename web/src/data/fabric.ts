// Fabric: switches, FIs, impact, congestion, optics, replication, switch health.
// Part of the API types by area (docs/dev-areas.md); import from "../api", which re-exports every part.

export type Switch = { Name: string; Fabric: string; Collected: string; ZonesRead: boolean; Ports: number; PortsUp: number; Logins: number; HostHBAs: number };
/** Array/ArrayPort: PowerMax serial and "FA-1D:4", or NetApp cluster and "svm/lif". FI: "domain/A" when the login is a UCS FI NPV uplink; ViaFI when it is a vHBA behind one. */
export type PortLogin = { WWPN: string; VC: string; Host: string; Zones: number; Array?: string; ArrayPort?: string; FI?: string; ViaFI?: string };
export type SwitchPort = { Port: string; State: string; Mode: string; Speed: string; VSAN: number; Logins: PortLogin[] | null };
export type FI = { Domain: string; Side: string; VHBAs: number; Uplinks: number; UplinksUp: number; ESXiHBAs: number };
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

// Port traffic history (/api/fabric/port-history): [unix seconds, value] per line.
// Rx/Tx bytes/s (average of the step), Util % of line rate, TxWait % of the step, CRC errors in the step.
export type PortHistory = {
  Switch: string; Port: string; Fabric: string; Speed: string; Range: "24h" | "7d" | "30d"; Start: number; End: number; Step: number;
  Rx: [number, number][]; Tx: [number, number][]; Util: [number, number][]; TxWait: [number, number][]; CRC: [number, number][]; Errors?: string[] | null;
};
// Top ports (/api/fabric/top): busiest or most troubled ports, one window.
export type TopPort = {
  Switch: string; Fabric: string; Port: string; Speed: string; Kind: "host" | "storage" | "isl" | "other"; Link: "host" | "array" | "isl" | "fi" | "other";
  Attached: string; Host: string; Hosts: number; FI: string; WWPN: string; Array?: string; ArrayPort?: string;
  RxAvg: number; RxPeak: number; TxAvg: number; TxPeak: number; Util: number; UtilPeak: number; TxWaitPct: number; CRC: number;
};
export type TopPortsResp = {
  Ports: TopPort[]; Total: number; Kinds: Record<string, number>; By: "load" | "errors" | "txwait"; Kind: string; Window: "1h" | "24h"; Fabric: string;
  UtilWarn: number; UtilBad: number; TxWait: boolean; Errors: string[] | null; At: string;
};
// Zones browser and end devices (/api/fabric/zones, /api/fabric/devices; docs/fabric-pages.md). Read-only.
export type ZoneFlag = "member_offline" | "no_target" | "no_initiator" | "single_member" | "multi_initiator" | "unresolved";
export type ZoneRow = { Fabric: string; Site: string; VSAN: number; Zoneset: string; Name: string; Members: number; Initiators: number; Targets: number; LoggedIn: number; Unresolved: number; Flags: ZoneFlag[] };
export type Zoneset = { Fabric: string; Site: string; VSAN: number; Name: string; Zones: number; Read: string };
export type ZonesSummary = { Zones: number; Flags: Record<string, number>; Fabrics: Record<string, number>; VSANs: Record<string, number>; Zonesets: Zoneset[]; RefsKnown: boolean };
export type ZonesResp = { Rows: ZoneRow[]; Total: number; Summary: ZonesSummary };
/** What a WWPN is: ESXi host HBA, UCS vHBA, PowerMax or NetApp port, FI uplink, or unknown. */
export type DevWho = { Kind: "host" | "storage" | "fi" | "unknown"; Initiator: boolean; VC?: string; Host?: string; HBA?: string; Server?: string; Platform?: string; Array?: string; ArrayPort?: string; FI?: string; FIPort?: string; Text: string };
export type DevLogin = { Switch: string; Fabric: string; Site: string; Port: string; VSAN: number; FCID: string; Speed: string };
export type ZoneMember = DevWho & { Given: "pwwn" | "fwwn" | "fcid" | "interface" | "device-alias"; GivenAs: string; Alias: string; WWPN: string; Logins: DevLogin[] | null; Zones: number };
export type SharedZone = { Fabric: string; Site: string; VSAN: number; Name: string; Shared: number; Members: number };
export type ZoneDetail = ZoneRow & { List: ZoneMember[]; Shared: SharedZone[]; SharedTotal: number; RefsKnown: boolean };
export type EndDevice = DevLogin & DevWho & { WWPN: string; Alias: string; Zones: number };
export type DevicesSummary = { Devices: number; Kinds: Record<string, number>; Fabrics: Record<string, number>; NotZoned: number; Switches: string[] };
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
export type FabricMapResp = { Known: boolean; Switches: MapSwitch[]; Links: MapLink[]; Unmatched: MapISL[]; Metrics: boolean; UtilWarn: number; UtilBad: number; Errors?: string[] | null; At: string };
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
