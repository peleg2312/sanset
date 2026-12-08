import { useMemo, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, arrayLabel } from "../api";

type ArrayGroup = { Array: string; OwnDevices: number };
type Cluster = { VC: string; VMs: number; Hosts: number };
import { FilterInput } from "./FilterInput";
import { Select, type Opt } from "./Select";
import { useUrlState } from "./urlState";

/** The list filters every list page shares, in the URL: q (search), array, vc, sort, plus the page's own. */
export function useListFilters<E extends Record<string, string>>(defSort = "", extra?: E) {
  return useUrlState({ q: "", array: "", vc: "", sort: defSort, ...(extra ?? ({} as E)) });
}

/**
 * One filter bar for lists: a search box, an array and a vCenter dropdown (each only when the page
 * passes its options), the page's own Selects or Chips as children, and "Clear" while anything is set.
 * Site is not here: the top bar's site picker scopes every API call.
 */
export function ListFilters<F extends { q: string; array: string; vc: string }>({ f, set, placeholder = "Search", arrays, vcs, clear = [], children, className, count }: {
  f: F;
  set: (kv: Partial<F>) => void;
  placeholder?: string;
  arrays?: Opt[];
  vcs?: Opt[];
  clear?: (keyof F & string)[];
  children?: ReactNode;
  className?: string;
  count?: ReactNode;
}) {
  const fx = f as unknown as Record<string, string>;
  const active = !!(f.q || f.array || f.vc || clear.some((k) => fx[k]));
  const reset = () => {
    const kv: Record<string, string> = { q: "", array: "", vc: "" };
    for (const k of clear) kv[k] = "";
    set(kv as Partial<F>);
  };
  const withAll = (o: Opt[], all: string, v: string) => {
    const out = o[0]?.value === "" ? o : [{ value: "", label: all }, ...o];
    return v && !out.some((x) => x.value === v) ? [...out, { value: v, label: v }] : out;
  };
  return (
    <div className={`ss-bar${className ? ` ${className}` : ""}`} role="search">
      <FilterInput className="inp search sm" value={f.q} placeholder={placeholder} aria-label={placeholder} onCommit={(v) => set({ q: v } as Partial<F>)} />
      {arrays && (arrays.length > 1 || f.array) && <Select size="sm" label="Array" prefix="Array" value={f.array} options={withAll(arrays, "All", f.array)} onChange={(v) => set({ array: v } as Partial<F>)} />}
      {vcs && (vcs.length > 1 || f.vc) && <Select size="sm" label="vCenter" prefix="vCenter" value={f.vc} options={withAll(vcs, "All", f.vc)} onChange={(v) => set({ vc: v } as Partial<F>)} />}
      {children}
      {active && <button type="button" className="linkish ss-clear" onClick={reset}>Clear</button>}
      {count != null && <span className="note ss-count" aria-live="polite">{count}</span>}
    </div>
  );
}

/** PowerMax arrays with their LUN counts, from the storage groups list (cached and shared with the LUN list). */
export function useArrayOpts(): Opt[] {
  const g = useQuery({ queryKey: ["groups"], queryFn: ({ signal }) => api<ArrayGroup[]>("/api/groups", signal), retry: false, staleTime: 5 * 60_000 });
  return useMemo(() => {
    const m = new Map<string, number>();
    for (const x of g.data ?? []) m.set(x.Array, (m.get(x.Array) ?? 0) + x.OwnDevices);
    return [...m].sort((a, b) => a[0].localeCompare(b[0])).map(([a, n]) => ({ value: a, label: arrayLabel(a), count: n }));
  }, [g.data]);
}

/** vCenters with their VM (or host) counts, from the clusters list. */
export function useVcOpts(of: "VMs" | "Hosts" = "VMs"): Opt[] {
  const c = useQuery({ queryKey: ["clusters"], queryFn: ({ signal }) => api<Cluster[]>("/api/clusters", signal), staleTime: 5 * 60_000 });
  return useMemo(() => {
    const m = new Map<string, number>();
    for (const x of c.data ?? []) m.set(x.VC, (m.get(x.VC) ?? 0) + x[of]);
    return [...m].sort((a, b) => a[0].localeCompare(b[0], undefined, { numeric: true })).map(([v, n]) => ({ value: v, label: v, count: n }));
  }, [c.data, of]);
}
