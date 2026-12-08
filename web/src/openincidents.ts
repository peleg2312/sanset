// Which open incidents count as open problems of their own (components/openProblems.ts).
// An incident that holds a root cause is that cause's problem: the cause is already a row (or in the
// host-side row, or in "smaller slow spots"), and the row links to the incident. Counting it again listed
// "Slow storage groups on PowerMax 000120000005 (+2 signals), 1,536 VMs" beside the array's own row in
// "18 arrays: storage groups slow", and the header said 68 problems for about 45.
// Without the root causes (estate not read) an incident with other signals counts: nothing else stands for it.

type Inc = { Open: boolean; Sources?: Record<string, number> | null };

export function ownIncidents<T extends Inc>(incs: T[], causesKnown: boolean): T[] {
  return incs.filter((r) => {
    const src = r.Sources ?? {};
    const other = Object.keys(src).some((k) => k !== "rootcause");
    return r.Open && other && !(causesKnown && (src.rootcause ?? 0) > 0);
  });
}
