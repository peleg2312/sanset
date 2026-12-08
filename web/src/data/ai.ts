// Ask SANset (the assistant) and the team brain.
// Part of the API types by area (docs/dev-areas.md); import from "../api", which re-exports every part.

// The assistant (internal/api/ai.go). By is the model's name, or "sanset"
// when the answer was written without a model.
export type AIStatus = { Model: string; Examples: string[]; Brain?: AIBrain };
// The team brain Ask SANset uses (internal/api/ai.go); absent when there is none.
export type AIBrain = { Name: string; Project: string; Commit: string; Skills: number; Notes: number; Servers: string[] | null };
export type AskStep = { Tool: string; Args: Record<string, unknown> | null; Ms: number; Error: boolean };
export type AskAnswer = { Answer: string; Steps: AskStep[]; By: string; Note?: string };
export type ChatTurn = { Role: "user" | "assistant"; Text: string };
