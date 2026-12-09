// The stale note on a page: when many sources of one type are stale at once
// (a collector or VictoriaMetrics outage: 20 PowerFlex systems, 5 Unisphere
// servers), one line per source filled the first screen of every page. More
// than two lines of one type fold into one; each source stays in the tooltip.
// Aria lines are left apart: few Aria sources, and its late-vCenter lines
// name vCenters, not sources.

export type StaleLine = { key: string; type: string; text: string; detail: string; age: number;
  /** The source never answered: no numbers at all (not "0 min old"). */
  never?: boolean };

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
    // Sources that never answered have no age: counted apart, never folded in as "0 min old".
    const never = ls.filter((l) => l.never).length;
    const ages = ls.filter((l) => !l.never).map((l) => l.age);
    const lo = Math.min(...ages), hi = Math.max(...ages);
    const age = !ages.length ? "" : ageText(lo) === ageText(hi) ? `numbers ${ageText(hi)} old` : `numbers up to ${ageText(hi)} old`;
    const nv = never === ls.length ? "none has answered yet" : never ? `${never} never answered` : "";
    out.push({ key: `${type}/*`, type, age: ages.length ? hi : 0, never: never === ls.length, text: `${ls.length} ${kindName[type] ?? type} sources, ${[age, nv].filter(Boolean).join(", ")}`, detail: ls.map((l) => `${l.text}. ${l.detail}`).join("\n") });
  }
  return out;
}
