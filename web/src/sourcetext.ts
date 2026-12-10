// Source status text shared by the Sources page and Settings > Sources. Type imports only, so it runs under plain Node.
import type { Sources, SourceStatus } from "./data/sources";

export function agoText(t: number | null | undefined, now = Date.now()): string {
  if (t == null || t <= 0) return "never";
  const s = Math.max(0, now / 1000 - t);
  if (s < 45) return "just now";
  if (s < 5400) return `${Math.max(1, Math.round(s / 60))} min ago`;
  if (s < 172800) return `${Math.round(s / 3600)} h ago`;
  return `${Math.round(s / 86400)} days ago`;
}

/** Last success as a site-time clock and its age: "14:05 (3 min ago)", "Dec 9 22:10 (17 h ago)", "never". */

/** The interval the collector really runs ("5m, inventory 1h" -> "5 min, inventory 1 h"). */
export function intervalText(w: string | undefined): string {
  const t = (w ?? "").trim();
  const m = /^(?:(\d+)h)?(?:(\d+)m)?(?:(\d+(?:\.\d+)?)s)?$/.exec(t);
  if (!t || !m || (!m[1] && !m[2] && !m[3])) return t;
  const parts: string[] = [];
  if (m[1] && m[1] !== "0") parts.push(`${m[1]} h`);
  if (m[2] && m[2] !== "0") parts.push(`${m[2]} min`);
  if (m[3] && Number(m[3]) !== 0) parts.push(`${Number(m[3])} s`);
  return parts.join(" ") || "0 s";
}

/** The status row of a configured source: by its name. */
export function statusByName(d: Sources | undefined): Map<string, SourceStatus> {
  return new Map((d?.Sources ?? []).map((x) => [x.Name, x] as const));
}

/** One name per source type, used by the Sources page and Settings > Sources alike. */
export const SOURCE_TYPES: Record<string, string> = {
  aria: "Aria Operations", unisphere: "Unisphere for PowerMax", mds: "Cisco MDS", powerflex: "PowerFlex",
  openshift: "OpenShift", ucs: "UCS Central", kuparashit: "vCenter inventory (kuparashit)", vast: "VAST Data (VMS)",
  "ontap-rest": "NetApp (cluster, Unified Manager or Console)",
  vcenter: "vCenter",
};
