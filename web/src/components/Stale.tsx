import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { api, arrayLabel, enc, srcName, type Freshness, type SourceAge } from "../api";

/** One cached /api/freshness answer, polled every minute by the layout and any page that shows a note. */
export function useFreshness() {
  return useQuery({ queryKey: ["freshness"], queryFn: ({ signal }) => api<Freshness>("/api/freshness", signal), refetchInterval: 60_000, staleTime: 50_000, retry: false });
}

export function ageText(sec: number): string {
  const m = sec / 60;
  if (m < 90) return `${Math.round(m)} min`;
  if (m < 48 * 60) return `${Math.round(m / 60)} h`;
  return `${Math.round(m / 1440)} days`;
}

// One formatter, built once: toLocaleTimeString with options builds a new one per call.
const hhmmFmt = new Intl.DateTimeFormat(undefined, { hour: "2-digit", minute: "2-digit", hour12: false });
const hhmm = (t: number) => hhmmFmt.format(new Date(t * 1000));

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
  return { text: `${subj}, numbers ${ageText(s.AgeSeconds ?? 0)} old${own}`, detail: `${list}${when}` };
}

/** The stale lines for a page's scope (pure, for tests and the note). */
export function staleLines(f: Freshness | undefined, sc: StaleScope): { key: string; type: string; text: string; detail: string }[] {
  if (!f) return [];
  const out: { key: string; type: string; text: string; detail: string }[] = [];
  for (const s of f.Sources) {
    if (!s.Stale || !sc.types.includes(s.Type)) continue;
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
    out.push({ key: `${s.Type}/${s.Name}`, type: s.Type, ...line(s, objs) });
  }
  return out;
}

/** A short line per stale source whose numbers the page shows; nothing when all are fresh. */
export function StaleNote(sc: StaleScope) {
  const f = useFreshness();
  const lines = staleLines(f.data, sc);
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
