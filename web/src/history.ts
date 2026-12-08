// Filter changes and Back. Each filter change on a list page adds a history entry, so Back undoes the last
// filter instead of leaving the page. Typing in a filter box changes the same parameter on every key: those
// changes, each within TYPING_MS of the one before, replace one entry (Back then undoes the whole word).
// Plain module (no React) so `npm test` can check it.

export const TYPING_MS = 1500;

let last = { path: "", keys: "", at: 0 };

/** The parameters whose values differ between two queries, sorted. */
export function changedKeys(a: URLSearchParams, b: URLSearchParams): string[] {
  const ks = new Set([...a.keys(), ...b.keys()]);
  return [...ks].filter((k) => a.getAll(k).join("\u0000") !== b.getAll(k).join("\u0000")).sort();
}

/** True when this change should replace the current entry: the same parameters as the change just before, on the same page, soon after. */
export function replaceFor(path: string, prev: URLSearchParams, next: URLSearchParams, now = Date.now()): boolean {
  const keys = changedKeys(prev, next).join(",");
  const same = keys !== "" && last.path === path && last.keys === keys && now - last.at < TYPING_MS;
  last = { path, keys, at: now };
  return same || keys === "";
}
