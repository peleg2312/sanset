// The heatmap's headline, from the server's counts over every row.
const n = (x: number) => x.toLocaleString("en-US");

export function heatHeadline(rows: number, offNow: number, slowNoNormal: number, silent = 0, errors = 0): string {
  if (rows === 0) return "no data";
  if (offNow > 0) return `${n(offNow)} far off normal${slowNoNormal ? `, ${n(slowNoNormal)} at 5 ms+ with no normal yet` : ""}`;
  if (slowNoNormal > 0) return `${n(slowNoNormal)} at 5 ms or more, no normal yet`;
  // Rows with no recent numbers, or a platform that did not answer, are not "within normal": not known.
  if (silent > 0) return `none far off normal; ${n(silent)} with no numbers lately (not known)`;
  if (errors > 0) return "none far off normal where read; a platform did not answer";
  return "all within normal";
}
