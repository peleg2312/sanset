// The estate's used space per day (Capacity Overview, web/src/pages/CapacityTrend.tsx).
import type { Pool } from "./capacity";

/** Daily used per day, summed over pools; a pool missing a day counts its last known value. */
export function estateDaily(pools: Pool[]): { days: number[]; total: number[]; by: Record<string, number[]> } {
  const days = [...new Set(pools.flatMap((p) => (p.History ?? []).map((h) => h[0])))].sort((a, b) => a - b);
  const total = days.map(() => 0);
  const by: Record<string, number[]> = {};
  for (const p of pools) {
    const h = p.History ?? [];
    if (!h.length) continue;
    const line = (by[p.Platform] ??= days.map(() => 0));
    let j = 0, last: number | null = null;
    days.forEach((d, i) => {
      while (j < h.length && h[j][0] <= d) last = h[j++][1];
      if (last != null) { line[i] += last; total[i] += last; }
    });
  }
  return { days, total, by };
}
