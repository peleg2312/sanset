// The site picker's choice (docs/sites.md): one site for the whole app, or
// "" for every site. On load the URL's ?site= wins, then the last choice in
// this browser. While a site is chosen, api() adds site= to every API call,
// so each page's list and summary endpoints narrow themselves server side.
import { useEffect, useSyncExternalStore } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { SiteInfo, SitesResp } from "./data/sites";

const storeKey = "sanset.site";
let current = initial();
const listeners = new Set<() => void>();

function initial(): string {
  try {
    const u = new URLSearchParams(location.search).get("site");
    if (u !== null) return u;
    return localStorage.getItem(storeKey) ?? "";
  } catch {
    return "";
  }
}

/** The chosen site, "" for all. For code outside React (the fetcher). */
export const getSite = () => current;

function set(s: string) {
  if (s === current) return;
  current = s;
  try {
    if (s) localStorage.setItem(storeKey, s);
    else localStorage.removeItem(storeKey);
  } catch {
    /* storage blocked */
  }
  // Keep a shared link honest: the URL names the site while one is chosen.
  try {
    const u = new URL(location.href);
    if (s) u.searchParams.set("site", s);
    else u.searchParams.delete("site");
    history.replaceState(history.state, "", u);
  } catch {
    /* not in a browser */
  }
  listeners.forEach((l) => l());
}

/** Adds site= to an API path while a site is chosen (not to /api/sites itself). */
export function withSite(path: string): string {
  if (!current || !path.startsWith("/api/") || path.startsWith("/api/sites") || /[?&]site=/.test(path)) return path;
  return path + (path.includes("?") ? "&" : "?") + "site=" + encodeURIComponent(current);
}

const subscribe = (l: () => void) => {
  listeners.add(l);
  return () => listeners.delete(l);
};

/** The sites (none configured: []), the chosen one, and how to change it. */
export function useSite(): { site: string; setSite: (s: string) => void; sites: SiteInfo[] } {
  const site = useSyncExternalStore(subscribe, getSite, getSite);
  const qc = useQueryClient();
  const q = useQuery({ queryKey: ["sites"], queryFn: ({ signal }) => fetchSites(signal), staleTime: 5 * 60_000 });
  const sites = (q.data ?? []).filter((s) => s.Name !== "");
  // A remembered site that is no longer configured is dropped, so no page asks for it.
  useEffect(() => {
    if (q.data && site && !sites.some((s) => s.Name === site)) {
      set("");
      // Answers already asked for with it were refused (400 unknown site): ask again.
      void qc.resetQueries({ predicate: (x) => x.queryKey[0] !== "sites" });
    }
  }, [q.data, site, sites, qc]);
  const setSite = (s: string) => {
    if (s === getSite()) return;
    set(s);
    // Query keys do not name the site: every answer is asked for again.
    void qc.resetQueries({ predicate: (x) => x.queryKey[0] !== "sites" });
  };
  return { site, setSite, sites };
}

async function fetchSites(signal?: AbortSignal): Promise<SiteInfo[]> {
  const r = await fetch("/api/sites", { signal, headers: { Accept: "application/json" } });
  if (!r.ok) return []; // an older API without sites: no picker
  return ((await r.json()) as SitesResp).Sites ?? [];
}

// fabricValue names fabric side ("A" or "B") for /api/impact: each site has
// its own fabrics, so with a site chosen it is that site's ("maof/A").
export function fabricValue(side: string): string {
  const s = getSite();
  return s ? `${s}/${side}` : side;
}

// fabricName reads an impact fabric value: "maof/A" is "A at maof".
export function fabricName(v: string): string {
  const i = v.lastIndexOf("/");
  return i < 0 ? v : `${v.slice(i + 1)} at ${v.slice(0, i)}`;
}
