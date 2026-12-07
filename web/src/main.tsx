import "@fontsource/inter/400.css";
import "@fontsource/inter/500.css";
import "@fontsource/inter/600.css";
import "@fontsource/inter/700.css";
import "@fontsource/sora/600.css";
import "@fontsource/sora/700.css";
import "./styles.css";
import { StrictMode, lazy, type ComponentType } from "react";
import { createRoot } from "react-dom/client";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { BrowserRouter, Route, Routes } from "react-router-dom";
import { Layout } from "./components/Layout";
import { AuthGate } from "./components/Auth";
import { Home } from "./pages/Home";
import { NotFound } from "./pages/NotFound";

// Every page but Home loads on first visit, so the first load is the shell and Home only.
const page = <K extends string>(load: () => Promise<Record<K, ComponentType>>, name: K) =>
  lazy(() => load().then((m) => ({ default: m[name] })));
const FabricList = page(() => import("./pages/FabricPage"), "FabricList");
const SwitchPage = page(() => import("./pages/FabricPage"), "SwitchPage");
const FlowsPage = page(() => import("./pages/FlowsPage"), "FlowsPage");
const ImpactPage = page(() => import("./pages/ImpactPage"), "ImpactPage");
const CapacityPage = page(() => import("./pages/CapacityPage"), "CapacityPage");
const ReclaimPage = page(() => import("./pages/ReclaimPage"), "ReclaimPage");
const HeatmapPage = page(() => import("./pages/HeatmapPage"), "HeatmapPage");
const SourcesPage = page(() => import("./pages/SourcesPage"), "SourcesPage");
const VmList = page(() => import("./pages/VmList"), "VmList");
const VmPage = page(() => import("./pages/VmPage"), "VmPage");
const HostPage = page(() => import("./pages/HostPage"), "HostPage");
const LunList = page(() => import("./pages/LunList"), "LunList");
const LunPage = page(() => import("./pages/LunPage"), "LunPage");
const OcpPage = page(() => import("./pages/OcpPage"), "OcpPage");
const AskPage = page(() => import("./pages/AskPage"), "AskPage");
const SettingsPage = page(() => import("./pages/SettingsPage"), "SettingsPage");
const ChangePage = page(() => import("./pages/ChangePage"), "ChangePage");
const ChecksPage = page(() => import("./pages/ChecksPage"), "ChecksPage");
const HistoryPage = page(() => import("./pages/HistoryPage"), "HistoryPage");

const qc = new QueryClient({
  defaultOptions: {
    queries: { staleTime: 30_000, retry: 1, refetchOnWindowFocus: false },
  },
});

// The browser demo (VITE_DEMO=1) serves the app from a sub-path and starts
// its in-browser API first; the shipped UI skips all of it.
const demo = import.meta.env.VITE_DEMO === "1";
const basename = demo ? location.pathname.replace(/\/(index\.html)?$/, "") || "/" : "/";

const render = () => createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <QueryClientProvider client={qc}>
      <AuthGate>
        <BrowserRouter basename={basename}>
          <Routes>
            <Route element={<Layout />}>
              <Route index element={<Home />} />
              <Route path="ask" element={<AskPage />} />
              <Route path="vms" element={<VmList />} />
              <Route path="vms/:vc/:name" element={<VmPage />} />
              <Route path="hosts/:vc/:name" element={<HostPage />} />
              <Route path="luns" element={<LunList />} />
              <Route path="luns/:naa" element={<LunPage />} />
              <Route path="ocp" element={<OcpPage />} />
              <Route path="fabric" element={<FabricList />} />
              <Route path="fabric/:name" element={<SwitchPage />} />
              <Route path="flows" element={<FlowsPage />} />
              <Route path="impact" element={<ImpactPage />} />
              <Route path="change" element={<ChangePage />} />
              <Route path="history" element={<HistoryPage />} />
              <Route path="checks" element={<ChecksPage />} />
              <Route path="heatmap" element={<HeatmapPage />} />
              <Route path="capacity" element={<CapacityPage />} />
              <Route path="sources" element={<SourcesPage />} />
              <Route path="reclaim" element={<ReclaimPage />} />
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
