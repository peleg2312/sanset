import { keepPreviousData, queryOptions } from "@tanstack/react-query";
import { api, enc, qs, type DeviceHealth, type Diagnosis, type FabricOverview, type HopHealth, type HostDetail, type Latency, type LUNDetail, type PortPerf, type SlowList, type VMDetail } from "./api";
import { type FIDetail, type LunLoad } from "./api";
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
