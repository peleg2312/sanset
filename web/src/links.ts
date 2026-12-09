// Small link helpers shared by pages, kept free of React so web/test can run them.

/**
 * The switch page tab a URL opens. Old links and bookmarks from before the tabs (PR 204) opened the
 * daily config diff with "#config" (and a day as ?cfg=); it is in the Changes tab now, so those land
 * there instead of on Ports. ?tab=config is the same tab.
 */
export function switchTab(tab: string, cfg: string, hash: string, tabs: readonly string[]): string {
  if (tab === "config") return "changes";
  if (tab && tab !== "ports" && tabs.includes(tab)) return tab;
  if (cfg || hash === "#config") return "changes";
  return tabs.includes(tab) ? tab : "ports";
}

/**
 * The filters a hub tab carries to its sibling pages: the array (Heatmap, Neighbours, Replication) and the
 * fabric and switch (Fabrics, Congestion, Optics, Switch health). Looking at one array or switch and
 * opening the next tab kept nothing, so the next page showed the whole SAN again.
 */
export function hubKeep(search: string): string {
  const from = new URLSearchParams(search);
  const to = new URLSearchParams();
  for (const k of ["array", "fabric", "sw"]) {
    const v = from.get(k);
    if (v) to.set(k, v);
  }
  const s = to.toString();
  return s ? `?${s}` : "";
}

/**
 * A compute cluster's name as a list shows it: "Cluster01", or "Cluster01 (vc-02)" when the same name is in the list
 * from another vCenter too (default names like "Cluster01" or "PROD" repeat in every vCenter). "" is "no cluster".
 */
export function clusterLabel(c: { VC?: string; Cluster: string }, all: readonly { VC?: string; Cluster: string }[]): string {
  const name = c.Cluster || "no cluster";
  const twin = c.VC && all.some((o) => o.Cluster === c.Cluster && (o.VC ?? "") !== c.VC);
  return twin ? `${name} (${c.VC})` : name;
}

/** A stable list key for a cluster: vCenter and name (names repeat across vCenters). */
export const clusterKey = (c: { VC?: string; Cluster: string }) => `${c.VC ?? ""}\u0000${c.Cluster}`;
