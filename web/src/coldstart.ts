// Cold start: in the first minutes after a start (or while an array source is
// not in yet) a step or layer with no numbers is "not measured yet", never
// fast or green. These helpers keep that rule in one place for Home and the VM page.

type Hop = { Key: string; Layer: string; Status: "cause" | "suspect" | "confirms" | "ok" | "nodata" };

const plural = (n: number, w: string) => `${n} ${w}${n === 1 ? "" : "s"}`;

/**
 * The folded lines under "Why is it slow": the steps read and fine, and apart from them the steps
 * with no numbers yet. "All N steps fast" only when every step was read and none is off.
 */
export function stepFolds<H extends Hop>(hops: H[], atRisk: boolean): { fine: H[]; fineLabel: string; unread: H[]; unreadLabel: string } {
  const fine = hops.filter((h) => h.Status === "ok");
  const unread = hops.filter((h) => h.Status === "nodata");
  const notable = hops.length - fine.length - unread.length;
  const fineLabel = !fine.length ? ""
    : notable || unread.length ? `${notable ? plural(fine.length, "other step") : plural(fine.length, "step")} fine`
    : atRisk ? `All ${fine.length} steps fast` : `All ${fine.length} steps fine`;
  return { fine, fineLabel, unread, unreadLabel: unread.length ? `${plural(unread.length, "step")} not measured yet` : "" };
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
