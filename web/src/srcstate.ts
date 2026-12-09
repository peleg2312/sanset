// The plain state word of a source (docs/diagnostics.md). Its own module so node --test can load it.

/** The word to show for a source's state; older servers send only Status. */
export const srcState = (s: { State?: string; Status: string }): string =>
  s.State || ({ healthy: "working", unknown: "not polled yet" } as Record<string, string>)[s.Status] || s.Status;

/** Header count: what is not polled on purpose is said apart, never folded into "all healthy". */
export function pausedNote(all: { Paused?: boolean }[]): string {
  const n = all.filter((x) => x.Paused).length;
  return n ? `, ${n} paused` : "";
}

/** "paused by circuit breaker until HH:MM" (local time) while the breaker is open, else "". */
export function circuitNote(s: { CircuitOpen?: boolean; CircuitUntil?: number }): string {
  if (!s.CircuitOpen || !s.CircuitUntil) return "";
  const d = new Date(s.CircuitUntil * 1000);
  const p = (n: number) => String(n).padStart(2, "0");
  return `paused by circuit breaker until ${p(d.getHours())}:${p(d.getMinutes())}`;
}
