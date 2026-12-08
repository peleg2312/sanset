// The slow VM table's sort, kept in the URL as ?ssort= so reload, Back and a pasted link keep it:
// "-now" (default, slowest first), "ratio", "-normal", "name"... A leading "-" is descending.
export type SlowKey = "now" | "normal" | "ratio" | "name";
const keys: SlowKey[] = ["now", "normal", "ratio", "name"];
export const SLOW_SORT_DEFAULT = "-now";

export function parseSlowSort(v: string | null): { key: SlowKey; desc: boolean } {
  const s = v || SLOW_SORT_DEFAULT;
  const desc = s.startsWith("-");
  const key = (desc ? s.slice(1) : s) as SlowKey;
  return keys.includes(key) ? { key, desc } : { key: "now", desc: true };
}

/** The URL value for a sort; "" for the default, which stays out of the URL. */
export function slowSortParam(key: SlowKey, desc: boolean): string {
  const v = `${desc ? "-" : ""}${key}`;
  return v === SLOW_SORT_DEFAULT ? "" : v;
}
