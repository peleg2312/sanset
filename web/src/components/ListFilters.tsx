import { useEffect, useId, useMemo, useRef, useState, type ReactNode } from "react";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { api, arrayLabel, type Facets } from "../api";
import { FilterInput } from "./FilterInput";
import { Select, type Opt } from "./Select";
import { TeamViews } from "./TeamViews";
import { useUrlState } from "./urlState";

/** The list filters every list page shares, in the URL: q (search), array, vc, sort, plus the page's own. */
export function useListFilters<E extends Record<string, string>>(defSort = "", extra?: E) {
  return useUrlState({ q: "", array: "", vc: "", sort: defSort, ...(extra ?? ({} as E)) });
}

/**
 * One filter bar for lists: a search box, an array and a vCenter dropdown (each only when the page
 * passes its options), the page's own Selects or Chips as children, and "Clear" while anything is set.
 * `arrays` or `vcs` set to true reads the options from /api/facets with the bar's own filters, so each
 * dropdown lists only what the other filters leave (docs/ui-filters.md).
 * Site is not here: the top bar's site picker scopes every API call.
 */
export function ListFilters<F extends { q: string; array: string; vc: string }>({ f, set, placeholder = "Search", arrays, vcs, clear = [], children, className, count }: {
  f: F;
  set: (kv: Partial<F>) => void;
  placeholder?: string;
  arrays?: Opt[] | true;
  vcs?: Opt[] | true;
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
      {arrays === true ? <FacetSelect kind="array" f={f} set={set as (kv: { array?: string; vc?: string }) => void} withAll={withAll} />
        : arrays && (arrays.length > 1 || f.array) && <Select size="sm" label="Array" prefix="Array" value={f.array} options={withAll(arrays, "All", f.array)} onChange={(v) => set({ array: v } as Partial<F>)} />}
      {vcs === true ? <FacetSelect kind="vc" f={f} set={set as (kv: { array?: string; vc?: string }) => void} withAll={withAll} />
        : vcs && (vcs.length > 1 || f.vc) && <Select size="sm" label="vCenter" prefix="vCenter" value={f.vc} options={withAll(vcs, "All", f.vc)} onChange={(v) => set({ vc: v } as Partial<F>)} />}
      {children}
      <TeamViews />
      {active && <button type="button" className="linkish ss-clear" onClick={reset}>Clear</button>}
      {count != null && <span className="note ss-count" aria-live="polite">{count}</span>}
    </div>
  );
}

/** The array or vCenter dropdown of ListFilters with options from /api/facets under the bar's other filters. */
function FacetSelect({ kind, f, set, withAll }: {
  kind: "array" | "vc";
  f: { array: string; vc: string; cluster?: string };
  set: (kv: { array?: string; vc?: string }) => void;
  withAll: (o: Opt[], all: string, v: string) => Opt[];
}) {
  const ff = { vc: f.vc, array: f.array, cluster: f.cluster };
  const arrays = useArrayOpts(kind === "array" ? ff : { vc: "", array: "" });
  const vcs = useVcOpts(kind === "vc" ? ff : { vc: "", array: "" });
  const o = kind === "array" ? arrays : vcs;
  const v = kind === "array" ? f.array : f.vc;
  if (o.length < 2 && !v) return null;
  const label = kind === "array" ? "Array" : "vCenter";
  return <Select size="sm" label={label} prefix={label} value={v} options={withAll(o, "All", v)} onChange={(x) => set(kind === "array" ? { array: x } : { vc: x })} />;
}

/** The filters the shared options are counted under: each list ignores its own key. */
export type FacetFilter = { vc?: string; array?: string; cluster?: string };

/**
 * The vCenter, array and cluster options of /api/facets, each counted with the other filters
 * applied (pick vCenter vc03 and the arrays list only those its hosts use). One shared query per
 * filter mix; the previous answer stays on screen while the next loads, so dropdowns don't flash.
 */
export function useFacets(f: FacetFilter = {}) {
  const k = { vc: f.vc ?? "", array: f.array ?? "", cluster: f.cluster ?? "" };
  return useQuery({
    queryKey: ["facets", k.vc, k.array, k.cluster],
    queryFn: ({ signal }) => api<Facets>(`/api/facets?vc=${encodeURIComponent(k.vc)}&array=${encodeURIComponent(k.array)}&cluster=${encodeURIComponent(k.cluster)}`, signal),
    placeholderData: keepPreviousData, staleTime: 5 * 60_000, retry: false,
  });
}

