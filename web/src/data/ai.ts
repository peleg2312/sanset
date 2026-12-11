// Ask SANset (the assistant) and the team brain.
// Part of the API types by area (docs/dev-areas.md); import from "../api", which re-exports every part.

// The assistant (internal/api/ai.go). By is the model's name, or "sanset"
// when the answer was written without a model.
export type AIStatus = { Model: string; Examples: string[]; Brain?: AIBrain };
// The team brain Ask SANset uses (internal/api/ai.go); absent when there is none.
export type AIBrain = { Name: string; Project: string; Commit: string; Skills: number; Notes: number; Servers: string[] | null };
export type AskStep = { Tool: string; Args: Record<string, unknown> | null; Ms: number; Error: boolean };
export type AskTable = { List: "vms" | "luns" | "pvs" | "reclaim"; Title: string; Params: Record<string, string>; API: string; Open: string; Total: number };
export type ChartSeries = { Labels: Record<string, string>; Points: [number, number][]; Max: number; Last: number };
export type AskChart = { Title: string; Query: string; Unit: string; Start: number; End: number; Step: number; Series: ChartSeries[]; Total: number };
export type AskAnswer = { Answer: string; Steps: AskStep[]; By: string; Recipe?: string; Note?: string; Table?: AskTable; Chart?: AskChart; Guard?: AIGuard; Investigation?: string };

export type AlertDraft = { Name: string; Query: string; Op: ">" | "<"; Value: number; For: string; Severity: string; Summary: string; Unit?: string; From?: string };
export type Firing = { Labels: Record<string, string>; Start: number; End: number; Peak: number; Link?: string;
  /** It started at a definition change at an upgrade: listed, not counted (docs/definition-changes.md). */
  DefChange?: string };
export type Backtest = { Expr: string; For: string; Days: number; Step: string; Fired: number; Series: number; PerDay: number; Verdict: "never" | "quiet" | "ok" | "noisy"; Firings: Firing[]; Truncate?: boolean;
  /** Firings that started at a definition change (not in Fired). */
  DefChanged?: number };
export type DraftAnswer = { Draft: AlertDraft; By: string; Note?: string; Backtest?: Backtest; Prom: string; Grafana: string; Guard?: AIGuard };
export type AlertTemplate = { Key: string; Label: string; Op: ">" | "<"; Unit: string; Value: number; Labels: string[] };
export type AlertsInfo = { Model: string; Templates: AlertTemplate[]; Examples: string[] };
export type NoiseRule = { Name: string; Group: string; Severity: string; Expr: string; For: string; Fired: number; Series: number; PerDay: number; Verdict: string; Error?: string };
export type NoiseState = { Running: boolean; Done: number; Total: number; At?: string; Days: number; Rules: NoiseRule[] };
// Rule tuner (/api/tuner, docs/rule-tuner.md): threshold proposals from the team's verdicts, backtested.
export type TunerStats = { Value: number; Fires: number; Objects: number; Noise: number; Real: number; Unknown: number; Cases: number };
export type TunerCandidate = TunerStats & { KeepsAll: boolean };
export type TunerCase = { ID: string; Why: string; Peak: number; Caught: boolean };
export type TunerFiring = { Object: string; Start: number; End: number; Peak: number; Verdict: "noise" | "real" | ""; Why?: string; StillFires: boolean; Link?: string };
export type TunerDecision = { rule: string; from: number; value: number; action: "accepted" | "rejected"; by?: string; at?: string; note?: string };
export type TunerRule = { Rule: string; Label: string; Unit: string; What: string; Current: number;
  Status: "proposal" | "rejected" | "never" | "few-verdicts" | "no-confirmed" | "no-noise" | "no-change" | "error"; Why: string;
  Proposed?: number; Now: TunerStats; At?: TunerStats; Grid: TunerCandidate[]; Cases: TunerCase[]; Firings: TunerFiring[]; Decision?: TunerDecision; Error?: string };
export type TunerState = { Running: boolean; At?: string; Days: number; MinVerdicts: number; MinConfirmed: number; Disabled?: boolean;
  CanEdit: boolean; Why?: string; Note?: string; Rules: TunerRule[]; Decisions: TunerDecision[] };
export type ChatTurn = { Role: "user" | "assistant"; Text: string };
export type AIUnsupported = { Kind: "number" | "name" | "date"; Text: string; Sentence: string; Why: string };
/** internal/aiguard: numbers and names in a model's text that the data it got does not hold. */
export type AIGuard = { Checked: number; Unsupported: AIUnsupported[] | null };
export type AIRun = { ID: number; At: string; Feature: string; User: string; Model: string; Input: string; Output: string; Calls: number;
  TokensIn: number; TokensOut: number; Tools: string[]; Ms: number; Error?: string; Fallback: boolean; Guard?: AIGuard; Replay?: string };
export type AITotals = { Runs: number; Errors: number; Unsupported: number; TokensIn: number; TokensOut: number; AvgMs: number };
export type AIActivity = { On: boolean; Model: string; Off: boolean; Disabled: string[]; Features: { Key: string; Label: string }[];
  Runs: AIRun[]; Totals: Record<string, AITotals>; Replica: string };


// Investigations (/api/investigations, docs/investigations.md): one complaint, incident or object, its
// evidence, and the hypotheses tested against it.
export type InvState = "queued" | "running" | "done" | "failed";
export type InvStatus = "supported" | "ruled_out" | "unknown";
export type InvEvidence = { ID: string; Title: string; Tool?: string; Args?: Record<string, unknown>; Link?: string; Lines?: string[]; Text?: string; Error?: string; Ms?: number };
export type InvHypothesis = { ID: string; Parent?: string; Area: string; Title: string; Status: InvStatus; Why: string; Evidence: string[] | null; By: "rules" | "model" };
export type InvFlag = { Where?: string; Sentence: string; Numbers?: string[]; Names?: string[]; Refs?: string[] };
export type InvRequest = { Incident?: string; Text?: string; Kind?: string; Name?: string; VC?: string; From?: string; To?: string; By?: string };
export type Investigation = {
  ID: string; Request: InvRequest; Title: string; State: InvState; Created: string; Started?: string; Ended?: string; Progress?: string[];
  Window: { From: string; To: string; Focus?: string; Said?: string; Guessed?: boolean };
  Objects?: { Kind: string; Name: string; VC?: string; Ref?: string; Link?: string }[]; Incidents?: string[];
  LeadingCause?: string; Confidence?: "high" | "medium" | "low"; Summary?: string;
  Hypotheses: InvHypothesis[] | null; Evidence: InvEvidence[] | null; Unknowns?: string[]; NextSteps?: string[]; Flagged?: InvFlag[];
  Model?: string; ModelErr?: string; Calls?: number; Error?: string;
};
export type InvRow = {
  ID: string; Title: string; State: InvState; Created: string; Ended?: string; LeadingCause?: string; Confidence?: string; Model?: string;
  Incident?: string; By?: string; Supported: number; RuledOut: number; Flagged: number; EvidenceRows: number;
};
export type InvList = { Configured: boolean; Model: boolean; Rows: InvRow[]; Where?: string; DailyAt?: string };
