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
