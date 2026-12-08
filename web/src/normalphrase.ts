/** "normal 1.2 ms" for a sentence, or "no 4-week normal yet" when the normal shows as "–" (none) or "not known yet". */
export function normalPhrase(normal: string): string {
  const n = normal.trim();
  return n === "" || n === "–" || n === "-" || n === "not known yet" ? "no 4-week normal yet" : `normal ${n}`;
}
