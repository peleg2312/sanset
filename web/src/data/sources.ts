// Sources and freshness.
// Part of the API types by area (docs/dev-areas.md); import from "../api", which re-exports every part.
import { type DriftItem } from "./changes";

export type SourceStatus = {
  Name: string; Type: string; URL: string; Interval: string; Status: string; Why: string; LastSuccess: number | null;
  Duration: number | null; Objects: number | null; Calls: number | null; LagSeconds: number | null; Progress: number | null; FailuresHour: number | null; Version: string;
  MaxSessions: number; MaxCallsPerSecond: number; CallsPerMinute: number | null; BusyHour: number | null;
  CertExpiry?: number; Drift?: DriftItem[];
  /** Plain state (docs/diagnostics.md): working, half working, late, failing, not polled yet, paused. */
  State?: string;
  /** Why the last cycle failed: kind (httpx.Explain), plain reason, the source's own hint, when (unix s). */
  ProblemKind?: string; Reason?: string; Hint?: string; ProblemAt?: number;
  /** Disabled in the config or Settings: not polled (Status "paused"). */
  Paused?: boolean;
  /** The collector's own words for what failed or is missing (sanset_source_problem_info); also in Why. */
  Problem?: string;
  /** Why the newest cycle failed or partly failed, in words (newer than the last success); empty when Problem says it. */
  LastError?: string; LastErrorAt?: number;
  /** Data problems of the last hour by kind (answer repaired, last good kept ...). */
  Problems?: Record<string, number>;
  /** The circuit breaker stopped polling this source until CircuitUntil (unix s); its numbers stay at the last failure meanwhile. */
  CircuitOpen?: boolean; CircuitUntil?: number;
};
export type Sources = { Sources: SourceStatus[]; Metrics: boolean; Error: string; WriteProblem?: string;
  /** Set when the metrics store is unreadable and the rows come from the collector's memory. */
  Fallback?: string };
/** How old each source's newest numbers are (/api/freshness, docs/freshness.md). */
export type SourceAge = {
  Type: string; Name: string; Label: string; LastSuccess: number | null; AgeSeconds: number | null; LimitSeconds: number;
  Stale: boolean; Covers: string[] | null; Note: string;
  /** Aria only: vCenters whose own numbers are old while this Aria answers (vCenter -> age in seconds). */
  LateVCs?: Record<string, number>;
};
export type Freshness = { Now: number; StaleCount: number; Sources: SourceAge[]; Arrays: Record<string, string>; PowerFlex: Record<string, string>; Aria?: Record<string, string>; Error: string };
