// Game days page words (docs/gamedays.md): case previews, grouped answer choices, the game clock, the "busy" answer.
// No imports: node --test loads this file as is (test/gdtext.test.ts).

/** Neutral words for a case's {{vars}} before a VM is picked: the preview must read as a sentence and name nothing. */
const previewWords: Record<string, string> = {
  vm: "the VM",
  host: "its host",
  cluster: "its cluster",
  datastore: "its datastore",
  naa: "its LUN",
  lun: "its LUN",
  device: "its device",
  array: "its array",
  port: "its switch port",
  switch: "its switch",
  fabric: "its fabric",
  fi: "its fabric interconnect",
};

/** A case's story for the case card: quotes off, {{vars}} in neutral words, first letter capital. */
export function storyPreview(story: string): string {
  return story
    .replace(/^"|"$/g, "")
    .replace(/\{\{([a-z0-9_]+)\}\}/g, (_, k: string) => previewWords[k] ?? (k.startsWith("na_") || k.startsWith("pmax_") || k.startsWith("pf_") ? "its storage" : "it"))
    .replace(/^./, (c) => c.toUpperCase());
}

export type Choice = { value: string; label: string; layer?: string; platform?: string; group?: string };
export type Group<T> = { group: string; items: T[] };

/** The groups of the cause list, in path order: from the VM down to each array. */
export const causeGroups = ["The VM and its ESXi host", "UCS fabric interconnect", "SAN fabric, zoning and paths", "IP network", "NetApp", "PowerMax", "PowerFlex", "Nothing wrong"];

const layerGroup: Record<string, string> = { guest: causeGroups[0], host: causeGroups[0], fi: causeGroups[1], switch: causeGroups[2], ipnet: causeGroups[3] };

/** The group of one cause: the server's group or layer when it sends one, else read from the code's prefix. */
export function causeGroup(c: Choice): string {
  if (c.group) return c.group;
  const v = c.value;
  if (v === "clean") return causeGroups[7];
  if (v.startsWith("na-")) return causeGroups[4];
  if (v.startsWith("pmax-")) return causeGroups[5];
  if (v === "pf-sds-network" || v.startsWith("ip-") || v.startsWith("net-")) return causeGroups[3];
  if (v.startsWith("pf-")) return causeGroups[6];
  if (c.layer && layerGroup[c.layer]) return layerGroup[c.layer];
  if (v.startsWith("host-") || v.startsWith("vm-") || v.startsWith("guest-")) return causeGroups[0];
  if (v.startsWith("fi-")) return causeGroups[1];
  if (v.startsWith("fab-") || v.startsWith("path-") || v.startsWith("zone-")) return causeGroups[2];
  return "Other";
}

/** Items in named groups, the groups in `order` (unknown groups last), items in their given order. Empty groups go. */
export function groupBy<T>(items: T[], groupOf: (x: T) => string, order: string[]): Group<T>[] {
  const m = new Map<string, T[]>();
  for (const x of items) {
    const g = groupOf(x);
    m.set(g, [...(m.get(g) ?? []), x]);
  }
  const rank = (g: string) => (order.includes(g) ? order.indexOf(g) : order.length);
  return [...m.entries()].sort((a, b) => rank(a[0]) - rank(b[0])).map(([group, items]) => ({ group, items }));
}

/** Causes grouped by layer and platform. */
export const groupCauses = (cs: Choice[]) => groupBy(cs, causeGroup, causeGroups);

/** Groups whose words hold the filter (label, value or group name), each keeping only its matching items. */
export function filterGroups<T extends { value: string; label: string }>(gs: Group<T>[], text: string): Group<T>[] {
  const t = text.trim().toLowerCase();
  if (!t) return gs;
  return gs
    .map((g) => ({ group: g.group, items: g.group.toLowerCase().includes(t) ? g.items : g.items.filter((x) => x.label.toLowerCase().includes(t) || x.value.toLowerCase().includes(t)) }))
    .filter((g) => g.items.length > 0);
}

export const fixGroups = ["VM, ESXi host and vCenter", "Fabric, cabling and UCS", "NetApp", "PowerMax", "PowerFlex", "Other"];
const platformGroup: Record<string, string> = { vmware: fixGroups[0], esx: fixGroups[0], host: fixGroups[0], fc: fixGroups[1], mds: fixGroups[1], ucs: fixGroups[1], netapp: fixGroups[2], ontap: fixGroups[2], pmax: fixGroups[3], powermax: fixGroups[3], pflex: fixGroups[4], powerflex: fixGroups[4] };

