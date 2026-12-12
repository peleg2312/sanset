// Checks, change history and the change plan check.
// Part of the API types by area (docs/dev-areas.md); import from "../api", which re-exports every part.
import { ApiError, enc, refLink } from "./client";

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
/** Where the triage state is kept and how full (GET /api/triage/store, docs/triage.md). */
export type TeamUsage = {
  where: string; ready: boolean; marks: number; windows: number; audit: number; gone: number;
  bytes: number; max_bytes: number; fullest_pct: number; keep_days: number; idle_days: number;
  compacted?: string; error?: string; shards: { shard: number; marks: number; bytes: number }[];
  moved?: { at: string; from: string; marks: number; windows: number; cleared?: string };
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
export type ExpiryItem = { Kind: string; Name: string; Source?: string; Note?: string; Ends: string; DaysLeft: number; Level: "crit" | "warn" | "note" | "ok"; Manual?: boolean; Own?: boolean };
export type Expiries = { Items: ExpiryItem[]; Crit: number; Warn: number; Note: number; NoteDays: number; WarnDays: number; CritDays: number; Error?: string };
export type Expiry = { name: string; kind?: string; ends: string; note?: string };
/** A change in a source's answers (docs/drift.md). */
export type DriftItem = {
  Source: string; Instance: string; Version: string; Call: string; Field: string; Change: "missing" | "type" | "new"; Used: boolean;
  Detail?: string; Since: string; Severity: "crit" | "warn" | "info"; Text: string;
};
/** Storage with no copy (/api/protection, docs/protection.md). */
export type ProtGap = { Platform: string; System: string; Object: string; Bytes: number; Devices?: number; Backing?: string; /** OpenShift PVs on this group or volume (counted with it). */ PVs?: number; Claims?: string; Owner: string; OwnerBy: string; Why: string };
export type ProtResp = {
  Items: ProtGap[]; Total: number; Owners: { Owner: string; Gaps: number; Bytes: number }[];
  Counts: Record<string, { Checked: number; Gaps: number; Bytes: number }>; NotChecked: string[] | null; Errors?: string[]; At: string;
};
export type CheckIgnore = { check: string; object: string; reason: string; by?: string; at?: string };
export type Finding = { Check: string; Object: string; Detail: string; FirstSeen: string; Refs: string[] | null; Ignored?: CheckIgnore; Key?: string; Triage?: TriageState };
/** One recorded change: it happened between Since and At (two topology builds). */
export type Change = { ID: number; At: string; Since: string; Kind: string; Action: string; Object: string; Detail: string; Refs: string[] | null;
  /** Refs (LUNs) no longer in the map: named without a link, never a "not found" page. */
  Gone?: string[] };
export type ChangePage = { Rows: Change[] | null; Total: number; Kinds: Record<string, number>; From: string };
export const changeKinds: [string, string][] = [
  ["login", "Logins"], ["port", "Ports"], ["zone", "Zoning"], ["masking", "Masking"], ["sg", "Storage groups"], ["device", "Devices"],
  ["rdm", "RDMs"], ["datastore", "Datastores"], ["vm", "VMs"], ["host", "Hosts"], ["powerflex", "PowerFlex"], ["openshift", "OpenShift"],
  ["ucs", "UCS"], ["ems", "ONTAP events"], ["vcevent", "vCenter events"], ["version", "Versions"], ["config", "Switch config"], ["problem", "Problems"], ["source", "Sources"],
  ["portchannel", "Port-channels"],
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
    case "port": {
      const [sw, ...p] = key.split("/"); // "mds-a01/fc1/3": open the switch at that port
      return `/fabric/${enc(sw)}${p.length ? `?port=${enc(p.join("/"))}` : ""}`;
    }
    case "ocp":
      return `/ocp?cluster=${enc(key)}`;
    case "rollout":
      return `/rollouts?id=${enc(key)}`;
  }
  return "";
}
export type PlanTarget = { Kind: string; Value: string };
export type PlanVM = { VC: string; Name: string; Host: string; Cluster: string; Devices: number };
export type PlanLUN = { NAA: string; Verdict: string; Reason: string };
export type PlanCheck = {
  N: number; Text: string; Action: string; Targets: PlanTarget[] | null; Unknown?: string[];
  Verdict: "safe" | "check" | "stop" | "unknown"; PFVerdict?: string; Finding: string; VMs?: PlanVM[]; VMsTotal?: number; OnePath?: number; LUNs?: PlanLUN[];
  /** Data centers the step touches (docs/sites.md). */
  Sites?: string[];
};
export type PlanGap = { Kind: string; Severity: "stop" | "check"; Steps?: number[]; Text: string };
export type QuietWindow = { Start: string; End: string; Label: string; LoadPct: number };
export type QuietResp = { Windows: QuietWindow[] | null; Objects: string[] | null; Basis: string; Note?: string };
export type PlanResp = { Steps: PlanCheck[] | null; Together?: PlanCheck; Summary: string[]; ParsedBy: string; Gaps: PlanGap[] | null; Quiet?: QuietResp; Note?: string; Ms: number; Sites?: string[] };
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
  Scope?: WIScope; DSClusters?: WIDSChoice[];
};
export type WIOption = { Kind: string; System: string; Name: string; Extra?: string };

