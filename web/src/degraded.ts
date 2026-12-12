// "Already degraded": a host already one failure from losing storage, shown on the host and VM pages
// (api topology/degraded.go). Pure helpers (type imports only, so node tests load them): test/degraded.test.ts.
import type { HostDegraded, PathCount } from "./data/inventory";

/** Where to look for a down HBA: the MDS port it logs in on, else its UCS fabric interconnect. */
export type DegradedTarget = { label: string; sw: string; port: string } | { label: string; domain: string; side: string };

/** Up to two places to look, one per port or FI. */
export function degradedTargets(d: HostDegraded | null | undefined): DegradedTarget[] {
  const out: DegradedTarget[] = [];
  for (const x of (d?.Down ?? []).slice(0, 2)) {
    const t: DegradedTarget | null = x.Switch && x.Port ? { label: `${x.Switch} ${x.Port}`, sw: x.Switch, port: x.Port }
      : x.UCSDomain && x.FISide ? { label: `FI ${x.UCSDomain}/${x.FISide}`, domain: x.UCSDomain, side: x.FISide } : null;
    if (t && !out.some((o) => o.label === t.label)) out.push(t);
  }
  return out;
}

/** The VM's LUNs down to one live path (not none: the disks table already shows those as lost). */
export function onePathLUNs(counts: PathCount[] | null | undefined): string[] {
  return (counts ?? []).filter((c) => c.Live === 1).map((c) => c.NAA);
}

/** "2 of its LUNs have one path left: a, b" ("" for none); names at most 3 (names: already shortened). */
export function onePathText(names: string[]): string {
  if (!names.length) return "";
  const list = names.slice(0, 3).join(", ") + (names.length > 3 ? ` and ${names.length - 3} more` : "");
  return names.length === 1 ? `1 of its LUNs has one path left: ${list}` : `${names.length} of its LUNs have one path left: ${list}`;
}
