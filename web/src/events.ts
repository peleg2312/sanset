// Syslog events (internal/api/events.go, docs/events.md): GET /api/events and /api/events/patterns.
export type LogEvent = {
  Time: string; Src: string; Host: string; Kind: string; NAA?: string; Path?: string; HBA?: string; Port?: string; Datastore?: string; Code?: string; Line: string;
};
export type LogDeviceRow = {
  Host: string; /** "vc/name" of the host page, when the topology knows the host. */ HostRef?: string; NAA: string; HBA: string; Path: string; Datastore: string; Counts: Record<string, number>; Total: number; First: string; Last: string; Code: string; Sample: string;
};
export type LogPortRow = { Src: string; Switch: string; Port: string; Counts: Record<string, number>; Total: number; First: string; Last: string; Code: string; Sample: string };
export type LogKind = { Kind: string; Label: string; Src: string };
export type EventsResp = {
  Configured: boolean; Help?: string; Error?: string; Since: string; From: string; To: string; Lines: number; Truncated: boolean;
  Totals: Record<string, number>; Kinds: LogKind[]; Devices: LogDeviceRow[]; DevicesN: number; Ports: LogPortRow[]; PortsN: number; Recent: LogEvent[]; RecentN: number;
  /** FPIN notices the PowerMax arrays logged (Unisphere 10.5 REST), with or without syslog. */
  ArrayFPIN?: import("./data/fpin").FPINResp;
  ArrayAlerts?: import("./data/dell").PmaxAlertsResp;
};
export type LogPattern = { Src: string; Template: string; Kind: "new" | "spike"; Hits: number; PerDay: number; Ratio?: number; Samples: string[]; Label?: string; Why?: string };
export type PatternsResp = { Configured: boolean; Help?: string; Error?: string; From: string; To: string; BaselineDays: number; Patterns: LogPattern[]; Model?: string; Notes?: string[] };

export const srcLabel: Record<string, string> = { esxi: "ESXi", mds: "MDS", ucs: "UCS FI", powerflex: "PowerFlex", other: "Other" };

// Kinds that mean I/O stalls or a path is gone: shown red.
export const critKinds = new Set(["path-dead", "path-lost", "apd", "pdl", "lost-access", "credit-loss", "link-failure"]);

export function eventsQuery(p: Record<string, string | undefined>): string {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(p)) if (v) q.set(k, v);
  const s = q.toString();
  return s ? `/api/events?${s}` : "/api/events";
}
