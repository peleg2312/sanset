import type { QueryClient } from "@tanstack/react-query";
import { diagnosisQ, fabricQ, hopsQ, hostQ, latencyQ, lunHealthQ, lunQ, slowListQ, vmQ } from "./queries";

// Page chunks, one loader each; main.tsx makes its lazy routes from these, and the
// prefetcher below calls the same loaders, so a prefetched chunk is the one the route uses.
// A loader runs its import once and keeps the module, so a page whose chunk is already here can
// render straight away instead of suspending (see page() in main.tsx).
const done = new Map<() => Promise<unknown>, unknown>();
export const loaded = <T>(load: () => Promise<T>): T | undefined => done.get(load) as T | undefined;
function once<T>(imp: () => Promise<T>): () => Promise<T> {
  let p: Promise<T> | undefined;
  const load = (): Promise<T> => (p ??= imp().then((m) => { done.set(load, m); return m; }, (e) => { p = undefined; throw e; }));
  return load;
}

export const pages = {
  FabricPage: once(() => import("./pages/FabricPage")),
  RolloutsPage: once(() => import("./pages/RolloutsPage")),
  DefChangesPage: once(() => import("./pages/DefChangesPage")),
  FlowsPage: once(() => import("./pages/FlowsPage")),
  PathsPage: once(() => import("./pages/PathsPage")),
  ImpactPage: once(() => import("./pages/ImpactPage")),
  FailurePairsPage: once(() => import("./pages/FailurePairsPage")),
  CapacityPage: once(() => import("./pages/CapacityPage")),
  ReclaimPage: once(() => import("./pages/ReclaimPage")),
  HeatmapPage: once(() => import("./pages/HeatmapPage")),
  SourcesPage: once(() => import("./pages/SourcesPage")),
  ApiDocsPage: once(() => import("./pages/ApiDocsPage")),
  GuidePage: once(() => import("./pages/GuidePage")),
  VmList: once(() => import("./pages/VmList")),
  VmPage: once(() => import("./pages/VmPage")),
  HostPage: once(() => import("./pages/HostPage")),
  LunList: once(() => import("./pages/LunList")),
  LunPage: once(() => import("./pages/LunPage")),
  OcpPage: once(() => import("./pages/OcpPage")),
  ObjectPage: once(() => import("./pages/ObjectPage")),
  AskPage: once(() => import("./pages/AskPage")),
  SettingsPage: once(() => import("./pages/SettingsPage")),
  ChangePage: once(() => import("./pages/ChangePage")),
  WhatIfPage: once(() => import("./pages/WhatIfPage")),
  HistoryPage: once(() => import("./pages/HistoryPage")),
  ChecksPage: once(() => import("./pages/ChecksPage")),
  GamedayPage: once(() => import("./pages/GamedayPage")),
  NeighboursPage: once(() => import("./pages/NeighboursPage")),
  QosPage: once(() => import("./pages/QosPage")),
  CongestionPage: once(() => import("./pages/CongestionPage")),
  OpticsPage: once(() => import("./pages/OpticsPage")),
  ZonesPage: once(() => import("./pages/ZonesPage")),
  DevicesPage: once(() => import("./pages/DevicesPage")),
  ReplicationPage: once(() => import("./pages/ReplicationPage")),
  AdvisoriesPage: once(() => import("./pages/AdvisoriesPage")),
  InteropPage: once(() => import("./pages/InteropPage")),
  NvmePage: once(() => import("./pages/NvmePage")),
  RansomwarePage: once(() => import("./pages/RansomwarePage")),
  WorkloadPage: once(() => import("./pages/WorkloadPage")),
  DecayPage: once(() => import("./pages/DecayPage")),
  SwitchHealthPage: once(() => import("./pages/SwitchHealthPage")),
  EventsPage: once(() => import("./pages/EventsPage")),
  SwitchConfigsPage: once(() => import("./pages/SwitchConfigsPage")),
  HealthPage: once(() => import("./pages/HealthPage")),
  ReportPage: once(() => import("./pages/ReportPage")),
  IncidentsPage: once(() => import("./pages/IncidentsPage")),
  InvestigationsPage: once(() => import("./pages/InvestigationsPage")),
  AlertsPage: once(() => import("./pages/AlertsPage")),
  TunerPage: once(() => import("./pages/TunerPage")),
  ArrayPage: once(() => import("./pages/ArrayPage")),
  DecommissionPage: once(() => import("./pages/DecommissionPage")),
  MigrationPage: once(() => import("./pages/MigrationPage")),
  FIPage: once(() => import("./pages/FIPage")),
  TopPortsPage: once(() => import("./pages/TopPortsPage")),
  PortNormalsPage: once(() => import("./pages/PortNormalsPage")),
  FabricMapPage: once(() => import("./pages/FabricMapPage")),
  SwitchInventoryPage: once(() => import("./pages/SwitchInventoryPage")),
  WallPage: once(() => import("./pages/WallPage")),
};