export type WhatIfExample = { Title: string; Req: WhatIfReq };

/** What if placement inside one vCenter (docs/whatif.md, docs/sites.md). */
export type WIScope = { VCenters: string[]; Site?: string; Left?: number };
/** A datastore cluster the compute cluster's hosts mount, ranked by the storage under it. */
export type WIDSChoice = {
  VC: string; Name: string; Datastores: number; Mounted: number; SizeBytes: number; VMs: number;
  Systems: string[]; Site?: string; Rank?: number; Headroom?: number; State: string; Why: string;
};

/** "Definition changed" markers at source upgrades (/api/defchanges, docs/definition-changes.md). */
export type DefKnown = { vendor: string; version: string; scope?: string; family: string; metric: string; note: string; link?: string };
export type DefDriver = { Name: string; Before: number; After: number; Steady: boolean };
export type DefMarker = {
  ID: string; Platform: string; Component: string; System: string; Family: "latency" | "capacity" | "workload"; Metric: string; Unit: string;
  /** The ONTAP node or ESXi host (scope object); the mixed-version window and the span left out of the step test. */
  Object?: string; Group?: string; Scope: "object" | "system"; Start: string; MixedFrom: string; MixedTo?: string;
  QuietFrom?: string; QuietTo?: string; CountersReset?: boolean; Covers?: string[];
  From: string; To: string; At: string; Status: "marked" | "expected" | "real" | "waiting";
  Before?: number; After?: number; ChangePct?: number; Drivers: DefDriver[] | null; Known?: DefKnown; Why: string; Text: string;
  Dismissed?: boolean; DismissedBy?: string; DismissedAt?: string; Note?: string;
};
export type DefUpgrade = {
  Platform: string; System: string; Object?: string; Group?: string; Scope: "object" | "system"; From: string; To: string; At: string;
  Start: string; MixedFrom: string; MixedTo?: string; Members?: string[]; Covers?: string[];
};
/** An ONTAP node taken over; Upgrade false: a failure or a halt (version unchanged), a real event. */
export type DefTakeover = {
  Platform: string; System: string; Object: string; Partner?: string; From: string; To: string; Active?: boolean;
  Version: string; VersionAfter: string; Upgrade: boolean; Text: string;
};
export type DefChangesResp = {
  Markers: DefMarker[]; Upgrades: DefUpgrade[]; Takeovers?: DefTakeover[]; Known: DefKnown[]; Counts: Record<string, number>; Active: number; Window: string;
  From: string; At: string; Disabled?: boolean; Errors?: string[]; CanEdit: boolean; Why?: string;
};
