// Page text that names only what the site has: no "SnapMirror" or "aggregate" on a site without NetApp,
// no "SRDF" without PowerMax, no "ISL" without MDS switches.

const list = (xs: string[], and = "and"): string => (xs.length < 2 ? xs.join("") : `${xs.slice(0, -1).join(", ")} ${and} ${xs[xs.length - 1]}`);

/** The line under the Replication title. */
export function replicationPurpose(pmax: boolean, netapp: boolean): string {
  const sync = [pmax && "SRDF", netapp && "SnapMirror"].filter(Boolean) as string[];
  return sync.length
    ? `Is ${list(sync)} in sync, are snapshots piling up, and what has no copy at all?`
    : "Are snapshots piling up, and what has no copy at all?";
}

/** What "No copy at all" means here. */
export function noCopyText(pmax: boolean, netapp: boolean): string {
  const kinds = [...(pmax ? ["SRDF", "SnapVX"] : []), ...(netapp ? ["SnapMirror"] : []), "snapshots", "snapshot policy"];
  return `No ${list(kinds, "or")}.`;
}

/** Noisy neighbours with nothing busy. */
export function neighboursQuiet(has: { powermax: boolean; powerflex: boolean; netapp: boolean; mds: boolean }): string {
  const kinds = [...(has.powermax ? ["port", "director"] : []), ...(has.powerflex ? ["pool"] : []), ...(has.netapp ? ["aggregate"] : []), ...(has.mds ? ["ISL"] : [])];
  return kinds.length ? `Nothing to do. No shared ${list(kinds, "or")} is busy and slowing others.` : "Nothing to do. Nothing shared is busy and slowing others.";
}

/** Kinds whose numbers say how fast storage answers (VMs, arrays, switch flows). */
type Kinds = { Aria?: boolean; PowerMax?: boolean; PowerFlex?: boolean; NetApp?: boolean; MDS?: boolean; UCS?: boolean; VMware?: boolean };

/** True when the site is known and no source measures latency (kuparashit, UCS or OpenShift only): no "All normal". */
export function noLatency(p: Kinds | undefined): boolean {
  return !!p && !(p.Aria || p.PowerMax || p.PowerFlex || p.NetApp || p.MDS);
}

/** Replication with no problem: "all healthy" only when something was checked. */
export function replicationQuiet(pmax: boolean, netapp: boolean, checked: number): { head: string; body: string } {
  if (!checked) return { head: "nothing read", body: `No ${list([pmax && "SRDF pair", netapp && "SnapMirror relationship", "snapshot"].filter(Boolean) as string[], "or")} read yet.` };
  return { head: "all healthy", body: `All in sync. Every ${list([pmax && "SRDF pair", netapp && "SnapMirror"].filter(Boolean) as string[])} is healthy and on time.` };
}

/** Advisories "what SANset can match": a product row only where the site has its source. */
export function coverageShown(product: string, p: Kinds | undefined): boolean {
  const need: Record<string, keyof Kinds> = { powermax: "PowerMax", ontap: "NetApp", mds: "MDS", powerflex: "PowerFlex", ucs: "UCS", esxi: "VMware", hba: "VMware" };
  return !p || !need[product] || !!p[need[product]];
}

/**
 * A picked site that holds nothing (no vCenter, array, switch, PowerFlex, NetApp, UCS or OpenShift matches its
 * rules): every page would show zeros and empty lists as if the site were fine. One plain line says why instead.
 */
export function emptySiteNote(s: { Name: string; VCenters: number; Hosts: number; VMs: number; LUNs: number; Arrays: number; ONTAP: number; PowerFlex: number; Switches: number; OCP: number; UCS: number } | undefined): string {
  if (!s || !s.Name) return "";
  const n = s.VCenters + s.Hosts + s.VMs + s.LUNs + s.Arrays + s.ONTAP + s.PowerFlex + s.Switches + s.OCP + s.UCS;
  return n ? "" : `Nothing is collected for site ${s.Name}: no vCenter, array or switch SANset reads matches its rules, so every page shows it empty. Add its sources, or fix its match list in Settings, Sites.`;
}
