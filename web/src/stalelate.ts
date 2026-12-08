// Aria answers, but one of its vCenter adapters stopped collecting (password,
// certificate, remote collector down): that vCenter's VM numbers grow old
// while the Aria source itself looks fine. The server lists such vCenters per
// Aria source (SourceAge.LateVCs, vCenter -> age in seconds).
import type { Freshness } from "./api";

export function ageText(sec: number): string {
  const m = sec / 60;
  if (m < 90) return `${Math.round(m)} min`;
  if (m < 48 * 60) return `${Math.round(m / 60)} h`;
  return `${Math.round(m / 1440)} days`;
}

/** " Its numbers are 21 min old." for a stale source; "" when it never answered (no numbers, not "0 min old"). */
export function numbersAge(sec: number | null | undefined): string {
  return sec == null ? "" : ` Its numbers are ${ageText(sec)} old.`;
}

/** One line per late vCenter of a fresh Aria, for the page's vCenters (vcs; left out: all). */
export function lateVCLines(f: Freshness | undefined, types: string[], vcs?: string[]): { key: string; type: string; text: string; detail: string }[] {
  if (!f || !types.includes("aria")) return [];
  const want = vcs ? new Set(vcs) : null;
  const out: { key: string; type: string; text: string; detail: string }[] = [];
  for (const s of f.Sources) {
    if (s.Type !== "aria" || s.Stale || !s.LateVCs) continue;
    for (const vc of Object.keys(s.LateVCs).sort()) {
      if (want && !want.has(vc)) continue;
      out.push({
        key: `aria/${s.Name}/${vc}`, type: "aria",
        text: `VM latency and IOPS in ${vc}, numbers ${ageText(s.LateVCs[vc])} old (${s.Name} gets none from this vCenter)`,
        detail: `Aria ${s.Name} answers, but has no new numbers for ${vc}. Check its vCenter adapter in Aria.`,
      });
    }
  }
  return out;
}
