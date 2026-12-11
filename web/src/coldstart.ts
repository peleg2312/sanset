// Cold start: in the first minutes after a start (or while an array source is
// not in yet) a step or layer with no numbers is "not measured yet", never
// fast or green. These helpers keep that rule in one place for Home and the VM page.

type Hop = { Key: string; Layer: string; Status: "cause" | "suspect" | "confirms" | "ok" | "nodata"; Stale?: string };

const plural = (n: number, w: string) => `${n} ${w}${n === 1 ? "" : "s"}`;

/**
 * The folded lines under "Why is it slow": the steps read and fine, and apart from them the steps
 * with no numbers yet, and the steps whose numbers are old (their source past its stale limit: "?",
 * never a tick). "All N steps fast" only when every step was read, is current and none is off.
 */
export function stepFolds<H extends Hop>(hops: H[], atRisk: boolean): { fine: H[]; fineLabel: string; unread: H[]; unreadLabel: string; old: H[]; oldLabel: string } {
  const old = hops.filter((h) => !!h.Stale && (h.Status === "ok" || h.Status === "confirms"));
  const fine = hops.filter((h) => h.Status === "ok" && !old.includes(h));
  const unread = hops.filter((h) => h.Status === "nodata");
  const notable = hops.length - fine.length - unread.length - old.length;
  const fineLabel = !fine.length ? ""
    : notable || unread.length || old.length ? `${notable ? plural(fine.length, "other step") : plural(fine.length, "step")} fine`
    : atRisk ? `All ${fine.length} steps fast` : `All ${fine.length} steps fine`;
  return {
    fine, fineLabel, unread, unreadLabel: unread.length ? `${plural(unread.length, "step")} not measured yet` : "",
    old, oldLabel: old.length ? `${plural(old.length, "step")} with old numbers` : "",
  };
}

type LTone = "crit" | "warn" | "ok" | "none";

/** A Home layer card's dot: green only when something was measured and nothing is off. */
export function layerTone(figs: [unknown, string, LTone?, string?][], pending: boolean, unmeasured: boolean): LTone {
  if (pending || !figs.length) return "none";
  if (figs.some((f) => f[2] === "crit")) return "crit";
  if (figs.some((f) => f[2] === "warn")) return "warn";
  return unmeasured ? "none" : "ok";
}

/** The storage step on the VM page's simple path: grey while it has no numbers (never a green tick); "not measured yet" while its array is not pulled yet. */
export function storageStopTone<T extends string>(tone: T | "none", arrayUnread: boolean | undefined, pending: boolean): { tone: T | "none"; unread: boolean } {
  if (pending || tone !== "none") return { tone, unread: false };
  return { tone: "none", unread: !!arrayUnread };
}

/** Which array numbers are not in yet, for Home: "array" when none is, else the platforms ("PowerMax and PowerFlex"); "" when all are in. */
export function arraysNotInText(e: { ArraysUnread?: boolean; ArraysNotIn?: string[] } | undefined): string {
  const n = e?.ArraysNotIn ?? [];
  if (e?.ArraysUnread) return "array";
  if (!n.length) return "";
  return n.length === 1 ? n[0] : `${n.slice(0, -1).join(", ")} and ${n[n.length - 1]}`;
}

/**
 * Pool space not read: the capacity answer failed, or came back with no pool and only errors (every
 * platform's query failed: VictoriaMetrics down). Home then says "unknown", never a green "0 pools full".
 */
export function capacityUnread(cap: { Pools: unknown[]; Errors: string[] | null; NoData?: string[] } | undefined, isError: boolean): boolean {
  // NoData: platforms whose pool series are not in VictoriaMetrics yet (the first hour after an install).
  return isError || (!!cap && cap.Pools.length === 0 && ((cap.Errors?.length ?? 0) > 0 || (cap.NoData?.length ?? 0) > 0));
}

/** Top ports by load with no filter and not one port with traffic in the whole SAN: counters not collected, not "OK". */
export function topPortsUnread(by: string, q: string, fabric: string, kinds: Record<string, number> | undefined, total: number): boolean {
  return by === "load" && !q && !fabric && !(kinds?.all ?? total);
}

/**
 * SAN flows: switches with SAN Analytics that have flow numbers stored. Analytics configured but no flow
 * series in VictoriaMetrics (first minutes, store empty, flow pull failing) is "no flows collected", not "none slow".
 */
