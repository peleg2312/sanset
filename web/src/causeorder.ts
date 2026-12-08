// "Slow VMs by cause": causes that hold slow VMs come first. The server ranks causes by how bad the storage is,
// so a slow-drain port group or an array whose VMs have no Aria numbers (Aria down for that vCenter) could lead
// the list with "0 VMs" while hundreds of VMs are slow under the next ones. Server order is kept otherwise.
export function withVMsFirst<T extends { Count: number }>(causes: readonly T[]): T[] {
  return [...causes.filter((c) => c.Count > 0), ...causes.filter((c) => !(c.Count > 0))];
}
