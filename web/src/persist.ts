// Keeps the last answers of the estate-wide queries (Home, the menu badges,
// the report) in localStorage, so a reload or the next visit draws them at
// once while fresh ones load in the background (stale-while-revalidate, as
// TanStack Query's persistQueryClient does, without the extra packages).
// Only these small, slow answers are kept, for at most 12 hours, and never
// across a sign-out or a new build.
import type { QueryClient } from "@tanstack/react-query";
import { getSite } from "./site";

// Never the upgrade status or settings: they must be live (SettingsUpgrade.tsx).
const kept = new Set(["summary", "estate", "sources", "insights", "problems", "freshness", "capacity", "changes", "report", "fabric", "estate-slow", "counts"]);
// The slow-VM list filtered by the API (["estate-slow", params]) is left out: only the plain answer is kept.
const keep = (k: readonly unknown[]) => kept.has(String(k[0])) && !(k[0] === "estate-slow" && k.length > 1);
const maxAge = 12 * 3600_000;
const maxBytes = 2_000_000; // stay well inside localStorage's ~5 MB

type Entry = { k: unknown[]; d: unknown; t: number };

function storageKey(): string {
  // A new build may change the answers' shape: its own key (the entry script's hashed name).
  const build = (document.querySelector('script[type="module"][src]') as HTMLScriptElement | null)?.src.split("/").pop() ?? "";
  // and its own per site picked (docs/sites.md): Home at one site is not Home at another.
  return `sanset.answers.${location.pathname.split("/").slice(0, 3).join("/")}.${build}.${getSite()}`;
}

export function forgetAnswers() {
  try {
    for (const k of Object.keys(localStorage)) if (k.startsWith("sanset.answers.")) localStorage.removeItem(k);
  } catch {
    /* storage blocked */
  }
}

export function persistAnswers(qc: QueryClient) {
  const key = storageKey();
  try {
    for (const k of Object.keys(localStorage)) if (k.startsWith("sanset.answers.") && k !== key) localStorage.removeItem(k);
    const raw = localStorage.getItem(key);
    if (raw) {
      const now = Date.now();
      for (const e of JSON.parse(raw) as Entry[]) {
        // Restored as already stale: shown at once, and asked for again on first use.
        if (now - e.t < maxAge && qc.getQueryData(e.k) === undefined) qc.setQueryData(e.k, e.d, { updatedAt: e.t });
      }
    }
  } catch {
    /* storage blocked or bad entry: start empty */
  }
  let timer: ReturnType<typeof setTimeout> | null = null;
  const save = () => {
    timer = null;
    const out: Entry[] = [];
    for (const q of qc.getQueryCache().getAll()) {
      const k = q.queryKey as unknown[];
      if (q.state.status === "success" && keep(k) && q.state.data !== undefined) out.push({ k, d: q.state.data, t: q.state.dataUpdatedAt });
    }
    try {
      const s = JSON.stringify(out);
      if (s.length < maxBytes) localStorage.setItem(storageKey(), s); // the site may have changed since load
    } catch {
      /* full or blocked: skip */
    }
  };
  qc.getQueryCache().subscribe((ev) => {
    if (ev.type !== "updated" || ev.action.type !== "success" || !keep(ev.query.queryKey)) return;
    if (!timer) timer = setTimeout(() => ("requestIdleCallback" in window ? requestIdleCallback(save, { timeout: 5000 }) : save()), 2000);
  });
  addEventListener("sanset:signed-out", forgetAnswers);
}
