// "Slow VMs by cause": causes that hold slow VMs come first. The server ranks causes by how bad the storage is,
// so a slow-drain port group or an array whose VMs have no Aria numbers (Aria down for that vCenter) could lead
// the list with "0 VMs" while hundreds of VMs are slow under the next ones. Server order is kept otherwise.
export function withVMsFirst<T extends { Count: number }>(causes: readonly T[]): T[] {
  return [...causes.filter((c) => c.Count > 0), ...causes.filter((c) => !(c.Count > 0))];
}

/**
 * The "Slow VMs by cause" card's order (review F26): causes with slow VMs first, then critical before
 * warning, then the most slow VMs. Three 15-VM warnings on UCS uplinks no longer hide a critical PowerMax
 * cause of 227 VMs behind "Show all". Ties keep the server's order.
 */
export function byImpact<T extends { Count: number }>(causes: readonly T[], crit: (c: T) => boolean): T[] {
  return causes.map((c, i) => ({ c, i, k: crit(c) ? 1 : 0 }))
    .sort((a, b) => Number(b.c.Count > 0) - Number(a.c.Count > 0) || b.k - a.k || b.c.Count - a.c.Count || a.i - b.i)
    .map((x) => x.c);
}
