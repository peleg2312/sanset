import { foldNotes } from "../notefold";

/** A list of read failures as one short line (two messages and "and N more"); the whole list on hover. */
export function ErrText({ list, sep = "; " }: { list: readonly string[] | null | undefined; sep?: string }) {
  const f = foldNotes(list, 2, 90, sep);
  return <span title={f.title}>{f.text}</span>;
}