const dec = (s: string) => {
  try {
    return decodeURIComponent(s);
  } catch {
    return s;
  }
};

// What a path needs: its page chunk and, for the detail pages, the data it reads first.
function plan(path: string, search: URLSearchParams, qc: QueryClient): (() => unknown)[] {
  const seg = path.split("/").filter(Boolean).map(dec);
  const [a, b, c] = seg;
  const fetch = (o: { queryKey: readonly unknown[]; queryFn?: unknown }) => () => qc.prefetchQuery(o as Parameters<QueryClient["prefetchQuery"]>[0]);
  if (a === "arrays" && c === "decommission") return [pages.DecommissionPage];
  switch (a) {
    case undefined: return [];
    case "vms":
      if (seg.length === 3) return [pages.VmPage, fetch(vmQ(b, c)), fetch(hopsQ(b, c)), fetch(diagnosisQ(b, c)), fetch(latencyQ(b, c, search.get("range") ?? "6h"))];
      return search.get("slow") === "1" ? [pages.VmList, fetch(slowListQ())] : [pages.VmList];
    case "hosts": return seg.length === 3 ? [pages.HostPage, fetch(hostQ(b, c))] : [];
    case "luns":
      if (seg.length === 2) return [pages.LunPage, fetch(lunQ(b)), fetch(lunHealthQ(b))];
      return [pages.LunList];
    case "fabric": return seg.length === 1 ? [pages.FabricPage, fetch(fabricQ())] : [pages.FabricPage];
    case "flows": return [pages.FlowsPage];
    case "paths": return [pages.PathsPage];
    case "impact": return [pages.ImpactPage];
    case "failure-pairs": return [pages.FailurePairsPage];
    case "change": return [pages.ChangePage];
    case "whatif": return [pages.WhatIfPage];
    case "history": return [pages.HistoryPage];
    case "rollouts": return [pages.RolloutsPage];
    case "defchanges": return [pages.DefChangesPage];
    case "checks": return [pages.ChecksPage];
    case "gameday": return [pages.GamedayPage];
    case "neighbours": return [pages.NeighboursPage];
    case "qos": return [pages.QosPage];
    case "congestion": return [pages.CongestionPage];
    case "optics": return [pages.OpticsPage];
    case "top-ports": return [pages.TopPortsPage];
    case "port-normals": return [pages.PortNormalsPage];
    case "fabric-map": return [pages.FabricMapPage];
    case "switch-inventory": return [pages.SwitchInventoryPage];
    case "zones": return [pages.ZonesPage];
    case "devices": return [pages.DevicesPage];
    case "replication": return [pages.ReplicationPage];
    case "advisories": return [pages.AdvisoriesPage];
    case "interop": return [pages.InteropPage];
    case "nvme": return [pages.NvmePage];
    case "ransomware": return [pages.RansomwarePage];
    case "workload": return [pages.WorkloadPage];
    case "decay": return [pages.DecayPage];
    case "switch-health": return [pages.SwitchHealthPage];
    case "events": return [pages.EventsPage];
    case "switch-config": return [pages.SwitchConfigsPage];
    case "capacity": return [pages.CapacityPage];
    case "health": return [pages.HealthPage];
    case "reclaim": return [pages.ReclaimPage];
    case "alerts": return [pages.AlertsPage];
    case "tuner": return [pages.TunerPage];
    case "heatmap": return [pages.HeatmapPage];
    case "report": return [pages.ReportPage];
    case "incidents": return [pages.IncidentsPage];
    case "investigations": return [pages.InvestigationsPage];
    case "sources": return [pages.SourcesPage];
    case "api-docs": return [pages.ApiDocsPage];
    case "guide": return [pages.GuidePage];
    case "ocp": return [pages.OcpPage];
    case "o": return [pages.ObjectPage];
    case "array-ports": return [pages.ObjectPage];
    case "migrations": return [pages.MigrationPage];
    case "arrays": return [pages.ArrayPage];
    case "ask": return [pages.AskPage];
    case "settings": return [pages.SettingsPage];
  }
  return [];
}

