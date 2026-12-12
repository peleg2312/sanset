import { keepPreviousData, queryOptions } from "@tanstack/react-query";
import { api, enc, qs, type DeviceHealth, type Diagnosis, type FabricOverview, type HopHealth, type HostDetail, type Latency, type LUNDetail, type PortPerf, type SlowList, type VMDetail } from "./api";
import { type FIDetail, type LunLoad } from "./api";
import { type SwitchFILoad } from "./api";
import { type ArrayView } from "./api";
import { type ESXPaths } from "./api";
import { type HostBladeLinks } from "./api";

// Queries that a page and the link prefetcher (prefetch.ts) both ask for: one key and one URL each,
// so a prefetched answer is the one the page reads.
export const vmQ = (vc: string, name: string) =>
  queryOptions({ queryKey: ["vm", vc, name], queryFn: ({ signal }) => api<VMDetail>(`/api/vms/${enc(vc)}/${enc(name)}`, signal) });
/** The slow VMs without root causes (fast; the causes come with /api/estate). */
export const slowListQ = () =>
  queryOptions({ queryKey: ["estate-slow"], queryFn: ({ signal }) => api<SlowList>("/api/estate/slow", signal), retry: false });
/** The slow-VM list filtered and sorted by the API; no filter and the default sort is slowListQ's answer. */
export type SlowParams = { q: string; vc: string; cluster: string; cause: string; sort: string; desc: boolean; offset?: number };
/** The slow list's API path with its filters and sort (and page): the CSV export asks it with all=1. */
export const slowListPath = (p: SlowParams, extra: Record<string, string | number | undefined> = {}) =>
  `/api/estate/slow${qs({ q: p.q, vc: p.vc, cluster: p.cluster, cause: p.cause, sort: p.sort, desc: p.desc ? "1" : "0", offset: p.offset || undefined, ...extra })}`;
export const slowListFilteredQ = (p: SlowParams) => {
  const plain = !p.q && !p.vc && !p.cluster && !p.cause && (p.sort === "" || p.sort === "now") && p.desc && !p.offset;
  if (plain) return slowListQ();
  return queryOptions({
    queryKey: ["estate-slow", p],
    queryFn: ({ signal }) => api<SlowList>(slowListPath(p), signal),
    retry: false,
    placeholderData: keepPreviousData,
  });
};
export const hopsQ = (vc: string, name: string) =>
  queryOptions({ queryKey: ["hops", vc, name], queryFn: ({ signal }) => api<HopHealth>(`/api/vms/${enc(vc)}/${enc(name)}/hops`, signal), retry: false });
/** The UCS blade side of a host's HBAs: VIC, IOM host port, the chassis' FI server ports (docs/ucs.md). */
export const hostBladeQ = (vc: string, name: string) =>
  queryOptions({ queryKey: ["hostblade", vc, name], queryFn: ({ signal }) => api<HostBladeLinks>(`/api/hosts/${enc(vc)}/${enc(name)}/ucs-links`, signal), retry: false, staleTime: 60_000 });
export const hostPortsQ = (vc: string, name: string) =>
  queryOptions({ queryKey: ["hostports", vc, name], queryFn: ({ signal }) => api<PortPerf>(`/api/hosts/${enc(vc)}/${enc(name)}/target-ports`, signal), retry: false, staleTime: 60_000 });
/** The host's paths and HBA and per-LUN latency from Aria (host page, VM path view's HBA hop). */
export const hostAriaQ = (vc: string, name: string) =>
  queryOptions({ queryKey: ["hostaria", vc, name], queryFn: ({ signal }) => api<ESXPaths>(`/api/hosts/${enc(vc)}/${enc(name)}/aria-paths`, signal), retry: false, staleTime: 60_000 });
export const diagnosisQ = (vc: string, name: string) =>
  queryOptions({ queryKey: ["diagnosis", vc, name], queryFn: ({ signal }) => api<Diagnosis>(`/api/vms/${enc(vc)}/${enc(name)}/diagnosis`, signal), retry: false });
export const latencyQ = (vc: string, name: string, range: string) =>
  queryOptions({ queryKey: ["latency", vc, name, range], queryFn: ({ signal }) => api<Latency>(`/api/vms/${enc(vc)}/${enc(name)}/latency${qs({ range })}`, signal), retry: false,
    // Another range of the same VM keeps the last chart on screen (faded) until the new one lands; another VM does not.
    placeholderData: (prev, pq) => (pq && pq.queryKey[1] === vc && pq.queryKey[2] === name ? keepPreviousData(prev) : undefined),
  });
