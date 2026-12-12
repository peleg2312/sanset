// Headline counts: one definition each, made in Go (internal/api/counts.go, docs/counts.md).
// Home, the header pill, the menu badges and page titles show Label and N from here, never their own sums.

export type CountPart = { Key: string; Label: string; N: number; Link?: string };
export type Count = {
  Key: string; N: number; Known: boolean; Unread?: string; Label: string; What: string;
  Link?: string; API?: string; Field?: string; Crit?: number; AtLeast?: boolean; Parts?: CountPart[] | null;
  /** How the count relates to the others with similar nouns (open problems: issues, root causes, incidents). */
  How?: string;
};
/** One row of Needs you now: which rows there are is decided in Go; Group folds a kind of root cause into one line. */
export type OpenRow = { Key: string; Kind: string; Sev: "crit" | "warn"; Title: string; Link: string; VMs?: number; Group?: string };
export type OpenProblems = { Total: number; Groups: number; Crit: number; Muted: number; Known: boolean; Unread?: string; Rows: OpenRow[] };
export type CountsResp = { Counts: Record<string, Count>; Open: OpenProblems; At: string };
