import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { api, arrayLabel, enc, fmtTime, srcName, type Freshness, type SourceAge } from "../api";
import { foldStale, type StaleLine } from "../stalefold";
import { ageText, lateVCLines } from "../stalelate";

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

// One short line: what, how old, which source. The full object list and last answer time go to the tooltip.
function line(s: SourceAge, objs: string[]): { text: string; detail: string } {
  const many = (n: number, one: string, kind: string) => (n === 1 ? one : n > 1 ? `${n} ${kind}` : "");
  const subj = s.Type === "unisphere" ? (many(objs.length, `PowerMax ${arrayLabel(objs[0] ?? "")}`, "PowerMax arrays") || "PowerMax")
    : s.Type === "powerflex" ? (many(objs.length, `PowerFlex ${objs[0]}`, "PowerFlex systems") || "PowerFlex")
      : s.Type === "mds" ? `Switch ${s.Name}`
        : s.Type === "aria" ? `VM latency and IOPS${objs.length === 1 ? ` in ${objs[0]}` : objs.length > 1 ? ` in ${objs.length} vCenters` : ""}`
          : s.Type === "openshift" ? `OpenShift ${s.Name}` : `${s.Label} ${srcName(s.Name)}`;
  const own = s.Type === "mds" || s.Type === "openshift" ? "" : ` (${srcName(s.Name)})`;
  const list = objs.length > 1 ? `${objs.map(arrayLabel).join(", ")}. ` : "";
  const when = s.LastSuccess ? `${s.Label} ${srcName(s.Name)} last answered ${hhmm(s.LastSuccess)}` : `${s.Label} ${srcName(s.Name)} has not answered yet`;
  // Never answered: there are no numbers to be old ("numbers 0 min old" said the opposite).
  const age = s.AgeSeconds == null ? "no numbers yet" : `numbers ${ageText(s.AgeSeconds)} old`
    + (!s.Stale && s.Failing ? ", not refreshing" : "");
  // Why it is not answering, from the source's last error (connection refused, 401...).
  const why = s.Reason ? `: ${s.Reason}` : "";
  return { text: `${subj}, ${age}${own}${why}`, detail: `${list}${when}${why}` };
}

/** The stale lines for a page's scope (pure, for tests and the note). */
export function staleLines(f: Freshness | undefined, sc: StaleScope): StaleLine[] {
  if (!f) return [];
  const out: StaleLine[] = [];
  for (const s of f.Sources) {
    // A failing source within its stale limit (OpenShift: 3 h) is named too: its data is not being refreshed.
    if (!(s.Stale || s.Failing) || !sc.types.includes(s.Type)) continue;
    let objs = s.Covers ?? [];
    if (s.Type === "unisphere" && sc.arrays) objs = [...new Set(sc.arrays)].filter((a) => f.Arrays[a] === s.Name).sort();
    if (s.Type === "powerflex" && sc.systems) objs = [...new Set(sc.systems)].filter((x) => f.PowerFlex[x] === s.Name).sort();
    if ((s.Type === "unisphere" && sc.arrays) || (s.Type === "powerflex" && sc.systems)) {
      if (!objs.length) continue;
    }
    if (s.Type === "mds" && sc.switches && !sc.switches.includes(s.Name)) continue;
    // An Aria whose vCenters are known: only pages with VMs of those vCenters.
    if (s.Type === "aria" && sc.vcs && objs.length) {
      objs = [...new Set(sc.vcs)].filter((v) => f.Aria?.[v] === s.Name).sort();
      if (!objs.length) continue;
    }
    out.push({ key: `${s.Type}/${s.Name}`, type: s.Type, age: s.AgeSeconds ?? 0, ...line(s, objs) });
  }
  out.push(...lateVCLines(f, sc.types, sc.vcs).map((l) => ({ ...l, age: 0 })));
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
          <b>Stale:</b> {l.text}. <Link to={`/sources?open=${enc(l.type)}`}>Sources</Link>
        </span>
      ))}
    </div>
  );
}
