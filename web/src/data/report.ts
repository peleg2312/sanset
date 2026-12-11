// Daily report and morning brief.
// Part of the API types by area (docs/dev-areas.md); import from "../api", which re-exports every part.

/** Daily health and capacity report (internal/api/report.go). */
export type ReportCount = { Label: string; N: number; Unit?: string; Text?: string; Level: "crit" | "warn" | "ok" | "info" | "unknown"; /** Weekly and monthly report: the previous period. */ Prev?: number; PrevText?: string };
export type ReportTable = { Title: string; Cols: string[]; Rows: string[][] | null; Links?: string[] | null; /** Per row, the page of the Object cell (Setup checks). */ ObjectLinks?: string[] | null; Total: number; Link: string };
export type ReportSection = { ID: string; Title: string; Link: string; Summary: string; Counts: ReportCount[] | null; Tables: ReportTable[] | null; Note: string; OnlyToday: boolean };
export type Report = {
  Date: string; Today: boolean; From: string; To: string; At: string; BuiltAt: string;
  Fresh: number; Stale: string[]; Unreported?: string[]; FreshNote?: string; Problems: number; Headline: ReportCount[]; Sections: ReportSection[];
  SlowMs: number; SlowRatio: number; RunwayWarn: number;
};
/** Weekly and monthly report (internal/api/report_period.go): GET /api/report?period=week|month. */
export type PeriodReport = {
  Period: "week" | "month"; Days: number; From: string; To: string; PrevFrom: string; PrevTo: string; At: string; BuiltAt: string;
  Headline: ReportCount[]; Sections: ReportSection[]; SlowMs: number;
};
/** Morning brief (internal/api/brief.go): GET /api/brief?hours=12. */
export type BriefItem = { Text: string; Level: "crit" | "warn" | "ok" | "info"; Link?: string; Start?: string; End?: string; Open: boolean };
export type Brief = {
  Hours: number; From: string; To: string; At: string; Headline: string;
  Broke: BriefItem[]; BrokeN?: number; Changes: BriefItem[]; ChangesN: number; Runway: BriefItem[]; Surges?: BriefItem[]; Checks: BriefItem[]; ChecksN: number; StaleN?: number;
  Stale: BriefItem[]; Events?: BriefItem[] | null; EventsN?: number; Todo: BriefItem[]; Logs?: BriefItem[]; Notes?: string[]; NoRunway?: boolean; RunwayNote?: string;
  Expiring?: BriefItem[]; Muted?: number;
};
/** Copy as ticket (internal/api/ticket.go, docs/tickets.md): GET /api/ticket?kind=&id=&object=. Schema sanset.ticket/v1. */
export type TicketKind = "incident" | "check" | "vm" | "investigation";
export type Ticket = {
  Schema: string; Kind: TicketKind; ID: string; Title: string; Body: string; Subject: string; Severity: string; State: string; Summary: string;
  Since?: string; Where: { Kind: string; Name: string; Text: string; Link?: string }[]; Evidence: string[]; Next: string[];
  Links: { Label: string; URL: string }[]; Assignee?: string; Created: string;
};
