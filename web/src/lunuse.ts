// "Unused" on a LUN that does I/O is the most dangerous word on a "can I remove this LUN" page (review F28).
// SANset knows a LUN's users from VMware (datastores, RDMs) and OpenShift; a LUN with none of them that still
// does I/O has a user SANset does not see (a physical host, a cluster outside vCenter, a backup proxy).

/** IOPS at or under this are noise (a path check, a rescan), not a user. */
export const ioFloor = 1;

/**
 * How to say a LUN with no VMware or OpenShift user: "unused" only when it does no I/O, "io" when it does
 * (its own numbers), "group-io" when only its storage group's numbers are known and they show I/O.
 */
export function unusedState(kind: string, iops: number | null | undefined, scope?: string): "unused" | "io" | "group-io" | "" {
  if (kind !== "unused") return "";
  if (iops == null || iops <= ioFloor) return "unused";
  return scope === "group" ? "group-io" : "io";
}

/** The short label: "Unused", or "No VMware or OpenShift user" when I/O is seen. */
export function unusedLabel(state: ReturnType<typeof unusedState>): string {
  return state === "io" || state === "group-io" ? "No VMware or OpenShift user" : state === "unused" ? "Unused" : "";
}
