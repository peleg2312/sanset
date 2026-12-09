// Data problems a source reported in the last hour (sanset_source_problems_total
// by kind, /api/sources Problems), in words for the Sources page. A kind without
// words shows as its name with "_" as spaces, so a new kind still reads.
const words: Record<string, string> = {
  json_repaired: "answer had unescaped text, repaired and read",
  command_rejected: "a command was refused: what it reads was not refreshed",
  inventory_unreadable: "saved inventory unreadable, left out until the next read",
  shrink_kept_last_good: "far fewer objects than before, last good kept",
  shrink_accepted: "fewer objects believed after 3 reads",
  session_expired: "session expired mid-read, signed in again",
  vhba_skipped: "vHBAs left out (WWPN or FI unreadable)",
  vhbas_fallback: "vHBAs read from service profiles",
  class_refused: "a class was refused, last good kept",
  class_refused_kept: "a class was refused, last good kept",
  domain_missing_kept: "a domain missing from Central, last good kept",
  domain_removed: "a domain left Central, removed",
  stats_refused: "statistics refused",
  stats_unreadable: "statistics unreadable",
  bad_file: "a file could not be read",
};

/** "answer had unescaped text, repaired and read (12)" per kind, most frequent first. */
export function problemLines(p: Record<string, number> | undefined): string[] {
  if (!p) return [];
  return Object.entries(p)
    .filter(([, n]) => n > 0)
    .sort(([a, x], [b, y]) => y - x || a.localeCompare(b))
    .map(([k, n]) => `${words[k] ?? k.replace(/_/g, " ")}${n > 1 ? ` (${n})` : ""}`);
}
