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
export type AskAnswer = { Answer: string; Steps: AskStep[]; By: string; Recipe?: string; Note?: string; Table?: AskTable; Chart?: AskChart; Guard?: AIGuard };

export type AlertDraft = { Name: string; Query: string; Op: ">" | "<"; Value: number; For: string; Severity: string; Summary: string; Unit?: string; From?: string };
export type Firing = { Labels: Record<string, string>; Start: number; End: number; Peak: number; Link?: string };
export type Backtest = { Expr: string; For: string; Days: number; Step: string; Fired: number; Series: number; PerDay: number; Verdict: "never" | "quiet" | "ok" | "noisy"; Firings: Firing[]; Truncate?: boolean };
export type DraftAnswer = { Draft: AlertDraft; By: string; Note?: string; Backtest?: Backtest; Prom: string; Grafana: string; Guard?: AIGuard };
export type AlertTemplate = { Key: string; Label: string; Op: ">" | "<"; Unit: string; Value: number; Labels: string[] };
export type AlertsInfo = { Model: string; Templates: AlertTemplate[]; Examples: string[] };
export type NoiseRule = { Name: string; Group: string; Severity: string; Expr: string; For: string; Fired: number; Series: number; PerDay: number; Verdict: string; Error?: string };
export type NoiseState = { Running: boolean; Done: number; Total: number; At?: string; Days: number; Rules: NoiseRule[] };
export type ChatTurn = { Role: "user" | "assistant"; Text: string };
export type AIUnsupported = { Kind: "number" | "name" | "date"; Text: string; Sentence: string; Why: string };
/** internal/aiguard: numbers and names in a model's text that the data it got does not hold. */
export type AIGuard = { Checked: number; Unsupported: AIUnsupported[] | null };
export type AIRun = { ID: number; At: string; Feature: string; User: string; Model: string; Input: string; Output: string; Calls: number;
  TokensIn: number; TokensOut: number; Tools: string[]; Ms: number; Error?: string; Fallback: boolean; Guard?: AIGuard; Replay?: string };
export type AITotals = { Runs: number; Errors: number; Unsupported: number; TokensIn: number; TokensOut: number; AvgMs: number };
export type AIActivity = { On: boolean; Model: string; Off: boolean; Disabled: string[]; Features: { Key: string; Label: string }[];
  Runs: AIRun[]; Totals: Record<string, AITotals>; Replica: string };

