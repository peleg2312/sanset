// The stale note on a page: when many sources of one type are stale at once
// (a collector or VictoriaMetrics outage: 20 PowerFlex systems, 5 Unisphere
// servers), one line per source filled the first screen of every page. More
// than two lines of one type fold into one; each source stays in the tooltip.
// Aria lines are left apart: few Aria sources, and its late-vCenter lines
// name vCenters, not sources.

/** age: seconds since the newest numbers; null when the source never answered (no numbers, not "0 min old"). */
export type StaleLine = { key: string; type: string; text: string; detail: string; age: number | null };

const kindName: Record<string, string> = { aria: "Aria", unisphere: "Unisphere", powerflex: "PowerFlex", mds: "MDS switch", openshift: "OpenShift" };

export function foldStale(lines: StaleLine[], ageText: (sec: number) => string, max = 2): StaleLine[] {
  const byType = new Map<string, StaleLine[]>();
  for (const l of lines) byType.set(l.type, [...(byType.get(l.type) ?? []), l]);
  const out: StaleLine[] = [];
  for (const [type, ls] of byType) {
    if (ls.length <= max || type === "aria") {
      out.push(...ls);
      continue;
    }
    const ages = ls.map((l) => l.age).filter((a): a is number => a != null);
    const lo = Math.min(...ages), hi = Math.max(...ages);
    const none = ls.length - ages.length;
    const age = !ages.length ? "no numbers yet"
      : `numbers ${ageText(lo) === ageText(hi) ? `${ageText(hi)} old` : `up to ${ageText(hi)} old`}${none ? `, ${none} with none yet` : ""}`;
    out.push({ key: `${type}/*`, type, age: ages.length ? hi : null, text: `${ls.length} ${kindName[type] ?? type} sources, ${age}`, detail: ls.map((l) => `${l.text}. ${l.detail}`).join("\n") });
  }
  return out;
}
