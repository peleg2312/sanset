import "@fontsource/inter/400.css";
import "@fontsource/inter/500.css";
import "@fontsource/inter/600.css";
import "@fontsource/inter/700.css";
import "@fontsource/sora/600.css";
import "@fontsource/sora/700.css";
import "./styles.css";
import "./theme.css";
import "./theme";
import "./pages/home.css";
import "./pages/vm.css";
import "./pages/storage.css";
import "./pages/fabric.css";
import "./pages/settings.css";
import "./polish/motion.css";
import "./polish/signin.css";
import "./polish/shell.css";
import "./polish/topbar.css";
import "./polish/home.css";
import "./polish/objects.css";
import "./polish/lists.css";
import "./polish/across.css";
import "./polish/dark-start.css";
import "./polish/dark-objects.css";
import "./polish/dark-perf.css";
import "./polish/dark-fabric.css";
import "./polish/dark-change.css";
import "./polish/dark-shared.css";
import { StrictMode, lazy, useState, type ComponentType } from "react";
import { createRoot } from "react-dom/client";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { persistAnswers } from "./persist";
import { liveEvery, trackUpdates } from "./live";
import { ApiError } from "./api";
import { basename, demo } from "./base";
import { BrowserRouter, Route, Routes } from "react-router-dom";
import { DeviceMoved, Moved } from "./components/Moved";
import { Layout } from "./components/Layout";
import { AuthGate } from "./components/Auth";
import { Home } from "./pages/Home";
import { NotFound } from "./pages/NotFound";
import { installPrefetch, loaded, pages } from "./prefetch";

