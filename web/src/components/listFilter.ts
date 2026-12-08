// Pure helpers for list filters and client-side sorting (no React, so web/test can run them).

/** Compares two sort values; empty values always last, numbers by value, text in natural order. */
export function cmpSort(a: string | number | undefined, b: string | number | undefined, dir: number): number {
  const ea = a === undefined || a === "" || (typeof a === "number" && Number.isNaN(a));
  const eb = b === undefined || b === "" || (typeof b === "number" && Number.isNaN(b));
  if (ea || eb) return ea === eb ? 0 : ea ? 1 : -1;
  if (typeof a === "number" && typeof b === "number") return (a - b) * dir;
  return String(a).localeCompare(String(b), undefined, { numeric: true, sensitivity: "base" }) * dir;
}

/** True when every word of `q` is in one of the texts (case ignored). Empty q matches all. */
export function matchText(q: string, ...texts: (string | number | undefined | null)[]): boolean {
  const words = q.trim().toLowerCase().split(/\s+/).filter(Boolean);
  if (!words.length) return true;
  const hay = texts.filter((t) => t != null && t !== "").join(" ").toLowerCase();
  return words.every((w) => hay.includes(w));
}

/**
 * One filter of a client-side list, for facetOpts: the test a row must pass while the filter is set,
 * or a falsy value while it is not (so `f.sw && ((r) => r.Switch === f.sw)` reads naturally).
 */
export type RowFilters<T> = Record<string, ((r: T) => boolean) | "" | false | null | undefined>;

/** An option with its count (the shape of Select's Opt and Chips' options). */
export type FacetOpt = { value: string; label: string; count?: number };

/**
 * The options of one filter, counted over the rows that pass every OTHER active filter (its own is
 * left out, so the other values stay pickable): pick Fabric B and the switch options are B's only.
 * Values with no rows are left out, except `selected`, kept at 0 so the choice stays visible.
 * Most rows first, then natural name order; `all` adds a leading "" option with the total.
 */
export function facetOpts<T>(rows: readonly T[], filters: RowFilters<T>, key: string, get: (r: T) => string | undefined,
  o: { label?: (k: string) => string; all?: string; selected?: string; byName?: boolean } = {}): FacetOpt[] {
  const others = Object.entries(filters).filter(([k, t]) => k !== key && t).map(([, t]) => t as (r: T) => boolean);
  const m = new Map<string, number>();
  let total = 0;
  for (const r of rows) {
    if (!others.every((t) => t(r))) continue;
    total++;
    const k = get(r);
    if (k) m.set(k, (m.get(k) ?? 0) + 1);
  }
  if (o.selected && !m.has(o.selected)) m.set(o.selected, 0);
  const label = o.label ?? ((k: string) => k);
  const out = [...m]
    .sort((a, b) => (o.byName ? 0 : b[1] - a[1]) || a[0].localeCompare(b[0], undefined, { numeric: true }))
    .map(([k, n]) => ({ value: k, label: label(k), count: n }));
  return o.all ? [{ value: "", label: o.all, count: total }, ...out] : out;
}
