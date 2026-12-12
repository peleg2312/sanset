// Capacity graphs (GET /api/capacity/history, internal/api/caphist.go): per pool, used, size,
// subscribed, allocated, snapshot space and data reduction over 1 day to 1 year. Pure helpers here,
// so the page stays drawing only and the sums are tested on their own.

export type CapMeasure = "used" | "total" | "subscribed" | "allocated" | "snapshot" | "drr";
export type CapHistPool = {
  Platform: string; Array: string; Name: string;
  /** Aligned with CapHist.T; null = no number then. A measure not read is absent. */
  Series: Partial<Record<CapMeasure, (number | null)[]>>;
  First: number; Last: number; Grew: number; PerDay: number; Points: number;
};
export type CapHist = { Range: string; Step: number; T: number[]; Platform?: string; Array?: string; Pools: CapHistPool[]; Measures: CapMeasure[] | null; Errors?: string[] };

export const CAP_RANGES: [string, string][] = [["1d", "1 day"], ["7d", "7 days"], ["30d", "30 days"], ["90d", "90 days"], ["180d", "180 days"], ["1y", "1 year"]];

/** One line on the page: a pool, or (all systems) a system's pools added up. */
export type CapEntity = {
  key: string; Platform: string; Array: string; Name: string; pools: number;
  Series: Partial<Record<CapMeasure, (number | null)[]>>;
  Used: number; Total: number; Grew: number; PerDay: number; Points: number;
};

/** The last number of a series, or null. */
export function lastOf(v: (number | null)[] | undefined): number | null {
  if (!v) return null;
  for (let i = v.length - 1; i >= 0; i--) if (v[i] != null) return v[i];
  return null;
}

/**
 * Adds the series of several pools per point. A pool's gap is filled with its last number (a missed
 * read must not draw a dip), a pool not there yet adds nothing; a point where none has a number is null.
 * drr is the reduction weighted by used space. A measure no pool has is absent.
 */
export function sumSeries(pools: { Series: Partial<Record<CapMeasure, (number | null)[]>> }[], n: number): Partial<Record<CapMeasure, (number | null)[]>> {
  const out: Partial<Record<CapMeasure, (number | null)[]>> = {};
  const add = (m: CapMeasure) => {
    const have = pools.filter((p) => p.Series[m]);
    if (!have.length) return;
    const s: (number | null)[] = new Array(n).fill(null);
    for (const p of have) {
      const v = p.Series[m]!;
      let last: number | null = null;
      for (let i = 0; i < n; i++) {
        if (v[i] != null) last = v[i];
        if (last != null) s[i] = (s[i] ?? 0) + last;
      }
    }
    out[m] = s;
  };
  (["used", "total", "subscribed", "allocated", "snapshot"] as CapMeasure[]).forEach(add);
  const withDrr = pools.filter((p) => p.Series.drr && p.Series.used);
  if (withDrr.length) {
    const d: (number | null)[] = new Array(n).fill(null);
    for (let i = 0; i < n; i++) {
      let w = 0, x = 0;
      for (const p of withDrr) {
        const r = p.Series.drr![i], u = p.Series.used![i];
        if (r != null && u != null && u > 0) { w += u; x += r * u; }
      }
      if (w > 0) d[i] = x / w;
    }
    out.drr = d;
  }
  return out;
}

/** Pools as page lines: one per pool, or (bySystem) one per system with its pools added up. */
export function entities(h: CapHist, bySystem: boolean): CapEntity[] {
  const n = h.T.length;
  const one = (p: CapHistPool): CapEntity => ({
    key: `${p.Platform}/${p.Array}/${p.Name}`, Platform: p.Platform, Array: p.Array, Name: p.Name, pools: 1, Series: p.Series,
    Used: lastOf(p.Series.used) ?? 0, Total: lastOf(p.Series.total) ?? 0, Grew: p.Grew, PerDay: p.PerDay, Points: p.Points,
  });
  if (!bySystem) return h.Pools.map(one);
  const by = new Map<string, CapHistPool[]>();
  for (const p of h.Pools) {
    const k = `${p.Platform}/${p.Array}`;
    by.set(k, [...(by.get(k) ?? []), p]);
  }
  return [...by.entries()].map(([k, ps]) => {
    const s = sumSeries(ps, n);
    return {
      key: k, Platform: ps[0].Platform, Array: ps[0].Array, Name: "", pools: ps.length, Series: s,
      Used: lastOf(s.used) ?? 0, Total: lastOf(s.total) ?? 0,
      Grew: ps.reduce((a, p) => a + p.Grew, 0), PerDay: ps.reduce((a, p) => a + p.PerDay, 0), Points: Math.max(...ps.map((p) => p.Points)),
    };
  });
}

/**
 * Change of used space per day (per hour up to 2 days, per week past 120 days), from the added-up used series:
 * [bucket start, change]. A bucket with no number at either end is left out.
 */
export function changes(t: number[], used: (number | null)[], step: number): [number, number][] {
  const span = t.length * step;
  // Per hour up to 2 days, per day up to 120 days, then per week (weeks start on Monday).
  const bucket = span > 120 * 86400 ? 7 * 86400 : step >= 86400 || span > 2 * 86400 ? 86400 : 3600;
  const off = bucket === 7 * 86400 ? 3 * 86400 : 0; // 1 Jan 1970 was a Thursday: Mondays then fall on multiples
  const out: [number, number][] = [];
  let prevB = -1, prevV: number | null = null, startV: number | null = null;
  for (let i = 0; i < t.length; i++) {
    const v = used[i];
    if (v == null) continue;
    const b = Math.floor((t[i] + off) / bucket) * bucket - off;
    if (b !== prevB) {
      if (prevB >= 0 && startV != null && prevV != null) out.push([prevB, prevV - startV]);
      // A bucket starts from the last number of the one before, so no change between them is lost.
      // The first bucket has none before it: left out (part of a day against itself reads the
      // day's snapshot saw tooth as growth).
      startV = prevV;
      prevB = b;
    }
    prevV = v;
  }
  if (prevB >= 0 && startV != null && prevV != null) out.push([prevB, prevV - startV]);
  return out;
}

/** Seconds from the first to the last number of a series (0 with fewer than two numbers). */
export function histSpan(t: number[], v: (number | null)[] | undefined): number {
  if (!v) return 0;
  let a = -1, b = -1;
  for (let i = 0; i < v.length && i < t.length; i++) if (v[i] != null) { if (a < 0) a = i; b = i; }
  return a >= 0 && b > a ? t[b] - t[a] : 0;
}

/** Enough stored history to call a growth: half the range, at most a day (a fresh install has none). */
export function enoughHistory(span: number, rangeSpan: number): boolean {
  return span > 0 && span >= Math.min(86400, rangeSpan / 2);
}
