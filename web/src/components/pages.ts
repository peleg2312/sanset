import type { Need } from "./present";

// One list of the app's pages: menu section, label, icon and a one-line purpose.
// The menu, the browser tab title and the line under each page title all read from here.
// needs: the source kinds the page reads (any one will do); a site with none of them gets no menu entry
// and the page says so in one line (components/present.tsx).
export type PageInfo = { path: string; label: string; icon: string; purpose: string; needs?: readonly Need[]; hub?: string; tab?: string };
// tab: the group a hub page sits in on the hub's tab bar (Hub.groups gives their order).

// Hubs: pages about the same thing share ONE menu entry (the hub's label) and show each other as tabs
// above the page (components/Layout.tsx HubTabs). Each page keeps its own URL, so old links still work.
export type Hub = { label: string; icon: string; purpose: string; groups?: string[] };
export const currentHubs: Record<string, Hub> = {
  perf: { label: "Performance", icon: "heat", purpose: "Latency by hour, health scores, noisy neighbours, replication and ransomware signals." },
  fabric: { label: "Fabric", icon: "fabric", purpose: "Both fabrics: problem ports, congestion, optics, SAN flows, switch health and configs.", groups: ["Health", "Inventory", "Traffic"] },
  changes: { label: "What changed", icon: "history", purpose: "Changes, events, rollouts and vendor advisories, by time." },
  plan: { label: "Plan a change", icon: "change", purpose: "Before you change something: what it touches, what if, and what loses its path." },
  capacity: { label: "Capacity", icon: "capacity", purpose: "How full each pool is, when it runs out, and what you can take back." },
};
export type Section = { title: string; pages: PageInfo[] };

