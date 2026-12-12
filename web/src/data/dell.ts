// PowerMax alerts, service levels, capacity in Dell terms and PowerFlex MDM/SDS/disk state (docs/powermax-alerts.md, docs/powermax-slo.md).
import { api, enc, qs } from "./client";

export type PmaxAlert = {
  ID: string; Instance: string; Array: string; Severity: string; State: string; Type: string;
  Object: string; ObjectType: string; Text: string; Created?: string; Level: "crit" | "warn" | "info";
};
/** Read: the alert list answered for every Unisphere server asked; Unread names the ones that did not. */
export type PmaxAlertsResp = { Items: PmaxAlert[]; Total: number; Read: boolean; Unread?: string[]; Open?: number; Note?: string };

export const pmaxAlertsQ = (array: string) => ({
  queryKey: ["pmax-alerts", array],
  queryFn: ({ signal }: { signal: AbortSignal }) => api<PmaxAlertsResp>(`/api/powermax/alerts${qs({ array, limit: 50 })}`, signal),
  staleTime: 60_000,
  retry: false,
});

export type SLORow = {
  Array: string; SG: string; Level: string; TargetMs?: number; LineMs?: number; NowMs?: number; IOPS?: number; Ratio?: number;
  Status: "over" | "within" | "no_target" | "no_level" | "no_latency"; Owner?: string; Link: string;
};
export type SLOResp = { Rows: SLORow[]; Total: number; Counts: Record<string, number>; Note?: string; Read: boolean };

export const sloQ = (p: { array?: string; status?: string; q?: string; sort: string; offset: number }) => ({
  queryKey: ["pmax-slo", p],
  queryFn: ({ signal }: { signal: AbortSignal }) =>
    api<SLOResp>(`/api/powermax/slo${qs({ array: p.array, status: p.status || undefined, q: p.q || undefined, sort: p.sort.replace(/^-/, "") || undefined, desc: p.sort.startsWith("-") ? 1 : undefined, offset: p.offset, limit: 50 })}`, signal),
  staleTime: 60_000,
  retry: false,
});

export type SLOShare = { Name: string; Level?: string; Pct: number; Groups: number };
export type SLOCompliance = { Days: number; From: string; To: string; Levels: SLOShare[]; Arrays: SLOShare[]; Owners: SLOShare[]; Worst: SLOShare[]; Errors?: string[]; Note?: string };

export const sloComplianceQ = (array: string) => ({
  queryKey: ["pmax-slo-comp", array],
  queryFn: ({ signal }: { signal: AbortSignal }) => api<SLOCompliance>(`/api/powermax/slo/compliance${qs({ array, days: 30 })}`, signal),
  staleTime: 600_000,
  retry: false,
});

/** Numbers are null when not read (never 0). */
export type DellPool = {
  Platform: string; Array: string; Pool: string;
  Usable: number | null; Used: number | null; Free: number | null; Raw?: number | null;
  Subscribed: number | null; Allocated: number | null; Thin?: number | null; Thick?: number | null;
  OvercommitPct: number | null; DRR: number | null; Efficiency: number | null; EffUsedPct: number | null;
  SnapUsed: number | null; SnapTotal: number | null;
};
export type DellCapResp = { Pools: DellPool[]; Totals: DellPool[]; Errors?: string[] };

export const dellCapQ = (array?: string) => ({
  queryKey: ["dell-cap", array ?? ""],
  queryFn: ({ signal }: { signal: AbortSignal }) => api<DellCapResp>(`/api/dell/capacity${qs({ array })}`, signal),
  staleTime: 300_000,
  retry: false,
});

export type PFMDM = { Source: string; System: string; State: string; Mode: string; Versions: string; ReadAt: string; GoodNodes?: number | null; GoodReplicas?: number | null };
export type PFSDSState = { Source: string; System: string; ID: string; Name: string; PD: string; FaultSet: string; State: string; Maintenance: string; Version: string };
export type PFDiskState = { Source: string; System: string; ID: string; Name: string; SDS: string; Pool: string; ErrorState: string; State: string };
export type PflexState = { MDM: PFMDM[] | null; SDS: PFSDSState[] | null; Disks: PFDiskState[] | null; Read: boolean };

export const pflexStateQ = (system: string) => ({
  queryKey: ["pflex-state", system],
  queryFn: ({ signal }: { signal: AbortSignal }) => api<PflexState>(`/api/powerflex/state?system=${enc(system)}`, signal),
  staleTime: 120_000,
  retry: false,
});
