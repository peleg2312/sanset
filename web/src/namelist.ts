// "a, b, c and 39 more": a list of names that stays one or two lines (the daily report named all 45
// sources that had not reported yet, seven lines above the numbers).
export function nameList(names: string[], max = 6): string {
  if (names.length <= max + 1) return names.join(", ");
  return `${names.slice(0, max).join(", ")} and ${(names.length - max).toLocaleString("en-US")} more`;
}