export const currentSections: Section[] = [
  {
    title: "Start here",
    pages: [
      { path: "/", label: "Home", icon: "home", purpose: "What needs you now, across the whole SAN." },
      { path: "/incidents", label: "Incidents", icon: "incidents", purpose: "Problems that started together, as one incident each, with what fixed similar ones.", needs: ["VMware", "Aria", "PowerMax", "PowerFlex", "NetApp", "MDS", "UCS", "OpenShift"] },
      { path: "/investigations", label: "Investigations", icon: "investigate", purpose: "Paste a complaint or pick an incident: SANset gathers the evidence and tests each possible cause.", needs: ["VMware", "Aria", "PowerMax", "PowerFlex", "NetApp", "MDS", "UCS", "OpenShift"] },
      { path: "/ask", label: "Ask SANset", icon: "ask", purpose: "Ask a question in plain words and get an answer from SANset's data.", needs: ["VMware", "Aria", "PowerMax", "PowerFlex", "NetApp", "MDS", "UCS", "OpenShift"] },
      { path: "/report", label: "Daily report", icon: "report", purpose: "One printable page for the morning: slow storage, new findings, changes.", needs: ["VMware", "Aria", "PowerMax", "PowerFlex", "NetApp", "MDS", "UCS", "OpenShift"] },
    ],
  },
  {
    title: "Find",
    pages: [
      { path: "/vms", label: "Hosts and VMs", icon: "vms", purpose: "Find a VM or ESXi host and see its disks, latency and paths.", needs: ["VMware"] },
      { path: "/luns", label: "LUNs", icon: "luns", purpose: "Find a LUN: who uses it, how fast it is, and if you can remove it.", needs: ["VMware", "PowerMax", "PowerFlex", "NetApp"] },
      { path: "/arrays", label: "Arrays", icon: "arrays", purpose: "Every PowerMax, PowerFlex and NetApp system: its groups, capacity, front end, replication and hosts.", needs: ["PowerMax", "PowerFlex", "NetApp"] },
      { path: "/nvme", label: "NVMe paths", icon: "luns", purpose: "NVMe/FC and NVMe/TCP subsystems ESXi hosts connect to, their namespaces and the state of each path.", needs: ["VMware"] },
      { path: "/ocp", label: "OpenShift volumes", icon: "ocp", purpose: "Find an OpenShift volume (PVC), the storage behind it, and claims nearly full or barely used.", needs: ["OpenShift"] },
    ],
  },
  {
    title: "Across the SAN",
    pages: [
      { path: "/heatmap", hub: "perf", label: "Latency heatmap", icon: "heat", purpose: "See which arrays and groups were slow, and when.", needs: ["PowerMax", "PowerFlex", "NetApp"] },
      { path: "/health", hub: "perf", label: "Health scores", icon: "health", purpose: "One score per array, switch and host, worst first.", needs: ["PowerMax", "PowerFlex", "NetApp", "MDS", "VMware"] },
      { path: "/decay", hub: "perf", label: "Slowly getting worse", icon: "health", purpose: "What crept worse over 5 weeks: latency, busy ports, pool growth, errors and lost paths, against its own past.", needs: ["PowerMax", "PowerFlex", "NetApp", "MDS", "Aria"] },
      { path: "/neighbours", hub: "perf", label: "Noisy neighbours", icon: "neighbours", purpose: "Who is using too much of a shared port or pool, and who suffers.", needs: ["PowerMax", "PowerFlex", "NetApp", "MDS"] },
      { path: "/array-ports", hub: "perf", label: "Array ports", icon: "neighbours", purpose: "How busy every NetApp FC port and LIF and every PowerMax front-end port and director is, now and hour by hour.", needs: ["PowerMax", "NetApp"] },
      { path: "/replication", hub: "perf", label: "Replication", icon: "replication", purpose: "Is SRDF and SnapMirror in sync, are snapshots piling up, and what has no copy at all?", needs: ["PowerMax", "NetApp"] },
      { path: "/ransomware", hub: "perf", label: "Ransomware signals", icon: "ransomware", purpose: "Groups whose data suddenly stopped compressing, and NetApp ransomware protection.", needs: ["PowerMax", "NetApp"] },
      { path: "/workload", hub: "perf", label: "Workload changes", icon: "heat", purpose: "Objects whose I/O pattern changed against their own normal, what changed, and which look alike.", needs: ["PowerMax", "PowerFlex", "NetApp", "VMware"] },
      { path: "/fabric", hub: "fabric", tab: "Health", label: "Fabrics and zones", icon: "fabric", purpose: "Switches, ports and zones in fabric A and B, and what is wrong with them.", needs: ["MDS", "UCS"] },
      { path: "/checks", label: "Setup checks", icon: "checks", purpose: "Setup mistakes in hosts, zoning, VMware, multipathing and UCS. Acknowledge, assign or snooze.", needs: ["VMware", "MDS", "UCS", "PowerMax"] },
      { path: "/congestion", hub: "fabric", tab: "Health", label: "Congestion", icon: "congestion", purpose: "Ports that wait for credits: which device is slow and who it hurts.", needs: ["MDS"] },
      { path: "/top-ports", hub: "fabric", tab: "Traffic", label: "Top ports", icon: "congestion", purpose: "Busiest and most troubled ports: hosts, storage ports and ISLs, last hour or day.", needs: ["MDS"] },
      { path: "/port-normals", hub: "fabric", tab: "Traffic", label: "Ports off normal", icon: "congestion", purpose: "Switch and array ports far from their own normal for this hour of the week: traffic, errors and waits.", needs: ["MDS"] },
      { path: "/fabric-map", hub: "fabric", tab: "Inventory", label: "Fabric map", icon: "fabric", purpose: "Every switch and ISL per site and fabric: which links are down, busy or losing frames.", needs: ["MDS"] },
      { path: "/fabric/fi", hub: "fabric", tab: "Inventory", label: "Fabric interconnects", icon: "fabric", purpose: "Every UCS fabric interconnect by domain: uplinks up, SAN port-channels and vHBAs behind it.", needs: ["UCS"] },
      { path: "/switch-inventory", hub: "fabric", tab: "Inventory", label: "Switch inventory", icon: "switchhealth", purpose: "Model, serial, release, modules, fans, power, licences and free ports of every switch.", needs: ["MDS"] },
      { path: "/flows", hub: "fabric", tab: "Traffic", label: "SAN flows", icon: "flows", purpose: "Latency measured by the switch for each host-to-array flow.", needs: ["MDS"] },
      { path: "/paths", hub: "fabric", tab: "Traffic", label: "Path latency", icon: "flows", purpose: "Slow and imbalanced host-to-array paths: in the array, or on the path.", needs: ["MDS"] },
      { path: "/zones", hub: "fabric", tab: "Inventory", label: "Zones", icon: "fabric", purpose: "Every active zone: who is in it, who is logged in, and zones that break best practice.", needs: ["MDS"] },
      { path: "/devices", hub: "fabric", tab: "Inventory", label: "End devices", icon: "fabric", purpose: "Every host, array port and FI logged in to the fabric, and which are in no zone.", needs: ["MDS"] },
      { path: "/optics", hub: "fabric", tab: "Health", label: "Optics", icon: "optics", purpose: "Light levels on every switch optic: find a dirty fibre or failing SFP.", needs: ["MDS"] },
      { path: "/switch-health", hub: "fabric", tab: "Health", label: "Switch health", icon: "switchhealth", purpose: "CPU, memory, crashes and locks on each MDS switch.", needs: ["MDS"] },
      { path: "/switch-config", hub: "fabric", tab: "Inventory", label: "Switch configs", icon: "switchconfig", purpose: "Daily config backup of each MDS switch: what changed, and where switches differ that should match.", needs: ["MDS"] },
      { path: "/capacity", hub: "capacity", label: "Capacity", icon: "capacity", purpose: "How full each pool is, when it runs out, and pools that grew suddenly.", needs: ["PowerMax", "PowerFlex", "NetApp"] },
      { path: "/reclaim", hub: "capacity", label: "Reclaim and risks", icon: "reclaim", purpose: "Storage nobody uses that you can take back, and risky leftovers.", needs: ["VMware", "PowerMax", "PowerFlex", "NetApp", "OpenShift"] },
    ],
  },
  {
    title: "Change and maintenance",
    pages: [
      { path: "/history", hub: "changes", label: "What changed", icon: "history", purpose: "Zoning, masking, firmware and login changes, newest first.", needs: ["VMware", "Aria", "PowerMax", "PowerFlex", "NetApp", "MDS", "UCS", "OpenShift"] },
      { path: "/events", hub: "changes", label: "Events", icon: "events", purpose: "What hosts and switches logged: QUEUE FULL, dead paths, port-monitor trips, new log lines." },
      { path: "/rollouts", hub: "changes", label: "Rollouts", icon: "rollouts", purpose: "Is a new firmware or ESXi build bringing more faults than the old one? Stop or continue.", needs: ["VMware", "PowerMax", "PowerFlex", "MDS", "UCS"] },
      { path: "/defchanges", hub: "changes", label: "Definition changes", icon: "rollouts", purpose: "Steps at a source upgrade that come from a new way of computing the number, not the workload. Baselines ignore them.", needs: ["PowerMax", "PowerFlex", "NetApp", "MDS"] },
      { path: "/change", hub: "plan", label: "Check a change", icon: "change", purpose: "Before a change: what it touches and the quietest window. After: what changed.", needs: ["VMware", "Aria", "PowerMax", "PowerFlex", "NetApp", "MDS", "UCS", "OpenShift"] },
      { path: "/whatif", hub: "plan", label: "What if", icon: "whatif", purpose: "Before you move, clone or grow a workload, see what it does to pools, ports and ISLs.", needs: ["PowerMax", "PowerFlex", "NetApp", "MDS"] },
      { path: "/advisories", hub: "changes", label: "Advisories", icon: "advisories", purpose: "Vendor advisories, known bugs and end-of-support dates that hit the versions you run.", needs: ["VMware", "PowerMax", "PowerFlex", "NetApp", "MDS", "UCS"] },
      { path: "/interop", hub: "changes", label: "Interop", icon: "interop", purpose: "Is each host's HBA driver, firmware, ESXi build and UCS release on the vendors' lists for the arrays and switches it uses? And where do they differ inside a cluster?", needs: ["VMware", "PowerMax", "PowerFlex", "NetApp", "MDS", "UCS"] },
      { path: "/impact", hub: "plan", label: "Maintenance impact", icon: "impact", purpose: "What stops if a switch, FI, port, array, host or SDS goes down.", needs: ["VMware", "Aria", "PowerMax", "PowerFlex", "NetApp", "MDS", "UCS", "OpenShift"] },
      { path: "/failure-pairs", hub: "plan", label: "Two failures", icon: "impact", purpose: "Which two parts failing together cut VMs off their storage, and which clusters are one failure from an outage.", needs: ["VMware", "PowerMax", "PowerFlex", "NetApp", "MDS", "UCS"] },
      { path: "/migrations", hub: "plan", label: "Migrations", icon: "arrays", purpose: "Moving off old arrays: which VMs and OpenShift volumes moved, which are left, and which got slower after the move.", needs: ["VMware", "PowerMax", "PowerFlex", "NetApp"] },
      { path: "/gameday", label: "Game days", icon: "gameday", purpose: "Practise storage problems: simulated (only you see them) or for real on test gear with filled-in commands. Find the cause, score points." },
    ],
  },
  {
    title: "System",
    pages: [
      { path: "/alerts", label: "Alert drafts", icon: "alerts", purpose: "Write an alert in plain words, see how often it would have fired in 30 days, copy it to Grafana." },
      { path: "/tuner", label: "Tune rules", icon: "alerts", purpose: "Thresholds your team keeps snoozing: a backtested new value that still catches every confirmed incident." },
      { path: "/sources", label: "Sources", icon: "sources", purpose: "Is every vCenter, array and switch sending fresh data, and what certificates end soon?" },
      { path: "/wall", label: "Wall screen", icon: "health", purpose: "One full-screen page for the NOC wall: open problems and incidents, large type, updates on its own." },
      { path: "/api-docs", label: "API reference", icon: "report", purpose: "Every API route with its parameters and answer, for scripts and Grafana." },
      { path: "/settings", label: "Settings", icon: "settings", purpose: "Sources, owners, thresholds and the metrics database." },
    ],
  },
];

