// Capacity overview: the "pools full within N days" tile's note.
// A pool with no trend yet (under 7 days of history, or old numbers) is not
// "not filling": day one on site must not read "0 pools fill at the current trend".
export function trendNote(o: { Pools: number; NoTrend?: number }): string {
  const n = o.NoTrend ?? 0;
  if (n > 0 && n >= o.Pools) return "no trend yet: needs 7 days of history";
  if (n > 0) return `at the current trend; ${n} with no trend yet`;
  return "at the current trend";
}
