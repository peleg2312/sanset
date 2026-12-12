import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { api, arrayLabel, enc, fmtTime, srcName, type Freshness } from "../api";
import { foldStale, type StaleLine } from "../stalefold";
import { ageText, lateVCLines, staleSourceLine } from "../stalelate";

/** One cached /api/freshness answer, polled every minute by the layout and any page that shows a note. */
export function useFreshness() {
  return useQuery({ queryKey: ["freshness"], queryFn: ({ signal }) => api<Freshness>("/api/freshness", signal), refetchInterval: 60_000, staleTime: 50_000, retry: false });
}

export { ageText };

// 24-hour local time in English digits, whatever the browser language (fmtTime).
const hhmm = (t: number) => fmtTime(t * 1000);

export type StaleScope = {
  /** Source types whose numbers the page shows: aria, unisphere, mds, powerflex, openshift. */
  types: string[];
  /** PowerMax arrays on the page; left out: every array of a stale Unisphere. */
  arrays?: string[];
  /** PowerFlex systems on the page; left out: every system. */
  systems?: string[];
  /** MDS switches on the page; left out: every switch. */
  switches?: string[];
  /** vCenters of the VMs on the page; left out: every vCenter. A stale Aria counts only for the vCenters it reports. */
  vcs?: string[];
};

/** The stale lines for a page's scope (pure, for tests and the note). */
export function staleLines(f: Freshness | undefined, sc: StaleScope): StaleLine[] {
  if (!f) return [];
  const out: StaleLine[] = [];
  for (const s of f.Sources) {
    // A failing source within its stale limit (OpenShift: 3 h) is named too: its data is not being refreshed.
    if (!(s.Stale || s.Failing) || !sc.types.includes(s.Type)) continue;
    let objs = s.Covers ?? [];
    // An array that streams its own numbers is judged by its stream, not by its late Unisphere.
    if (s.Type === "unisphere" && sc.arrays) objs = [...new Set(sc.arrays)].filter((a) => f.Arrays[a] === s.Name && f.Streams?.[a] == null).sort();
    if (s.Type === "powerflex" && sc.systems) objs = [...new Set(sc.systems)].filter((x) => f.PowerFlex[x] === s.Name).sort();
    if ((s.Type === "unisphere" && sc.arrays) || (s.Type === "powerflex" && sc.systems)) {
      if (!objs.length) continue;
    }
    if (s.Type === "mds" && sc.switches && !sc.switches.includes(s.Name)) continue;
    // An Aria whose vCenters are known: only pages with VMs of those vCenters.
    // An Aria whose every vCenter is fed by a vcenter source now: no VM's numbers come from it.
    if (s.Type === "aria" && sc.vcs && (objs.length || s.ByVCenter?.length)) {
      objs = [...new Set(sc.vcs)].filter((v) => f.Aria?.[v] === s.Name).sort();
      if (!objs.length) continue;
    }
    if (s.Type === "aria" && !objs.length && s.ByVCenter?.length) continue;
    out.push({ key: `${s.Type}/${s.Name}`, type: s.Type, age: s.AgeSeconds ?? null, ...staleSourceLine(s, objs, arrayLabel, srcName, hhmm) });
  }
  out.push(...lateVCLines(f, sc.types, sc.vcs));
  return out;
}

/** A short line per stale source whose numbers the page shows; nothing when all are fresh. */
export function StaleNote(sc: StaleScope) {
  const f = useFreshness();
  const lines = foldStale(staleLines(f.data, sc), ageText);
  if (!lines.length) return null;
  return (
    <div className="stale-note" role="status">
      {lines.map((l) => (
        <span key={l.key} title={l.detail}>
          <b>{l.age == null ? "Not collected:" : "Stale:"}</b> {l.text}. <Link to={l.type ? `/sources?open=${enc(l.type)}` : "/sources"}>Sources</Link>
        </span>
      ))}
    </div>
  );
}
