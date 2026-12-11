// Time windows on one page (docs/ui-objects.md, "Time windows"): every panel says its own window next to
// its title. A panel that can read the page's range picker follows it, up to the longest window its API
// keeps cheap; a "now" reading (the diagnosis) says "now (last 15 min)" and does not follow it.

const words: Record<string, string> = { "1h": "1 hour", "3h": "3 hours", "6h": "6 hours", "12h": "12 hours", "24h": "24 hours", "7d": "7 days", "30d": "30 days" };
const secs = (r: string) => {
  const m = /^(\d+)([hd])$/.exec(r);
  return m ? Number(m[1]) * (m[2] === "d" ? 86400 : 3600) : 0;
};

/** The window a panel reads for the page's range: the range itself when the panel allows it, else the
 * longest allowed window not past it (capped: the panel says so). */
export function panelWindow(range: string, allowed: string[]): { win: string; capped: boolean } {
  if (allowed.includes(range)) return { win: range, capped: false };
  const want = secs(range);
  const fit = allowed.filter((a) => secs(a) <= want).sort((a, b) => secs(b) - secs(a))[0] ?? allowed[0];
  return { win: fit, capped: true };
}

/** "last 6 hours", or "last 12 hours (its longest; the chart shows 7 days)" when capped. */
export function windowText(range: string, allowed: string[]): string {
  const { win, capped } = panelWindow(range, allowed);
  return `last ${words[win] ?? win}${capped ? ` (its longest; the chart shows ${words[range] ?? range})` : ""}`;
}

/** The windows /api/vms/{vc}/{name}/rises and /api/contention read (1 to 12 hours of stored metrics). */
export const HOURS_WINDOWS = ["1h", "3h", "6h", "12h"];

/** The diagnosis heading's window: a reading of now, never the chart's range. */
export const NOW_WINDOW = "now (last 15 min)";

/** "3 hours" for "3h" (an API's Window); other values as given. */
export const hoursWords = (w: string): string => words[w] ?? w;
