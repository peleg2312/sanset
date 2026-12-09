// Why a source fails, in words: the collector's last error with what to fix (internal/api/sourceerrors.go).
// The Sources page said only "failing: never succeeded"; the reason sat in the collector log.
import type { SourceStatus } from "./api";

/** "Fix: ..." and "Last error 21:51: ..." for a source row; empty when the collector gave no error. */
export function sourceErrorLines(s: Pick<SourceStatus, "LastError" | "LastErrorAt" | "FailingSince" | "Partial" | "Hint" | "Status">, hhmm: (unix: number) => string): { fix: string; error: string } {
  if (!s.LastError || s.Status === "healthy" && !s.Partial) return { fix: "", error: "" };
  const when = s.LastErrorAt != null ? ` ${hhmm(s.LastErrorAt)}` : "";
  const since = s.FailingSince != null && s.LastErrorAt != null && s.LastErrorAt - s.FailingSince >= 60 ? `, failing since ${hhmm(s.FailingSince)}` : "";
  return {
    fix: s.Hint ?? "",
    error: `${s.Partial ? "Part failed" : "Last error"}${when}${since}: ${s.LastError}`,
  };
}

/** Header count: what is not polled on purpose is said apart, never folded into "all healthy". */
export function pausedNote(all: Pick<SourceStatus, "Paused">[]): string {
  const n = all.filter((x) => x.Paused).length;
  return n ? `, ${n} paused` : "";
}
