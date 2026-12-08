// The "Odd one out" panel's line when nothing stands out: name only the peer kinds SANset compared
// (and whose source the site has), never "every SDS is in line" on a site with no PowerFlex.
import type { Present } from "./api";

const kinds: [kind: string[], label: string, need: keyof Present][] = [
  [["host-storage"], "host", "VMware"],
  [["fe-port"], "front-end port", "PowerMax"],
  [["sds"], "SDS", "PowerFlex"],
  [["hba-crc", "hba-util"], "HBA", "VMware"],
  [["pc-member"], "port-channel member", "MDS"],
];

/** "Every host, front-end port and HBA is in line with its peers.", or a plain line when nothing was compared. */
export function inLineText(checked: Record<string, number> | undefined, present?: Present): string {
  const n = kinds.filter(([ks, , need]) => (!present || present[need]) && ks.some((k) => (checked?.[k] ?? 0) > 0)).map(([, l]) => l);
  if (n.length === 0) return "No peer groups to compare yet.";
  const list = n.length === 1 ? n[0] : `${n.slice(0, -1).join(", ")} and ${n[n.length - 1]}`;
  return `Every ${list} is in line with its peers.`;
}
