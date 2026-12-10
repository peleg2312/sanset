// Source data problems (sanset_source_problems_total kinds) as words for the
// Sources page: most frequent first, a count when it happened more than once.
const words: Record<string, string> = {
  json_repaired: "answer had unescaped text, repaired and read",
  session_expired: "session expired mid-read, signed in again",
};

export function problemLines(kinds: Record<string, number> | undefined | null): string[] {
  if (!kinds) return [];
  return Object.entries(kinds)
    .filter(([, n]) => n > 0)
    .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
    .map(([k, n]) => (words[k] ?? k.replace(/_/g, " ")) + (n > 1 ? ` (${n})` : ""));
}
