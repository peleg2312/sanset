// Health scores and problems.
// Part of the API types by area (docs/dev-areas.md); import from "../api", which re-exports every part.
import { enc } from "./client";

// GET /api/problems: critical issues beyond slow storage (replication, switches, full pools, parts), from the health scores.
export type Problem = { Rule: string; Category: string; Title: string; Detail: string; Link: string; Objects: string[] | null; Count: number };
export type Problems = { Problems: Problem[]; Errors: string[]; At: string };
// Health scores (/api/health/scores): CloudIQ-style 0-100 per array, switch and host.
export type HealthKindName = "powermax" | "powerflex" | "netapp" | "switch" | "host";
export type HealthColor = "good" | "fair" | "poor";
export type HealthDeduction = {
  Category: string; Severity: "crit" | "warn" | "info"; Points: number; Rule: string; Title: string; Detail: string; Link: string;
};
export type HealthScore = {
  Kind: HealthKindName; Name: string; Label: string; Link: string; Score: number; Color: HealthColor; Worst: string;
  Categories: { Name: string; Score: number; Issues: number }[]; Issues: number; Top: string; Uncertain: boolean; Note: string;
  Deductions?: HealthDeduction[];
};
export type HealthKind = { Kind: HealthKindName; Label: string; Total: number; Good: number; Fair: number; Poor: number; Uncertain: number; Lowest: number | null };
export type HealthResp = { Scores: HealthScore[]; Total: number; Kinds: HealthKind[]; Points: Record<string, number>; Errors: string[]; At: string };
export const healthCats: Record<string, string> = {
  performance: "Performance", capacity: "Capacity", configuration: "Configuration", protection: "Data protection", components: "Components",
};
export function healthPath(kind: string, name: string): string {
  return `/api/health/scores/${enc(kind)}/${name.split("/").map(enc).join("/")}`;
}
