import { queryOptions } from "@tanstack/react-query";
import { api } from "./data/client";
import type { Sources } from "./data/sources";

// One source of truth for the Sources page and Settings > Sources (site report 2026-12-10:
// the two showed different states and times for the same source). Both read this one
// query, refreshed every minute, and write state, last success and interval with these
// helpers, so a source reads the same on both.

export const sourcesQ = queryOptions({
  queryKey: ["sources"],
  queryFn: ({ signal }) => api<Sources>("/api/sources", signal),
  refetchInterval: 60_000,
  staleTime: 30_000,
});


import { agoText } from "./sourcetext";
import { fmtWhen } from "./format";
export { agoText, intervalText, SOURCE_TYPES, statusByName } from "./sourcetext";

/** Last success as a site-time clock plus its age: "10 Dec 15:20 (3 min ago)". */
export function lastSuccessText(t: number | null | undefined, now = Date.now()): string {
  if (t == null || t <= 0) return "never";
  return `${fmtWhen(t * 1000, new Date(now))} (${agoText(t, now)})`;
}