// Every page but Home loads on first visit, so the first load is the shell and Home only.
// A page whose chunk is already loaded (prefetched on hover or when idle) renders at once: React's
// lazy() suspends on its first render even then, and a shown fallback holds the page back ~300 ms.
const page = <K extends string>(load: () => Promise<Record<K, ComponentType>>, name: K) => {
  const Lazy = lazy(() => load().then((m) => ({ default: m[name] })));
  return function Page() {
    const [{ C }] = useState(() => ({ C: (loaded(load)?.[name] ?? Lazy) as ComponentType }));
    return <C />;
  };
};
const FabricList = page(pages.FabricPage, "FabricList");
const SwitchPage = page(pages.FabricPage, "SwitchPage");
const FlowsPage = page(pages.FlowsPage, "FlowsPage");
const PathsPage = page(pages.PathsPage, "PathsPage");
const ImpactPage = page(pages.ImpactPage, "ImpactPage");
const FailurePairsPage = page(pages.FailurePairsPage, "FailurePairsPage");
const CapacityPage = page(pages.CapacityPage, "CapacityPage");
const ReclaimPage = page(pages.ReclaimPage, "ReclaimPage");
const HeatmapPage = page(pages.HeatmapPage, "HeatmapPage");
const SourcesPage = page(pages.SourcesPage, "SourcesPage");
const ApiDocsPage = page(pages.ApiDocsPage, "ApiDocsPage");
const GuidePage = page(pages.GuidePage, "GuidePage");
const VmList = page(pages.VmList, "VmList");
const VmPage = page(pages.VmPage, "VmPage");
const HostPage = page(pages.HostPage, "HostPage");
const LunList = page(pages.LunList, "LunList");
const LunPage = page(pages.LunPage, "LunPage");
const OcpPage = page(pages.OcpPage, "OcpPage");
const ObjectPage = page(pages.ObjectPage, "ObjectPage");
const ArrayPortsPage = page(pages.ObjectPage, "ArrayPortsPage");
const AskPage = page(pages.AskPage, "AskPage");
const SettingsPage = page(pages.SettingsPage, "SettingsPage");
const ChangePage = page(pages.ChangePage, "ChangePage");
const WhatIfPage = page(pages.WhatIfPage, "WhatIfPage");
const HistoryPage = page(pages.HistoryPage, "HistoryPage");
const RolloutsPage = page(pages.RolloutsPage, "RolloutsPage");
const DefChangesPage = page(pages.DefChangesPage, "DefChangesPage");
const ChecksPage = page(pages.ChecksPage, "ChecksPage");
const GamedayPage = page(pages.GamedayPage, "GamedayPage");
const NeighboursPage = page(pages.NeighboursPage, "NeighboursPage");
const QosPage = page(pages.QosPage, "QosPage");
const CongestionPage = page(pages.CongestionPage, "CongestionPage");
const OpticsPage = page(pages.OpticsPage, "OpticsPage");
const ZonesPage = page(pages.ZonesPage, "ZonesPage");
const DevicesPage = page(pages.DevicesPage, "DevicesPage");
const ReplicationPage = page(pages.ReplicationPage, "ReplicationPage");
const AdvisoriesPage = page(pages.AdvisoriesPage, "AdvisoriesPage");
const InteropPage = page(pages.InteropPage, "InteropPage");
const NvmePage = page(pages.NvmePage, "NvmePage");
const RansomwarePage = page(pages.RansomwarePage, "RansomwarePage");
const WorkloadPage = page(pages.WorkloadPage, "WorkloadPage");
const DecayPage = page(pages.DecayPage, "DecayPage");
const SwitchHealthPage = page(pages.SwitchHealthPage, "SwitchHealthPage");
const EventsPage = page(pages.EventsPage, "EventsPage");
const SwitchConfigsPage = page(pages.SwitchConfigsPage, "SwitchConfigsPage");
const HealthPage = page(pages.HealthPage, "HealthPage");
const ReportPage = page(pages.ReportPage, "ReportPage");
const IncidentsPage = page(pages.IncidentsPage, "IncidentsPage");
const IncidentPage = page(pages.IncidentsPage, "IncidentPage");
const InvestigationsPage = page(pages.InvestigationsPage, "InvestigationsPage");
const InvestigationPage = page(pages.InvestigationsPage, "InvestigationPage");
const AlertsPage = page(pages.AlertsPage, "AlertsPage");
const TunerPage = page(pages.TunerPage, "TunerPage");
const ArrayList = page(pages.ArrayPage, "ArrayList");
const ArrayPage = page(pages.ArrayPage, "ArrayPage");
const DecommissionPage = page(pages.DecommissionPage, "DecommissionPage");
const MigrationList = page(pages.MigrationPage, "MigrationList");
const MigrationPage = page(pages.MigrationPage, "MigrationPage");
const FIPage = page(pages.FIPage, "FIPage");
const FIListPage = page(pages.FIPage, "FIListPage");
const FIDomainPage = page(pages.FIPage, "FIDomainPage");
const TopPortsPage = page(pages.TopPortsPage, "TopPortsPage");
const PortNormalsPage = page(pages.PortNormalsPage, "PortNormalsPage");
const FabricMapPage = page(pages.FabricMapPage, "FabricMapPage");
const SwitchInventoryPage = page(pages.SwitchInventoryPage, "SwitchInventoryPage");
const WallPage = page(pages.WallPage, "WallPage");

const qc = new QueryClient({
  defaultOptions: {
    // A 404 (an object not in the topology: an old bookmark) is not asked again: the page says so at once.
    // Shown pages update in place about once a minute and when the tab comes back (live.ts).
    queries: { staleTime: 30_000, retry: (n, e) => n < 1 && !(e instanceof ApiError && e.status === 404), refetchOnWindowFocus: true, refetchInterval: liveEvery },
  },
});


// After an upgrade an open page asks for chunks of its old build, which the
// new server no longer has: load the new build once instead of a broken page.
addEventListener("vite:preloadError", (ev) => {
  const k = "sanset.reloadedFor";
  const was = sessionStorage.getItem(k);
  const now = String(Date.now());
  if (was && Date.now() - Number(was) < 60_000) return; // reloaded a moment ago: let the page show the error
  ev.preventDefault();
  sessionStorage.setItem(k, now);
  location.reload();
});

installPrefetch(qc, basename);
persistAnswers(qc);
trackUpdates(qc);

