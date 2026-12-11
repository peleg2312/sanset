// The NOC wall screen (/wall, docs/themes.md): what the URL asks for and how each tile reads.
// Pure functions: web/test/wall.test.ts.

export const wallPanels = ["problems", "slow", "sources", "fabric", "capacity"] as const;
export type WallPanel = (typeof wallPanels)[number];
export type Tone = "crit" | "warn" | "ok" | "none";

export type WallParams = { cycle: number; panels: WallPanel[]; theme: "light" | "dark" };

/** ?cycle=30&panels=problems,slow&theme=light. Cycle 10-600 s (0 holds the first panel); unknown panels are left out. */
export function wallParams(search: string): WallParams {
  const q = new URLSearchParams(search);
  const raw = q.get("cycle");
  let cycle = raw === null || raw.trim() === "" ? 30 : Math.round(Number(raw));
  if (!Number.isFinite(cycle)) cycle = 30;
  if (cycle !== 0) cycle = Math.max(10, Math.min(600, cycle));
  const asked = (q.get("panels") ?? "").split(",").map((p) => p.trim().toLowerCase()).filter(Boolean);
  const panels = asked.filter((p, i): p is WallPanel => (wallPanels as readonly string[]).includes(p) && asked.indexOf(p) === i);
  return { cycle, panels: panels.length ? panels : [...wallPanels], theme: q.get("theme") === "light" ? "light" : "dark" };
}

/** The panel shown at a given second: one step every `cycle` seconds, round the list. */
export function panelAt(panels: readonly WallPanel[], cycle: number, elapsedS: number): number {
  if (panels.length <= 1 || cycle <= 0) return 0;
  return Math.floor(Math.max(0, elapsedS) / cycle) % panels.length;
}

/** A count's colour: unknown is grey (never green), zero is green. */
export function countTone(n: number | null | undefined, bad: "crit" | "warn" = "crit"): Tone {
  if (n == null || Number.isNaN(n)) return "none";
  return n > 0 ? bad : "ok";
}

/** Capacity runway: red under 30 days, amber under 90 (the capacity page's own steps). */
export function runwayTone(days: number | null | undefined): Tone {
  if (days == null) return "none";
  return days < 30 ? "crit" : days < 90 ? "warn" : "ok";
}

/** Days as a wall reads them: "12 d", "5 mo", "2.1 y", "over 5 y". */
export function runwayText(days: number | null | undefined): string {
  if (days == null) return "–";
  if (days < 1) return "today";
  if (days < 60) return `${Math.floor(days)} d`;
  if (days < 365) return `${Math.floor(days / 30)} mo`;
  if (days > 5 * 365) return "over 5 y";
  return `${(days / 365).toFixed(1)} y`;
}

type PoolLike = { Platform: string; Array: string; Name: string; Used: number; Total: number; DaysLeft: number | null; Stale?: boolean };

/** Pools that run out first (full ones on top), at most n. */
export function soonestPools<P extends PoolLike>(pools: readonly P[] | null | undefined, n: number, full = 0.95): P[] {
  const used = (p: P) => (p.Total > 0 ? p.Used / p.Total : 0);
  const rank = (p: P) => (used(p) >= full ? -1 : p.DaysLeft ?? Infinity);
  return [...(pools ?? [])].filter((p) => used(p) >= full || p.DaysLeft != null).sort((a, b) => rank(a) - rank(b) || used(b) - used(a)).slice(0, n);
}
