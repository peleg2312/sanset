// The heatmap's headline, from the server's counts over every row.
const n = (x: number) => x.toLocaleString("en-US");

export function heatHeadline(rows: number, offNow: number, slowNoNormal: number): string {
  if (rows === 0) return "no data";
  if (offNow > 0) return `${n(offNow)} far off normal${slowNoNormal ? `, ${n(slowNoNormal)} at 5 ms+ with no normal yet` : ""}`;
  if (slowNoNormal > 0) return `${n(slowNoNormal)} at 5 ms or more, no normal yet`;
  return "all within normal";
}