const render = () => createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <QueryClientProvider client={qc}>
      <AuthGate>
        <BrowserRouter basename={basename}>
          <Routes>
            <Route path="wall" element={<WallPage />} />
            <Route path="guide" element={<GuidePage />} />
            <Route element={<Layout />}>
              <Route index element={<Home />} />
              <Route path="ask" element={<AskPage />} />
              <Route path="incidents" element={<IncidentsPage />} />
              <Route path="incidents/:id" element={<IncidentPage />} />
              <Route path="investigations" element={<InvestigationsPage />} />
              <Route path="investigations/:id" element={<InvestigationPage />} />
              <Route path="vms" element={<VmList />} />
              <Route path="vms/:vc/:name" element={<VmPage />} />
              <Route path="hosts/:vc/:name" element={<HostPage />} />
              <Route path="luns" element={<LunList />} />
              <Route path="luns/:naa" element={<LunPage />} />
              <Route path="ocp" element={<OcpPage />} />
              <Route path="o/:kind" element={<ObjectPage />} />
              <Route path="array-ports" element={<ArrayPortsPage />} />
              <Route path="arrays" element={<ArrayList />} />
              <Route path="arrays/:name" element={<ArrayPage />} />
              <Route path="arrays/:name/decommission" element={<DecommissionPage />} />
              <Route path="migrations" element={<MigrationList />} />
              <Route path="migrations/:id" element={<MigrationPage />} />
              <Route path="fabric" element={<FabricList />} />
              <Route path="fabric/:name" element={<SwitchPage />} />
              <Route path="fabric/fi/:domain/:side" element={<FIPage />} />
              <Route path="fabric/fi" element={<FIListPage />} />
              <Route path="fabric/fi/:domain" element={<FIDomainPage />} />
              <Route path="o/array-load" element={<Moved to="/array-ports" />} />
              <Route path="o/lun-vms" element={<Moved to={(sp) => (sp.get("naa") ? `/luns/${encodeURIComponent(sp.get("naa")!)}` : "/luns")} />} />
              <Route path="flows" element={<FlowsPage />} />
              <Route path="paths" element={<PathsPage />} />
              <Route path="congestion" element={<CongestionPage />} />
              <Route path="optics" element={<OpticsPage />} />
              <Route path="top-ports" element={<TopPortsPage />} />
              <Route path="port-normals" element={<PortNormalsPage />} />
              <Route path="fabric-map" element={<FabricMapPage />} />
              <Route path="switch-inventory" element={<SwitchInventoryPage />} />
              <Route path="zones" element={<ZonesPage />} />
              <Route path="devices" element={<DevicesPage />} />
              <Route path="devices/:naa" element={<DeviceMoved />} />
              <Route path="replication" element={<ReplicationPage />} />
              <Route path="advisories" element={<AdvisoriesPage />} />
              <Route path="interop" element={<InteropPage />} />
              <Route path="nvme" element={<NvmePage />} />
              <Route path="ransomware" element={<RansomwarePage />} />
              <Route path="workload" element={<WorkloadPage />} />
              <Route path="decay" element={<DecayPage />} />
              <Route path="switch-health" element={<SwitchHealthPage />} />
              <Route path="events" element={<EventsPage />} />
              <Route path="switch-config" element={<SwitchConfigsPage />} />
              <Route path="impact" element={<ImpactPage />} />
              <Route path="failure-pairs" element={<FailurePairsPage />} />
              <Route path="change" element={<ChangePage />} />
              <Route path="whatif" element={<WhatIfPage />} />
              <Route path="history" element={<HistoryPage />} />
              <Route path="rollouts" element={<RolloutsPage />} />
              <Route path="defchanges" element={<DefChangesPage />} />
              <Route path="checks" element={<ChecksPage />} />
              <Route path="gameday" element={<GamedayPage />} />
              <Route path="health" element={<HealthPage />} />
              <Route path="heatmap" element={<HeatmapPage />} />
              <Route path="neighbours" element={<NeighboursPage />} />
              <Route path="qos" element={<QosPage />} />
              <Route path="capacity" element={<CapacityPage />} />
              <Route path="report" element={<ReportPage />} />
              <Route path="sources" element={<SourcesPage />} />
              <Route path="api-docs" element={<ApiDocsPage />} />
              <Route path="reclaim" element={<ReclaimPage />} />
              <Route path="alerts" element={<AlertsPage />} />
              <Route path="tuner" element={<TunerPage />} />
              <Route path="settings" element={<SettingsPage />} />
              <Route path="*" element={<NotFound />} />
            </Route>
          </Routes>
        </BrowserRouter>
      </AuthGate>
    </QueryClientProvider>
  </StrictMode>,
);

if (demo) import("./demo").then((d) => d.startDemo()).then(render, () => {});
else render();
