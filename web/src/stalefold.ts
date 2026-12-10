// The stale note on a page: when many sources of one type are stale at once
// (a collector or VictoriaMetrics outage: 20 PowerFlex systems, 5 Unisphere
// servers), one line per source filled the first screen of every page. More
// than two lines of one type fold into one; each source stays in the tooltip.
// Aria sources are left apart (few); its late-vCenter lines (group "aria-vc",
// one per vCenter, 14 of them) fold like any other type. After that no more
// than `maxLines` lines show: the kinds past the first ones fold into one
// "and N more sources" line (a site with 4 OpenShift clusters, 5 Unispheres
// and 12 switches all failing reads 3 lines, not 3 + 7).

/** age: seconds since the newest numbers; null when the source never answered (no numbers, not "0 min old"). */
export type StaleLine = { key: string; type: string; text: string; detail: string; age: number | null; group?: string };

const kindName: Record<string, string> = { aria: "Aria", "aria-vc": "Aria vCenter", unisphere: "Unisphere", powerflex: "PowerFlex", mds: "MDS switch", openshift: "OpenShift", kuparashit: "vCenter export", ucs: "UCS", vcenter: "vCenter", vast: "VAST" };

export function foldStale(lines: StaleLine[], ageText: (sec: number) => string, max = 2, maxLines = 3): StaleLine[] {
  const byType = new Map<string, StaleLine[]>();
  for (const l of lines) { const g = l.group ?? l.type; byType.set(g, [...(byType.get(g) ?? []), l]); }
  const out: StaleLine[] = [];
  for (const [group, ls] of byType) {
    const type = ls[0].type;
    if (ls.length <= max || group === "aria") {
      out.push(...ls);
      continue;
    }
    const ages = ls.map((l) => l.age).filter((a): a is number => a != null);
    const lo = Math.min(...ages), hi = Math.max(...ages);
    const none = ls.length - ages.length;
    const age = !ages.length ? "no numbers yet"
      : `numbers ${ageText(lo) === ageText(hi) ? `${ageText(hi)} old` : `up to ${ageText(hi)} old`}${none ? `, ${none} with none yet` : ""}`;
    out.push({ key: `${group}/*`, type, group, age: ages.length ? hi : null, text: `${ls.length} ${kindName[group] ?? type} ${group === "aria-vc" ? "vCenters" : "sources"}, ${age}`, detail: ls.map((l) => `${l.text}. ${l.detail}`).join("\n") });
  }
  if (out.length <= maxLines) return out;
  // Too many kinds at once: keep the first ones, fold the rest into one line (each stays in the tooltip).
  const keep = out.slice(0, maxLines - 1), rest = out.slice(maxLines - 1);
  const n = rest.reduce((a, l) => a + (l.key.endsWith("/*") ? Number(l.text.split(" ")[0]) || 1 : 1), 0);
  const ages = rest.map((l) => l.age).filter((a): a is number => a != null);
  keep.push({ key: "more/*", type: "", age: ages.length ? Math.max(...ages) : null, text: `${n} more sources in ${rest.length} other kinds (${rest.map((l) => kindName[l.group ?? l.type] ?? l.type).join(", ")})`,
    detail: rest.map((l) => `${l.text}. ${l.detail}`).join("\n") });
  return keep;
}
