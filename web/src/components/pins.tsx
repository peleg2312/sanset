import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, num } from "../api";

// ---- "My lists": Ask tables pinned to Home, per browser ----

export type Pinned = { Title: string; List: "vms" | "luns" | "pvs" | "reclaim"; API: string; Open: string };
const PINS = "sanset.mylists";

export function loadPins(): Pinned[] {
  try {
    const v = JSON.parse(localStorage.getItem(PINS) ?? "[]");
    // Only SANset's own list APIs: a pin is a URL the page will fetch.
    return Array.isArray(v) ? v.filter((p): p is Pinned => p && typeof p.API === "string" && /^\/api\/(vms|luns|ocp\/pvs|reclaim)(\?|$)/.test(p.API) && typeof p.Open === "string" && p.Open.startsWith("/")).slice(0, 12) : [];
  } catch {
    return [];
  }
}
export function savePins(p: Pinned[]) {
  try {
    localStorage.setItem(PINS, JSON.stringify(p.slice(0, 12)));
  } catch {
    /* storage off: no pins */
  }
}

/** One pinned list on Home: its live count and a link to the list. */
export function PinnedRow({ p, onRemove }: { p: Pinned; onRemove: () => void }) {
  const sep = p.API.includes("?") ? "&" : "?";
  const q = useQuery({ queryKey: ["pin", p.API], queryFn: ({ signal }) => api<{ Total: number }>(`${p.API}${sep}limit=1`, signal), retry: false, staleTime: 60_000 });
  return (
    <li>
      <span className="hm-pt"><Link to={p.Open}>{p.Title}</Link></span>
      <b className="hm-r">{q.data ? num(q.data.Total) : q.isError ? "?" : "…"}</b>
      <button type="button" className="linkish ask-unpin" onClick={onRemove} aria-label={`Unpin ${p.Title}`} title="Remove from My lists">×</button>
    </li>
  );
}
