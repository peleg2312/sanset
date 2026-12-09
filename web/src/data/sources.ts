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
  Problem?: string; Reason?: string; Hint?: string; ProblemAt?: number;
  /** Disabled in the config or Settings: not polled (Status "paused"). */
  Paused?: boolean;
};
export type Sources = { Sources: SourceStatus[]; Metrics: boolean; Error: string; WriteProblem?: string };
/** How old each source's newest numbers are (/api/freshness, docs/freshness.md). */
export type SourceAge = {
  Type: string; Name: string; Label: string; LastSuccess: number | null; AgeSeconds: number | null; LimitSeconds: number;
  Stale: boolean; Covers: string[] | null; Note: string;
  /** Aria only: vCenters whose own numbers are old while this Aria answers (vCenter -> age in seconds). */
  LateVCs?: Record<string, number>;
};
export type Freshness = { Now: number; StaleCount: number; Sources: SourceAge[]; Arrays: Record<string, string>; PowerFlex: Record<string, string>; Aria?: Record<string, string>; Error: string };
