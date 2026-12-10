// The plain state word of a source (docs/diagnostics.md). Its own module so node --test can load it.

/** The word to show for a source's state; older servers send only Status. */
export const srcState = (s: { State?: string; Status: string }): string =>
  s.State || ({ healthy: "working", unknown: "not polled yet" } as Record<string, string>)[s.Status] || s.Status;

/** Header count: what is not polled on purpose is said apart, never folded into "all healthy". */
export function pausedNote(all: { Paused?: boolean }[]): string {
  const n = all.filter((x) => x.Paused).length;
  return n ? `, ${n} paused` : "";
}

type Troubled = { Name: string; Type: string; Status: string; State?: string; Why?: string; ErrorKind?: string };

/** Whether "old or missing: <what it feeds>" is true: a failing source, or one whose last cycle failed or hangs.
 *  A half-working source (a part left out) or Harvest (it only reads what Harvest sends) has fresh numbers. */
export function feedsMayBeOld(s: Troubled): boolean {
  if (s.Status === "failing") return true;
  if (s.State === "half working" || s.ErrorKind === "partial" || s.Type === "harvest") return false;
  return !/^partly working/.test(s.Why ?? "");
}

/** Sources with the same reason (the name aside) are one alert: 17 NetApp clusters with the same Harvest gap
 *  are one line naming them, not 17 cards. Order of first appearance. */
export function groupByReason<T extends Troubled>(list: T[]): { items: T[]; rep: T }[] {
  const out = new Map<string, T[]>();
  for (const x of list) {
    const key = [x.Type, x.Status, x.State, (x.Why ?? "").split(x.Name).join("\u0000")].join("|");
    out.set(key, [...(out.get(key) ?? []), x]);
  }
  return [...out.values()].map((items) => ({ items, rep: items[0] }));
}
