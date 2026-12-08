import { useSearchParams } from "react-router-dom";
import { replaceFor } from "../history";

/**
 * Page filters kept in the URL (like VmList and LunList), so Back, reload and a pasted link
 * show the same view. `defaults` names the parameters and their types; a value equal to its
 * default (or "") is left out of the URL. A change adds a history entry, so Back undoes it;
 * typing in a filter box shares one entry (history.ts).
 */
export function useUrlState<D extends Record<string, string | number>>(defaults: D): [D, (kv: Partial<D>) => void] {
  const [sp, setSp] = useSearchParams();
  const v: Record<string, string | number> = {};
  for (const [k, d] of Object.entries(defaults)) {
    const raw = sp.get(k);
    v[k] = raw === null ? d : typeof d === "number" ? (raw !== "" && Number.isFinite(Number(raw)) ? Number(raw) : d) : raw;
  }
  const apply = (from: URLSearchParams, kv: Partial<D>) => {
    const n = new URLSearchParams(from);
    for (const [k, x] of Object.entries(kv)) {
      if (x === undefined) continue;
      if (x === "" || x === defaults[k]) n.delete(k);
      else n.set(k, String(x));
    }
    return n;
  };
  // Applied to the latest query (two calls in one handler both land); the entry kind is decided on this render's.
  const set = (kv: Partial<D>) => {
    const n = apply(sp, kv);
    if (n.toString() === sp.toString()) return;
    setSp((prev) => apply(prev, kv), { replace: replaceFor(window.location.pathname, sp, n) });
  };
  return [v as D, set];
}

/** Sets a list page's filters: a new history entry for a new filter, the same one while typing. No-op when nothing changed. */
export function setFilters(setSp: (n: URLSearchParams, o: { replace: boolean }) => void, prev: URLSearchParams, next: URLSearchParams): void {
  if (prev.toString() === next.toString()) return;
  setSp(next, { replace: replaceFor(window.location.pathname, prev, next) });
}
