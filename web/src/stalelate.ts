// Aria answers, but one of its vCenter adapters stopped collecting (password,
// certificate, remote collector down): that vCenter's VM numbers grow old
// while the Aria source itself looks fine. The server lists such vCenters per
// Aria source (SourceAge.LateVCs, vCenter -> age in seconds).
import type { Freshness, SourceAge } from "./api";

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
export function lateVCLines(f: Freshness | undefined, types: string[], vcs?: string[]): { key: string; type: string; text: string; detail: string; group: string; age: number }[] {
  if (!f || !types.includes("aria")) return [];
  const want = vcs ? new Set(vcs) : null;
  const out: { key: string; type: string; text: string; detail: string; group: string; age: number }[] = [];
  for (const s of f.Sources) {
    if (s.Type !== "aria" || s.Stale || !s.LateVCs) continue;
    for (const vc of Object.keys(s.LateVCs).sort()) {
      if (want && !want.has(vc)) continue;
      out.push({
        key: `aria/${s.Name}/${vc}`, type: "aria", group: "aria-vc", age: s.LateVCs[vc],
        text: `VM latency and IOPS in ${vc}, numbers ${ageText(s.LateVCs[vc])} old (${s.Name} gets none from this vCenter)`,
        detail: `Aria ${s.Name} answers, but has no new numbers for ${vc}. Check its vCenter adapter in Aria.`,
      });
    }
  }
  return out;
}

/**
 * One stale-note line for a source: what, how old, which source. A source that never answered has no
 * numbers at all: it says "not collected" (never "numbers 0 min old", which read as fresh). One PowerMax
 * is named once ("PowerMax 000120000001", not "PowerMax PowerMax 000120000001").
 */
export function staleSourceLine(
  s: Pick<SourceAge, "Type" | "Name" | "Label" | "LastSuccess" | "AgeSeconds"> & { Note?: string; Reason?: string; Failing?: boolean; Stale?: boolean }, objs: string[],
  label: (array: string) => string, name: (src: string) => string, hhmm: (unix: number) => string,
): { text: string; detail: string; never: boolean } {
  const many = (n: number, one: string, kind: string) => (n === 1 ? one : n > 1 ? `${n} ${kind}` : "");
  const pm = (a: string) => { const l = label(a); return l.startsWith("PowerMax") ? l : `PowerMax ${l}`; };
  const subj = s.Type === "unisphere" ? (many(objs.length, pm(objs[0] ?? ""), "PowerMax arrays") || "PowerMax")
    : s.Type === "powerflex" ? (many(objs.length, `PowerFlex ${objs[0]}`, "PowerFlex systems") || "PowerFlex")
      : s.Type === "mds" ? `Switch ${s.Name}`
        : (s.Type === "aria" || s.Type === "vcenter") ? `VM latency and IOPS${objs.length === 1 ? ` in ${objs[0]}` : objs.length > 1 ? ` in ${objs.length} vCenters` : ""}`
          : s.Type === "openshift" ? `OpenShift ${s.Name}` : `${s.Label} ${name(s.Name)}`;
  const own = s.Type === "mds" || s.Type === "openshift" ? "" : ` (${name(s.Name)})`;
  const list = objs.length > 1 ? `${objs.map(label).join(", ")}. ` : "";
  const never = s.LastSuccess == null || s.AgeSeconds == null;
  const when = s.LastSuccess ? `${s.Label} ${name(s.Name)} last answered ${hhmm(s.LastSuccess)}` : `${s.Label} ${name(s.Name)} has not answered yet: Sources says why`;
  // Why it is not answering, from the source's last error (connection refused, 401...).
  const why = s.Reason ? `: ${s.Reason}` : "";
  const text = (never ? `${subj} (${s.Label} ${name(s.Name)} has never answered)`
    : `${subj}, numbers ${ageText(s.AgeSeconds ?? 0)} old${!s.Stale && s.Failing ? ", not refreshing" : ""}${own}`) + why;
  return { text, detail: `${list}${when}${why}${s.Note ? `. ${s.Note}` : ""}`, never };
}