// ---- Menu regroup preview (demo branch only, not merged): "Current" vs "New" menu. ----
// Mode lives in localStorage "sanset.menu": current | new | both (both menus side by side; links follow New).
export type MenuMode = "current" | "new" | "both";
export function menuMode(): MenuMode {
  try { const m = localStorage.getItem("sanset.menu"); if (m === "current" || m === "new" || m === "both") return m; } catch { /* no storage */ }
  return "both";
}
export function setMenuMode(m: MenuMode) { try { localStorage.setItem("sanset.menu", m); } catch { /* no storage */ } location.reload(); }

export const newHubs: Record<string, Hub> = {
  perf: { label: "Why slow", icon: "heat", purpose: "Where latency comes from: heatmap, health scores, what crept worse, noisy neighbours, array ports, workload changes." },
  fabric: currentHubs.fabric,
  risks: { label: "Risks", icon: "checks", purpose: "What could bite you: setup mistakes, replication, ransomware, two-failure gaps, interop and advisories." },
  capacity: currentHubs.capacity,
  changes: { label: "What changed", icon: "history", purpose: "Changes, events, rollouts and definition changes, by time." },
  plan: { label: "Plan a change", icon: "change", purpose: "Before you change something: check it, what if, what stops, and migrations." },
  alerts: { label: "Alerts", icon: "alerts", purpose: "Write alerts in plain words and tune the thresholds your team keeps snoozing." },
  settings: { label: "Settings", icon: "settings", purpose: "Sources, owners, thresholds, the metrics database, and the API reference." },
};
// Where each moved page goes in the New menu, and where it came from (shown as a highlight; "" = no tag).
const regroup: Record<string, { hub?: string; section?: string; from: string }> = {
  "/checks": { hub: "risks", from: "own entry" },
  "/replication": { hub: "risks", from: "Performance" },
  "/ransomware": { hub: "risks", from: "Performance" },
  "/failure-pairs": { hub: "risks", from: "Plan a change" },
  "/interop": { hub: "risks", from: "What changed" },
  "/advisories": { hub: "risks", from: "What changed" },
  "/alerts": { hub: "alerts", from: "own entry" },
  "/tuner": { hub: "alerts", from: "own entry" },
  "/settings": { hub: "settings", from: "" },
  "/api-docs": { hub: "settings", from: "own entry" },
  "/wall": { section: "Start here", from: "System" },
};
export type NewPage = PageInfo & { from?: string };
const flat = currentSections.flatMap((s) => s.pages);
const pick = (pred: (p: PageInfo) => boolean): NewPage[] => flat.filter(pred).map((p) => {
  const r = regroup[p.path];
  if (!r) return p;
  return { ...p, hub: r.hub, from: r.from || undefined };
});
const hubOf = (p: PageInfo) => regroup[p.path]?.hub ?? (regroup[p.path]?.section ? undefined : p.hub);
// Risks tab order: Setup checks first (the hub's menu entry leads there).
const riskOrder = ["/checks", "/replication", "/ransomware", "/failure-pairs", "/interop", "/advisories"];
export const newSections: Section[] = [
  { title: "Start here", pages: [...currentSections[0].pages, ...pick((p) => p.path === "/wall")] },
  currentSections[1],
  {
    title: "Across the SAN",
    pages: [
      ...pick((p) => hubOf(p) === "perf"),
      ...pick((p) => hubOf(p) === "fabric"),
      ...pick((p) => hubOf(p) === "risks").sort((a, b) => riskOrder.indexOf(a.path) - riskOrder.indexOf(b.path)),
      ...pick((p) => hubOf(p) === "capacity"),
    ],
  },
  { title: "Change and maintenance", pages: [...pick((p) => hubOf(p) === "changes"), ...pick((p) => hubOf(p) === "plan"), ...pick((p) => p.path === "/gameday")] },
  { title: "System", pages: [...pick((p) => p.path === "/sources"), ...pick((p) => hubOf(p) === "alerts"), ...pick((p) => hubOf(p) === "settings").sort((a) => (a.path === "/settings" ? -1 : 1))] },
];
// Menu entry key (hub or page path) -> label and page set, for marking what differs between the two menus.
function entries(secs: Section[], hb: Record<string, Hub>) {
  const m = new Map<string, { label: string; section: string; paths: string }>();
  for (const s of secs) for (const p of s.pages) {
    const k = p.hub ?? p.path;
    const e = m.get(k) ?? { label: p.hub ? hb[p.hub].label : p.label, section: s.title, paths: "" };
    e.paths += p.path + " ";
    m.set(k, e);
  }
  return m;
}
const curE = entries(currentSections, currentHubs), newE = entries(newSections, newHubs);
// A new hub that stands where a single page was (Settings hub = old Settings page).
const alias: Record<string, string> = { settings: "/settings" };
const unalias: Record<string, string> = { "/settings": "settings" };
export function entryDiff(key: string, side: "current" | "new"): { kind?: string; note?: string } {
  const a = curE.get(key) ?? curE.get(alias[key] ?? ""), b = newE.get(key) ?? newE.get(unalias[key] ?? "");
  if (side === "new") {
    if (!a) return { kind: "new", note: "New menu entry" };
    if (!b) return {};
    if (a.label !== b.label) return { kind: "renamed", note: `Was "${a.label}"` };
    if (a.section !== b.section) return { kind: "moved", note: `Moved from ${a.section}` };
    if (a.paths !== b.paths) return { kind: "changed", note: "Different pages inside" };
    return {};
  }
  if (!a) return {};
  if (!b) return { kind: "goes", note: `Moves into ${goesTo(key) ?? "another entry"}` };
  if (a.label !== b.label) return { kind: "renamed", note: `Becomes "${b.label}"` };
  if (a.section !== b.section) return { kind: "moved", note: `Moves to ${b.section}` };
  if (a.paths !== b.paths) return { kind: "changed", note: "Different pages inside" };
  return {};
}
/** Where a page goes in the New menu (for the Current side's hub tabs). */
export function goesTo(path: string): string | undefined {
  const r = regroup[path];
  return r ? (r.hub ? newHubs[r.hub].label : r.section) : undefined;
}

