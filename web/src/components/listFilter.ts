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