/** The VM's devices as the arrays measure them (the chart's "array" overlay); asked only when it is on. */
export const arrayViewQ = (vc: string, name: string, range: string) =>
  queryOptions({ queryKey: ["arrayview", vc, name, range], queryFn: ({ signal }) => api<ArrayView>(`/api/vms/${enc(vc)}/${enc(name)}/arrayview${qs({ range })}`, signal), retry: false,
    placeholderData: (prev, pq) => (pq && pq.queryKey[1] === vc && pq.queryKey[2] === name ? keepPreviousData(prev) : undefined),
  });
/** A device's storage object latency with its hour-of-week band (/api/luns/{naa}/latency); same key shape as a VM's so LatencyChart takes it. */
export const objLatencyQ = (naa: string, range: string) =>
  queryOptions({ queryKey: ["latency", "lun:" + naa, "", range], queryFn: ({ signal }) => api<Latency>(`/api/luns/${enc(naa)}/latency${qs({ range })}`, signal), retry: false,
    placeholderData: (prev, pq) => (pq && pq.queryKey[1] === "lun:" + naa ? keepPreviousData(prev) : undefined),
  });
/** One LUN's read/write IOPS and throughput, now, normal and over a range (/api/luns/{naa}/load). */
export const lunLoadQ = (naa: string, range: string) =>
  queryOptions({ queryKey: ["lunload", naa, range], queryFn: ({ signal }) => api<LunLoad>(`/api/luns/${enc(naa)}/load${qs({ range })}`, signal), retry: false, refetchInterval: 60_000 });
export const hostQ = (vc: string, name: string) =>
  queryOptions({ queryKey: ["host", vc, name], queryFn: ({ signal }) => api<HostDetail>(`/api/hosts/${enc(vc)}/${enc(name)}`, signal) });
export const lunQ = (naa: string) =>
  queryOptions({ queryKey: ["lun", naa], queryFn: ({ signal }) => api<LUNDetail>(`/api/luns/${enc(naa)}`, signal) });
export const lunHealthQ = (naa: string) =>
  queryOptions({ queryKey: ["lunhealth", naa], queryFn: ({ signal }) => api<DeviceHealth>(`/api/luns/${enc(naa)}/health`, signal), retry: false });
export const fabricQ = () =>
  queryOptions({ queryKey: ["fabric"], queryFn: ({ signal }) => api<FabricOverview>("/api/fabric", signal) });
/** One UCS fabric interconnect (FI page; the host page reads it for each HBA's port-channel). */
export const fiQ = (domain: string, side: string) =>
  queryOptions({ queryKey: ["fi", domain, side], queryFn: ({ signal }) => api<FIDetail>(`/api/fabric/fi/${enc(domain)}/${enc(side)}`, signal), staleTime: 60_000, retry: false });

// The FI uplink load and "one down" of every FI landing on a switch (switch page, FI rows).
export const switchFILoadQ = (sw: string) =>
  queryOptions({ queryKey: ["fi-load", sw], queryFn: ({ signal }) => api<SwitchFILoad[]>(`/api/fabric/fi-load${qs({ switch: sw })}`, signal), staleTime: 300_000, retry: false });

// A VM a vcenter source reads (no call to vCenter): the VM chart draws its 1 h view at vCenter's 20 s.
export type VmLiveCheck = { Covered: boolean; Source?: string };
export const vmLiveCheckQ = (vc: string, name: string) =>
  queryOptions({ queryKey: ["vmlive-check", vc, name], queryFn: ({ signal }) => api<VmLiveCheck>(`/api/vms/${enc(vc)}/${enc(name)}/live${qs({ check: "1" })}`, signal),
    staleTime: 5 * 60_000, retry: false });

