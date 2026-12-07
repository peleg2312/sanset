import { useSearchParams } from "react-router-dom";

/**
 * Page filters kept in the URL (like VmList and LunList), so Back, reload and a pasted link
 * show the same view. `defaults` names the parameters and their types; a value equal to its
 * default (or "") is left out of the URL. Updates replace the history entry.
 */
export function useUrlState<D extends Record<string, string | number>>(defaults: D): [D, (kv: Partial<D>) => void] {
  const [sp, setSp] = useSearchParams();
  const v: Record<string, string | number> = {};
  for (const [k, d] of Object.entries(defaults)) {
    const raw = sp.get(k);
    v[k] = raw === null ? d : typeof d === "number" ? (raw !== "" && Number.isFinite(Number(raw)) ? Number(raw) : d) : raw;
  }
  const set = (kv: Partial<D>) =>
    setSp((prev) => {
      const n = new URLSearchParams(prev);
      for (const [k, x] of Object.entries(kv)) {
        if (x === undefined) continue;
        if (x === "" || x === defaults[k]) n.delete(k);
        else n.set(k, String(x));
      }
      return n;
    }, { replace: true });
  return [v as D, set];
}