/**
 * Prefetch on intent: when the pointer rests on an in-app link (80 ms), or a link gets keyboard
 * focus or is pressed, load its page chunk and the data the page reads first, so the click shows
 * a finished page. Data goes through the query cache (30 s fresh), so a link prefetched twice
 * asks once, and the 80 ms rest keeps a pointer sweeping across a table from asking for every row.
 * Once the first page is idle, every page chunk is fetched too (about 150 KB gzip in all).
 */
export function installPrefetch(qc: QueryClient, basename: string) {
  const base = basename === "/" ? "" : basename;
  const run = (el: Element | null) => {
    const a = el?.closest?.("a[href]") as HTMLAnchorElement | null;
    if (!a || a.target || a.origin !== location.origin || a.hasAttribute("download")) return;
    if (base && !a.pathname.startsWith(base)) return;
    for (const f of plan(a.pathname.slice(base.length), new URLSearchParams(a.search), qc)) Promise.resolve(f()).catch(() => {});
  };
  let timer: ReturnType<typeof setTimeout> | undefined;
  let over: Element | null = null;
  document.addEventListener("pointerover", (e) => {
    if (e.pointerType !== "mouse") return;
    const a = (e.target as Element).closest?.("a[href]");
    if (a === over) return;
    over = a;
    clearTimeout(timer);
    if (a) timer = setTimeout(() => run(a), 80);
  }, { passive: true });
  document.addEventListener("pointerdown", (e) => run(e.target as Element), { passive: true, capture: true });
  document.addEventListener("focusin", (e) => run(e.target as Element));

  // The page opened first (a deep link or a reload): start its data the moment the session is known, in
  // parallel with its chunk, rather than a session -> shell render -> chunk -> data waterfall. Data waits for
  // the session so a signed-out visit asks for nothing that would answer 401. The chunk is left to the route:
  // importing it at boot ran its code before the shell's first paint (LCP +150 ms at 4x CPU).
  const chunks = new Set<unknown>(Object.values(pages));
  const data = plan(location.pathname.slice(base.length), new URLSearchParams(location.search), qc).filter((f) => !chunks.has(f));
  if (data.length) {
    const unsub = qc.getQueryCache().subscribe(({ query }) => {
      if (query.queryHash !== '["me"]' || query.state.status === "pending") return;
      unsub();
      if (query.state.status === "success" && query.state.data !== null) for (const f of data) Promise.resolve(f()).catch(() => {});
    });
  }

  const idle = (f: () => void) => ("requestIdleCallback" in window ? requestIdleCallback(f, { timeout: 4000 }) : setTimeout(f, 1500));
  const warm = () => setTimeout(() => idle(() => {
    // One at a time, so a page the person opens meanwhile is not queued behind all of them.
    Object.values(pages).reduce<Promise<unknown>>((p, load) => p.then(() => new Promise((r) => idle(() => load().then(r, r)))), Promise.resolve());
  }), 1500);
  if (document.readyState === "complete") warm();
  else addEventListener("load", warm, { once: true });
}