/** Where a fix is done: the server's platform when it sends one, else read from the fix's words. */
export function fixPlatform(o: Choice): string {
  if (o.group) return o.group;
  if (o.platform && platformGroup[o.platform]) return platformGroup[o.platform];
  const s = o.label;
  if (/PowerFlex|\bSDS\b|rebalance|protection domain|another pool/i.test(s)) return fixGroups[4];
  if (/PowerMax|storage group|host I\/O limit|director|cache write pending|destage|its own group/i.test(s)) return fixGroups[3];
  if (/NetApp|ONTAP|\bLIFs?\b|aggregate|QoS policy|\bvolume\b|statit|efficiency jobs|consistency point|HA partner|portsets?|LUN OS type|node's/i.test(s)) return fixGroups[2];
  if (/\bpool\b|rebuild/i.test(s)) return fixGroups[4];
  if (/host's link|more links/i.test(s)) return fixGroups[1];
  if (/vCenter|vMotion|\bVM\b|VM's|ESXi|Round Robin|multipathing|path policy|HBA driver|queue depth|CPU limit|Storage I\/O Control/i.test(s)) return fixGroups[0];
  if (/zone|zoneset|SFP|optic|fibre|cable|switch port|port-channel|credit|\bFI\b|uplink/i.test(s)) return fixGroups[1];
  return fixGroups[5];
}

export const groupFixes = (os: Choice[]) => groupBy(os, fixPlatform, fixGroups);

/** The game clock: "m:ss" under an hour, "h:mm:ss" past it. */
export function clock(secs: number): string {
  const s = Math.max(0, Math.floor(secs));
  const p = (n: number) => String(n).padStart(2, "0");
  const h = Math.floor(s / 3600);
  return h ? `${h}:${p(Math.floor((s % 3600) / 60))}:${p(s % 60)}` : `${Math.floor(s / 60)}:${p(s % 60)}`;
}

/** Minutes in words: "1 min", "12 min", "1 h 05 min". */
export function minutes(m: number): string {
  const n = Math.max(0, Math.round(m));
  return n < 60 ? `${n} min` : `${Math.floor(n / 60)} h ${String(n % 60).padStart(2, "0")} min`;
}

/** Time against par, for the practice bar: "12 min left of par" or "3 min over par". */
export function parLeft(secs: number, par: number): string {
  const left = par - secs / 60;
  return left >= 0 ? `${minutes(Math.ceil(left))} left of par (${par} min)` : `${minutes(Math.floor(-left))} over par (${par} min)`;
}

/** The game's case number from its title ("Case 07" → "07"); "" when the title carries none. */
export function caseNo(title: string): string {
  return /^Case\s*(\d+)/i.exec(title)?.[1] ?? "";
}

/** A 409 from POST /api/gameday/runs: the game in the way, when the server names it. Fields tolerated in several
 *  spellings (run/run_id/id, start/started, player, title), flat or under `blocking`. */
export type Busy = { run?: string; start?: string; player?: string; title?: string; text: string };
export function busyAnswer(body: unknown, fmt: (d: Date) => string): Busy {
  const o = (body && typeof body === "object" ? body : {}) as Record<string, unknown>;
  const b = (o.blocking && typeof o.blocking === "object" ? o.blocking : o) as Record<string, unknown>;
  const str = (...ks: string[]) => ks.map((k) => b[k] ?? o[k]).find((x): x is string => typeof x === "string" && x !== "");
  const run = str("run", "run_id", "id");
  const start = str("start", "started", "start_time");
  const player = str("player", "user");
  const title = str("title", "case");
  const msg = typeof o.Error === "string" ? o.Error : "";
  const when = start && !Number.isNaN(Date.parse(start)) ? fmt(new Date(start)) : "";
  if (!run && !start) return { text: msg || "Another simulated game is still running: stop it first." };
  const who = player ? `${player}'s game` : "Another game";
  const text = `${who}${title ? ` (${title})` : ""}${when ? `, started ${when},` : ""} is still running: one simulated game at a time.`;
  return { run, start, player, title, text };
}

/** A lab case that shows only after SANset's next inventory read (zoning, paths, path policy, UCS): its wait text says so. */
export function waitsForInventory(wait?: string): boolean {
  return !!wait && /topology build|inventory|export|zoning change|next (MDS|UCS) read/i.test(wait);
}