type Num = number | null;
type LiveHour = {
  Source?: string;
  Disks?: { Points: { T: string; ReadMs: Num; WriteMs: Num; ReadIOPS: Num; WriteIOPS: Num; ReadKBps: Num; WriteKBps: Num }[] | null }[] | null;
  Points?: { T: string; CPUReadyPct: Num; CPUPct: Num }[] | null;
};
export function liveToLatency(d: LiveHour): Latency {
  type Acc = { rl: number; ri: number; rn: number; rs: number; wl: number; wi: number; wn: number; ws: number; rk: number; wk: number; has: boolean };
  const by = new Map<number, Acc>();
  for (const k of d.Disks ?? []) for (const p of k.Points ?? []) {
    const t = Math.round(Date.parse(p.T) / 1000);
    const a = by.get(t) ?? { rl: 0, ri: 0, rn: 0, rs: 0, wl: 0, wi: 0, wn: 0, ws: 0, rk: 0, wk: 0, has: false };
    if (p.ReadMs != null) { a.rl += p.ReadMs * (p.ReadIOPS ?? 0); a.ri += p.ReadIOPS ?? 0; a.rs += p.ReadMs; a.rn++; }
    if (p.WriteMs != null) { a.wl += p.WriteMs * (p.WriteIOPS ?? 0); a.wi += p.WriteIOPS ?? 0; a.ws += p.WriteMs; a.wn++; }
    a.rk += p.ReadKBps ?? 0; a.wk += p.WriteKBps ?? 0;
    a.has ||= p.ReadIOPS != null || p.WriteIOPS != null;
    by.set(t, a);
  }
  const ts = [...by.keys()].sort((x, y) => x - y);
  const line = (f: (a: Acc) => number | null) => ts.flatMap((t) => { const v = f(by.get(t)!); return v == null ? [] : [[t, v] as [number, number]]; });
  const lat = (sum: number, io: number, plain: number, n: number) => (io > 0 ? sum / io : n > 0 ? plain / n : null);
  const series: Latency["Series"] = {};
  const put = (m: string, pts: [number, number][]) => { if (pts.length) series[m] = [{ Labels: { source: d.Source ?? "" }, Points: pts }]; };
  put("sanset_vm_read_latency_ms", line((a) => lat(a.rl, a.ri, a.rs, a.rn)));
  put("sanset_vm_write_latency_ms", line((a) => lat(a.wl, a.wi, a.ws, a.wn)));
  put("sanset_vm_read_iops", line((a) => (a.has ? a.ri : null)));
  put("sanset_vm_write_iops", line((a) => (a.has ? a.wi : null)));
  put("sanset_vm_read_kbps", line((a) => (a.has ? a.rk : null)));
  put("sanset_vm_write_kbps", line((a) => (a.has ? a.wk : null)));
  const cpu = (f: (p: NonNullable<LiveHour["Points"]>[number]) => Num) =>
    (d.Points ?? []).flatMap((p) => { const v = f(p); return v == null ? [] : [[Math.round(Date.parse(p.T) / 1000), v] as [number, number]]; });
  put("sanset_vm_cpu_usage_pct", cpu((p) => p.CPUPct));
  put("sanset_vm_cpu_ready_pct", cpu((p) => p.CPUReadyPct));
  return { Range: "1h0m0s", Step: "20s", Series: series, Peaks: false };
}

/** Ranges whose chart takes vCenter's 20 s samples for the last hour (longer ones are too coarse to show them). */
export const LIVE_RANGES = new Set(["1h", "3h", "6h", "12h", "24h"]);

/** The VM chart for a VM a vcenter source reads: the stored 5-minute answer with its last hour replaced by
 * vCenter's 20 s samples (no 5-min line beside them; vCenter keeps 20 s only for about an hour). A failed live
 * read leaves the stored answer as it is. */
export const vmChartLiveQ = (vc: string, name: string, range: string) =>
  // Re-read every 5 minutes while open (vCenter's own cycle), not every minute: a page left open stays light on vCenter.
  queryOptions({ queryKey: ["latencymix", vc, name, range], retry: false, staleTime: 60_000, refetchInterval: 5 * 60_000,
    placeholderData: (prev, pq) => (pq && pq.queryKey[1] === vc && pq.queryKey[2] === name ? keepPreviousData(prev) : undefined),
    queryFn: async ({ signal }): Promise<Latency & { LiveFrom?: number; LiveSource?: string; LiveError?: string }> => {
      const [stored, live] = await Promise.all([
        api<Latency>(`/api/vms/${enc(vc)}/${enc(name)}/latency${qs({ range })}`, signal),
        api<LiveHour>(`/api/vms/${enc(vc)}/${enc(name)}/live${qs({ window: "1h" })}`, signal).then((d) => ({ d }), (e: Error) => ({ e })),
      ]);
      if ("e" in live) return { ...stored, LiveError: live.e.message };
      const l = liveToLatency(live.d);
      const from = Math.min(...Object.values(l.Series).map((s) => s[0].Points[0]?.[0] ?? Infinity));
      if (!Number.isFinite(from)) return stored;
      const out: Latency["Series"] = {};
      for (const [m, s] of Object.entries(stored.Series)) {
        if (!m.startsWith("sanset_vm_")) { out[m] = s; continue; } // the normal band stays whole
        // Peaks (worst 20 s of each 5 min) and per-step maxima end where the 20 s samples begin: those samples are the detail.
        out[m] = s.map((x) => ({ ...x, Points: x.Points.filter(([t]) => t < from - 1) }));
      }
      for (const [m, s] of Object.entries(l.Series)) {
        const keep = out[m]?.[0];
        out[m] = [{ Labels: keep?.Labels ?? s[0].Labels, Points: [...(keep?.Points ?? []), ...s[0].Points] }];
      }
      return { ...stored, Series: out, LiveFrom: from, LiveSource: live.d.Source };
    } });