const platformName: Record<string, string> = { powermax: "PowerMax", netapp: "NetApp", powerflex: "PowerFlex" };

/** Arrays of every platform (PowerMax, NetApp, PowerFlex) with their LUNs (or VMs) under the vCenter and cluster filters. */
export function useArrayOpts(f: FacetFilter = {}, of: "LUNs" | "VMs" = "LUNs"): Opt[] {
  const q = useFacets({ vc: f.vc, cluster: f.cluster });
  return useMemo(() => (q.data?.Arrays ?? []).filter((a) => a[of] > 0).map((a) => {
    const label = arrayLabel(a.Name);
    const p = platformName[a.Platform] ?? a.Platform;
    return { value: a.Name, label, count: a[of], hint: label.startsWith(p) ? undefined : p };
  }), [q.data, of]);
}

/** vCenters with their VM (host, LUN) counts under the array and cluster filters. */
export function useVcOpts(f: FacetFilter = {}, of: "VMs" | "Hosts" | "LUNs" = "VMs"): Opt[] {
  const q = useFacets({ array: f.array, cluster: f.cluster });
  return useMemo(() => (q.data?.VCenters ?? []).filter((v) => v[of] > 0).map((v) => ({ value: v.Name, label: v.Name, count: v[of] })), [q.data, of]);
}

/** Compute clusters ("vc|cluster" values) with their VM (or host) counts under the vCenter and array filters. */
export function useClusterOpts(f: FacetFilter = {}, of: "VMs" | "Hosts" = "VMs"): Opt[] {
  const q = useFacets({ vc: f.vc, array: f.array });
  return useMemo(() => (q.data?.Clusters ?? []).filter((c) => c[of] > 0 || !f.array).map((c) => (
    { value: `${c.VC}|${c.Name}`, label: c.Name, hint: f.vc ? undefined : c.VC, count: c[of] }
  )), [q.data, of, f.vc, f.array]);
}

/**
 * "More filters": the secondary filters of a bar that would not fit on one line (a 1180 px laptop), in a
 * small panel under one button. `on` counts the filters set inside, shown on the button (tinted like a
 * set Select). The children are the usual Selects; their popups are portals, so a pick in one does not
 * count as a click outside.
 */
export function MoreFilters({ on, children, label = "More filters", short = "Filters", className }: { on: number; children: ReactNode; label?: string; short?: string; className?: string }) {
  const [open, setOpen] = useState(false);
  const box = useRef<HTMLDivElement>(null);
  const btn = useRef<HTMLButtonElement>(null);
  const id = useId();
  useEffect(() => {
    if (!open) return;
    const away = (e: PointerEvent) => {
      const t = e.target as Element;
      if (box.current?.contains(t) || t.closest?.(".ss-pop")) return;
      setOpen(false);
    };
    const esc = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !document.querySelector(".ss-pop")) { setOpen(false); btn.current?.focus(); }
    };
    document.addEventListener("pointerdown", away, true);
    document.addEventListener("keydown", esc);
    return () => { document.removeEventListener("pointerdown", away, true); document.removeEventListener("keydown", esc); };
  }, [open]);
  return (
    <div className={`mf${className ? ` ${className}` : ""}`} ref={box}>
      <button ref={btn} type="button" className={`ss-sel sm mf-btn${open ? " open" : ""}`} data-on={on ? "" : undefined} aria-expanded={open} aria-controls={open ? id : undefined}
        title={label} aria-label={on ? `${label}: ${on} set` : label} onClick={() => setOpen(!open)}>
        <svg className="mf-ic" width="14" height="14" viewBox="0 0 14 14" aria-hidden="true"><path d="M2 3.5h10M4 7h6M6 10.5h2" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" /></svg>
        <span className="ss-val">{short}</span>
        {on > 0 && <span className="mf-n">{on}</span>}
        <svg className="ss-chev" width="12" height="12" viewBox="0 0 12 12" aria-hidden="true"><path d="M3 4.5 6 7.5 9 4.5" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" /></svg>
      </button>
      {open && <div className="mf-pop" id={id} role="group" aria-label={label}>{children}</div>}
    </div>
  );
}
