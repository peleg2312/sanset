// An ESXi LUN's latency parts (Aria hosts.go): DAVG (device), KAVG (kernel), QAVG and the total.
import type { ESXLUN } from "./data/perf";

/** A LUN's total (guest-visible) latency: DAVG + KAVG of the same sample, so it is never below DAVG.
 *  Aria's own total counter is another sample; it is used only when DAVG or KAVG is missing. */
export const lunTotal = (l: Pick<ESXLUN, "DeviceMs" | "KernelMs" | "TotalMs">): number | null =>
  l.DeviceMs != null && l.KernelMs != null ? l.DeviceMs + l.KernelMs : l.TotalMs;
