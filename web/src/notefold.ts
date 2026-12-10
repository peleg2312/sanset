// A page's "partly read" note: with 24 arrays, 12 switches or 4 OpenShift clusters all failing, the API sends one
// message per source and the note grew to a block. At most `max` messages (each clipped) stay in the line, the
// rest is "and N more"; the whole list is the tooltip. Same idea as stalefold.ts, for the Errors lists.

/** One short line for a list of messages, and the full list for a tooltip. Empty list: empty text. */
export function foldNotes(list: readonly string[] | null | undefined, max = 2, clip = 90, sep = "; "): { text: string; title: string } {
  const all = [...new Set((list ?? []).map((s) => s.trim()).filter(Boolean))];
  const cut = (s: string) => (s.length > clip ? `${s.slice(0, clip - 1).trimEnd()}…` : s);
  const shown = all.slice(0, max).map(cut);
  const rest = all.length - shown.length;
  return { text: shown.join(sep) + (rest > 0 ? ` and ${rest.toLocaleString("en-US")} more` : ""), title: all.join("\n") };
}

/** A single note (a list's Note, an error text) cut to one line; the full text is the tooltip. */
export function shortNote(s: string | null | undefined, clip = 110): { text: string; title: string } {
  const t = (s ?? "").trim();
  return { text: t.length > clip ? `${t.slice(0, clip - 1).trimEnd()}…` : t, title: t };
}

export const NORMAL_UNREADABLE = "Normal not readable just now (the metrics history query failed); it retries within a minute";

/** The hover text for a latency cell with no normal because the 28-day read failed; null when there is a normal or none was asked for. */
export function normalHint(unreadable: boolean | undefined, normal: number | null | undefined): string | null {
  return unreadable && normal == null ? NORMAL_UNREADABLE : null;
}
