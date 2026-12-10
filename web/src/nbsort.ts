// Noisy neighbours sort keys. A "%" stress (director, aggregate, ISL) has no normal, so it ranks by its own load;
// a latency stress ranks by its times-normal. Both were NaN before (no normal), so "Most stressed" did nothing.
import type { Resource } from "./data/perf";

export function stressRank(r: Pick<Resource, "Stress">): number {
  const s = r.Stress;
  if (!s) return NaN;
  if (s.Unit === "%") return s.Now / 100;
  return s.Normal > 0 ? s.Now / s.Normal : NaN;
}

/** Default order: most slowed first, then the most stressed (ties used to fall back to the API order). */
export function worstRank(r: Pick<Resource, "Stress" | "VictimsTotal">): number {
  const x = stressRank(r);
  return r.VictimsTotal * 1000 + (Number.isNaN(x) ? 0 : Math.min(x, 999));
}
