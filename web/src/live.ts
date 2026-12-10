// Pages update in place on their own (Gilad 2026-12-10: "I need to click refresh to
// see new things"). Every query a page shows is asked again about once a minute while
// the tab is visible, and at once when the tab comes back, without a reload: scroll,
// filters, open panels and selection stay. Hidden tabs do not poll.
import { useSyncExternalStore } from "react";
import type { Query, QueryClient } from "@tanstack/react-query";

export const LIVE_EVERY = 60_000;

// Answers that are not "the estate now": what-if and impact runs, AI and team-notes
// lookups, a 30-day alert replay, search boxes, the signed-in user. Asked once.
const once = new Set([
  "whatif", "whatif-options", "whatif-examples", "impact", "impact-peers", "impact-host",
  "ai", "ai-activity", "alerts", "alert-noise", "ask-table", "ask-reclaim",
  "brain", "brain-file", "brain-related", "brain-live-kinds", "mem-runbook", "mem-similar", "mem-notes", "mem-overview",
  "maint-obj", "search", "config-compare", "switchcfg", "me", "sites", "plan-host",
]);

/** How often a query is asked again while shown; false = never on its own. */
export function liveEvery(q: Query): number | false {
  const k = String(q.queryKey[0]);
  if (once.has(k) || (q.meta as { live?: boolean } | undefined)?.live === false) return false;
  const st = (q.options as { staleTime?: unknown }).staleTime;
  // staleTime 0 marks a form (Settings) or a status the page polls itself; Infinity a fixed answer.
  if (typeof st !== "number" || st <= 0 || !Number.isFinite(st)) return false;
  // A long list scrolled deep would ask every loaded page again: leave it until the next sort or filter.
  const pages = (q.state.data as { pages?: unknown[] } | undefined)?.pages?.length ?? 1;
  if (pages > 5) return false;
  return Math.max(LIVE_EVERY, st);
}

let last = 0;
const subs = new Set<() => void>();

/** Track the newest answer any shown page got, for the "updated HH:MM" note in the header. */
export function trackUpdates(qc: QueryClient) {
  qc.getQueryCache().subscribe((e) => {
    if (e.type !== "updated" || e.action.type !== "success") return;
    if (!e.query.getObserversCount()) return;
    const t = e.query.state.dataUpdatedAt;
    if (t > last) {
      last = t;
      subs.forEach((f) => f());
    }
  });
}

export function useLastUpdate(): number {
  return useSyncExternalStore((f) => (subs.add(f), () => subs.delete(f)), () => last);
}
