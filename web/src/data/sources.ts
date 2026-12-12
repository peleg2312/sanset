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
  /** Disabled in the config or Settings: not polled (Status "paused"). */
  Paused?: boolean;
  /** Why it is not working: the last cycle error in plain words, its raw text, failed | partial | config, when (unix s), what to check. */
  Error?: string; ErrorDetail?: string; ErrorKind?: string; ErrorAt?: number; Hint?: string;
  /** Paused by its breaker until (unix s); a cycle running since (unix s) for longer than its interval. */
  PausedUntil?: number; RunningSince?: number;
  /** Data problems counted in the last hour, by kind; objects whose last good inventory is kept. */
  Problems?: { Kind: string; Count: number }[]; Kept?: string[];
  /** 5-minute buckets the gap checker found short of samples (no-gap rule 5). */
  GapBuckets?: number;
};
export type Sources = { Sources: SourceStatus[]; Metrics: boolean; Error: string; WriteProblem?: string;
  /** Set when the metrics store is unreadable and the rows come from the collector's memory. */
  Fallback?: string };
/** How old each source's newest numbers are (/api/freshness, docs/freshness.md). */
export type SourceAge = {
  Type: string; Name: string; Label: string; LastSuccess: number | null; AgeSeconds: number | null; LimitSeconds: number;
  Stale: boolean; Covers: string[] | null; Note: string; Reason?: string; Failing?: boolean;
  /** Aria only: vCenters whose own numbers are old while this Aria answers (vCenter -> age in seconds). */
  LateVCs?: Record<string, number>;
  /** Aria only: vCenters it reports whose VM numbers come from a vcenter source now (not in Covers). */
  ByVCenter?: string[];
};
export type Freshness = {
  Now: number; StaleCount: number; Sources: SourceAge[]; Arrays: Record<string, string>; PowerFlex: Record<string, string>; Aria?: Record<string, string>; Error: string;
  /** PowerMax arrays whose numbers come from their own stream, fresh (array -> seconds since the last push): never stale because their Unisphere is late. */
  Streams?: Record<string, number>;
  /** vCenter -> the vcenter source that feeds its VM numbers now (such a vCenter is not in Aria). */
  VCenter?: Record<string, string>;
};
/** One expected field of a source (docs/field-checks.md). Status: found | empty | missing | not checked. */
export type FieldCheck = { Field: string; Call?: string; Doc?: string; Status: string; Used?: string; Alt?: boolean; Pages?: string[]; Main?: string[] };
/** The field check of one source instance (/api/sources/fields). */
export type SourceFields = {
  Source: string; Instance: string; Found: number; Empty: number; Missing: number; Not: number; Alternatives: number;
  MissingFields?: FieldCheck[]; AltFields?: FieldCheck[]; Affected?: string[]; Fields?: FieldCheck[]; Line: string;
};
export type FieldsSet = { Sources: SourceFields[]; Errors?: string[] };
/** PowerMax 10.5 telemetry intake per array (/api/powermax/telemetry, docs/powermax-telemetry.md). */
export type TelemetryRow = {
  Instance: string; Array: string;
  /** The setting: poll, telemetry or auto; Override: the array has its own. */
  Mode: string; Override: boolean;
  /** How the last cycle read it: telemetry, poll, fallback, waiting; "" = not read yet. */
  Via: string; Age?: number; Ucode?: string; Note?: string; Unmapped?: string[];
};
export type TelemetryState = { Receiver?: boolean; Listen?: string; Counts: Record<string, number>; Rows: TelemetryRow[]; Help: string; Error?: string;
  /** Telemetry not in use (every array set to poll, no receiver): the table is hidden. */
  Off?: boolean };
