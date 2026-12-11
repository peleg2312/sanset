// FPIN notices the PowerMax arrays logged (Unisphere 10.5 REST, docs/powermax-105.md): the host page's cell. Pure (web/test).

export type FPINRow = {
  Array: string; Instance: string; Type: string; WWN: string; DetectingWWN?: string; Port?: string;
  Count: number; Last: string; VC?: string; Host?: string; Fabric?: string; Switch?: string; SwitchPort?: string;
};

export const fpinTypeText: Record<string, string> = {
  congestion: "congestion",
  "peer-congestion": "peer congestion",
  "link-integrity": "link integrity",
  delivery: "delivery disruption",
};

/** One short cell text for the notices about one HBA, "" when none. */
export function fpinCell(rows: FPINRow[] | undefined, wwpn: string): { text: string; title: string; crit: boolean } | null {
  const mine = (rows ?? []).filter((r) => r.WWN.toLowerCase() === wwpn.toLowerCase());
  if (!mine.length) return null;
  const n = mine.reduce((s, r) => s + r.Count, 0);
  const cong = mine.filter((r) => r.Type === "congestion" || r.Type === "peer-congestion").reduce((s, r) => s + r.Count, 0);
  const title = mine.map((r) => `${r.Count} ${fpinTypeText[r.Type] ?? r.Type} notice${r.Count === 1 ? "" : "s"}, last ${r.Last.slice(11, 16)} UTC, array ${r.Array}${r.Port ? ` port ${r.Port}` : ""}`).join("\n");
  return { text: `FPIN ×${n}`, title: `The fabric sent the array FPIN notices about this HBA in 24 h (Unisphere 10.5):\n${title}`, crit: cong >= 10 };
}
