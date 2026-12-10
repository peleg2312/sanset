import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { api, type Present, type Summary } from "../api";
import { Purpose } from "./Purpose";

// Which kinds of source the site has (server: internal/api/present.go). One mechanism for every page:
// what is not there is hidden (menu entries, tiles, filters) or said in one short line, never shown as
// zeros or "all healthy".

export type Need = keyof Present;

/** The site's source kinds, from the cached /api/summary; undefined until known (show everything). */
export function usePresent(): Present | undefined {
  const q = useQuery({ queryKey: ["summary"], queryFn: ({ signal }) => api<Summary>("/api/summary", signal), refetchInterval: 60_000 });
  return q.data?.Present;
}

/** True when p has any of needs (no needs, or p not known yet: true). */
export function has(p: Present | undefined, needs?: readonly Need[]): boolean {
  if (!p || !needs || needs.length === 0) return true;
  return needs.some((n) => p[n]);
}

/** True when the site has no source at all (fresh install). */
export function nothing(p: Present | undefined): boolean {
  return !!p && !Object.values(p).some(Boolean);
}

export const storage: readonly Need[] = ["PowerMax", "PowerFlex", "NetApp"];

/** Plain names of what a page needs, for its one-line note. */
const names: Record<Need, string> = {
  VMware: "vCenter (kuparashit)", Aria: "Aria", PowerMax: "PowerMax (Unisphere)", PowerFlex: "PowerFlex", NetApp: "NetApp (Harvest)",
  MDS: "MDS switch", UCS: "UCS", OpenShift: "OpenShift cluster",
};

export function missingLine(needs: readonly Need[]): string {
  const n = needs.map((x) => names[x]);
  const list = n.length <= 1 ? n.join("") : `${n.slice(0, -1).join(", ")} or ${n[n.length - 1]}`;
  return `No ${list} configured.`;
}

/** The whole page when the site has none of what it needs: title, purpose and one line. */
export function NotConfigured({ title, needs }: { title: string; needs: readonly Need[] }) {
  return (
    <>
      <div className="st-head"><div><h1>{title}</h1><Purpose /></div></div>
      <section className="pn"><p className="pb">{missingLine(needs)} Add one in <Link to="/settings">Settings</Link>, Sources.</p></section>
    </>
  );
}

// Platform keys the pages use for filters and tiles, and the kind each needs.
const platformNeed: Record<string, Need> = {
  powermax: "PowerMax", pmax: "PowerMax", "pmax-pool": "PowerMax", sg: "PowerMax", fe: "PowerMax", srdf: "PowerMax",
  powerflex: "PowerFlex", pflex: "PowerFlex", pool: "PowerFlex",
  ontap: "NetApp", ontap_lun: "NetApp", netapp: "NetApp", aggr: "NetApp", snapmirror: "NetApp",
  switch: "MDS", isl: "MDS", mds: "MDS",
  openshift: "OpenShift", ocp: "OpenShift", pv: "OpenShift",
  host: "VMware", vmware: "VMware",
};

/** False only when p is known and lacks the kind a platform key needs ("" and unknown keys: true). */
export function hasPlatform(p: Present | undefined, key: string): boolean {
  const n = platformNeed[key];
  return !n || has(p, [n]);
}