export const hubs = menuMode() === "current" ? currentHubs : newHubs;
export const sections: Section[] = menuMode() === "current" ? currentSections : newSections;

const byPath = new Map(sections.flatMap((s) => s.pages).map((p) => [p.path, p]));

// Old addresses shown as the page they moved to (main.tsx sends them there).
const movedTo: Record<string, string> = { "/o/array-load": "/array-ports" };

// The page for a URL: a menu page with exactly this path (/fabric/fi), else its first segment (/vms/vc/name belongs to /vms).
export function pageFor(pathname: string): PageInfo | undefined {
  const exact = byPath.get(movedTo[pathname] ?? pathname.replace(/\/+$/, ""));
  if (exact) return exact;
  const first = pathname.split("/").filter(Boolean)[0] ?? "";
  return byPath.get(`/${first}`) ?? (first === "hosts" ? byPath.get("/vms") : undefined);
}

/** True when the path is a hub page itself (/fabric/fi), not an object page under one (/fabric/mds-a-01). */
/** pageFor against a given menu (the Current side of the side-by-side preview). */
export function pageForIn(secs: Section[], pathname: string): PageInfo | undefined {
  const all = secs.flatMap((s) => s.pages);
  const path = pathname.replace(/\/+$/, "") || "/";
  const first = pathname.split("/").filter(Boolean)[0] ?? "";
  return all.find((p) => p.path === path) ?? all.find((p) => p.path === `/${first}`) ?? (first === "hosts" ? all.find((p) => p.path === "/vms") : undefined);
}

export function isPagePath(pathname: string): boolean {
  return byPath.has(pathname.replace(/\/+$/, "") || "/");
}

/** The pages of a hub, in menu order (the first is where its menu entry leads). */
export function hubPages(hub: string): PageInfo[] {
  return sections.flatMap((s) => s.pages).filter((p) => p.hub === hub);
}