export function flowsIn(switches: { Available: boolean; Flows: number }[]): { reporting: number; analytics: number; none: boolean } {
  const analytics = switches.filter((s) => s.Available).length;
  const reporting = switches.filter((s) => s.Available && s.Flows > 0).length;
  return { reporting, analytics, none: analytics > 0 && reporting === 0 };
}

/** The metrics store seen from /api/freshness: "down" (does not answer), "empty" (answers, no source has delivered one number yet), else "ok". */
export type StoreState = "ok" | "empty" | "down";
export function storeState(f: { Error?: string; Sources: { LastSuccess: number | null }[] } | undefined, isError: boolean): StoreState {
  if (isError || f?.Error) return "down";
  if (f && f.Sources.length > 0 && f.Sources.every((s) => s.LastSuccess == null)) return "empty";
  return "ok";
}

export type Unread = { head: "not readable" | "not in yet"; why: string };

const storeWhy = (st: StoreState): Unread | null =>
  st === "down" ? { head: "not readable", why: "The metrics store (VictoriaMetrics) does not answer, so nothing on this page can be measured now." }
    : st === "empty" ? { head: "not in yet", why: "The metrics store holds no numbers yet: the first pulls land within minutes of a start." } : null;

/** Noisy neighbours with no resource: "nothing busy" only when something was read. */
export function neighboursUnread(d: { Resources: unknown[]; Errors?: string[] | null; Groups: number; Pools: number; Aggrs?: number }, has: { powermax: boolean; powerflex: boolean; netapp: boolean }, st: StoreState): Unread | null {
  if (d.Resources.length) return null;
  const s = storeWhy(st);
  if (s) return s;
  if (d.Errors?.length) return { head: "not readable", why: `Some numbers could not be read: ${firstErrors(d.Errors)}` };
  const read = (has.powermax ? d.Groups : 0) + (has.powerflex ? d.Pools : 0) + (has.netapp ? (d.Aggrs ?? 0) : 0);
  if (!read && (has.powermax || has.powerflex || has.netapp)) return { head: "not in yet", why: "No array numbers have come in yet: the first Unisphere, Harvest or PowerFlex pull lands within minutes of a start." };
  return null;
}

/** Ransomware with no group and no volume read: the store (or the failed queries) is the reason, not Unisphere. */
export function ransomUnread(d: { Groups: unknown[]; ONTAP: unknown[]; Errors?: string[] | null }, st: StoreState): Unread | null {
  if (d.Groups.length || d.ONTAP.length) return null;
  return storeWhy(st) ?? (d.Errors?.length ? { head: "not readable", why: `The data reduction numbers could not be read: ${firstErrors(d.Errors)}` } : null);
}

/** Two messages and "and N more": the failure list of a source-wide outage is one line, not one per source. */
function firstErrors(e: string[]): string {
  return e.slice(0, 2).join("; ") + (e.length > 2 ? ` and ${e.length - 2} more` : "");
}

type FaultHop = { Key: string; Status: Hop["Status"]; Items: { Name: string; Sub: string; Status: string }[] | null };
const hopRank: Record<Hop["Status"], number> = { cause: 0, suspect: 1, confirms: 2, ok: 9, nodata: 9 };
const itemRank: Record<string, number> = { bad: 0, warn: 1 };

/**
 * The container (storage group, NetApp volume, PowerFlex pool) the storage step blames, of the VM's groups:
 * the cause step first, then suspects, bad items before warnings. A step item names its group (SG_GEN_04)
 * or carries it in its sub line ("NetApp ntap-01, SVM svm_esx, volume vol_esx_throttle"). "" when no step
 * on the storage side is off or none names one of groups: the stop then leads with the home disk's group.
 */
export function faultGroup(hops: FaultHop[] | undefined, storageKeys: Set<string>, groups: string[]): string {
  if (!hops || !groups.length) return "";
  const off = hops.filter((h) => storageKeys.has(h.Key) && hopRank[h.Status] < 9).sort((a, b) => hopRank[a.Status] - hopRank[b.Status]);
  for (const h of off) {
    const items = (h.Items ?? []).filter((i) => i.Status in itemRank).sort((a, b) => itemRank[a.Status] - itemRank[b.Status]);
    for (const i of items) {
      const words = new Set(`${i.Name} ${i.Sub}`.split(/[\s,;()]+/).filter(Boolean));
      const g = groups.find((x) => words.has(x));
      if (g) return g;
    }
  }
  return "";
}
