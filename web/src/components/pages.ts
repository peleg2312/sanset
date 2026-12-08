import type { Need } from "./present";

// One list of the app's pages: menu section, label, icon and a one-line purpose.
// The menu, the browser tab title and the line under each page title all read from here.
// needs: the source kinds the page reads (any one will do); a site with none of them gets no menu entry
// and the page says so in one line (components/present.tsx).
export type PageInfo = { path: string; label: string; icon: string; purpose: string; needs?: readonly Need[] };
export type Section = { title: string; pages: PageInfo[] };

export const sections: Section[] = [
  {
    title: "Start here",
    pages: [
      { path: "/", label: "Home", icon: "home", purpose: "What needs you now, across the whole SAN." },
      { path: "/incidents", label: "Incidents", icon: "incidents", purpose: "Problems that started together on one part of the SAN, as one incident each, with what fixed the ones like it before.", needs: ["VMware", "Aria", "PowerMax", "PowerFlex", "NetApp", "MDS", "UCS", "OpenShift"] },
      { path: "/investigations", label: "Investigations", icon: "investigate", purpose: "Paste a complaint or pick an incident: SANset gathers the evidence and tests each possible cause.", needs: ["VMware", "Aria", "PowerMax", "PowerFlex", "NetApp", "MDS", "UCS", "OpenShift"] },
      { path: "/ask", label: "Ask SANset", icon: "ask", purpose: "Ask a question in plain words and get an answer from SANset's data.", needs: ["VMware", "Aria", "PowerMax", "PowerFlex", "NetApp", "MDS", "UCS", "OpenShift"] },
      { path: "/report", label: "Daily report", icon: "report", purpose: "One printable page for the morning: slow storage, new findings, changes.", needs: ["VMware", "Aria", "PowerMax", "PowerFlex", "NetApp", "MDS", "UCS", "OpenShift"] },
    ],
  },
  {
    title: "Find",
    pages: [
      { path: "/vms", label: "Hosts and VMs", icon: "vms", purpose: "Find a VM or ESXi host and see its disks, latency and paths.", needs: ["VMware"] },
      { path: "/luns", label: "LUNs", icon: "luns", purpose: "Find a LUN: who uses it, how fast its storage group is, and if you can remove it.", needs: ["VMware", "PowerMax", "PowerFlex", "NetApp"] },
      { path: "/ocp", label: "OpenShift volumes", icon: "ocp", purpose: "Find an OpenShift volume (PVC), the storage behind it, and claims nearly full or barely used.", needs: ["OpenShift"] },
    ],
  },
  {
    title: "Performance",
    pages: [
      { path: "/heatmap", label: "Latency heatmap", icon: "heat", purpose: "See which arrays and groups were slow, hour by hour.", needs: ["PowerMax", "PowerFlex", "NetApp"] },
      { path: "/health", label: "Health scores", icon: "health", purpose: "One score per array, switch and host, worst first.", needs: ["PowerMax", "PowerFlex", "NetApp", "MDS", "VMware"] },
      { path: "/neighbours", label: "Noisy neighbours", icon: "neighbours", purpose: "Who is using too much of a shared port or pool, and who suffers.", needs: ["PowerMax", "PowerFlex", "NetApp", "MDS"] },
      { path: "/replication", label: "Replication", icon: "replication", purpose: "Is SRDF and SnapMirror in sync, are snapshots piling up, and what has no copy at all?", needs: ["PowerMax", "NetApp"] },
      { path: "/ransomware", label: "Ransomware signals", icon: "ransomware", purpose: "Storage groups whose data suddenly stopped compressing, and which NetApp SAN volumes have ransomware protection.", needs: ["PowerMax", "NetApp"] },
    ],
  },
  {
    title: "Fabric",
    pages: [
      { path: "/fabric", label: "Fabrics and zones", icon: "fabric", purpose: "Switches, ports and zones in fabric A and B, and what is wrong with them.", needs: ["MDS", "UCS"] },
      { path: "/checks", label: "Setup checks", icon: "checks", purpose: "Setup mistakes across hosts, zoning, VMware, multipathing and UCS, and source answers that changed. Acknowledge, assign, snooze, or set maintenance windows.", needs: ["VMware", "MDS", "UCS", "PowerMax"] },
      { path: "/congestion", label: "Congestion", icon: "congestion", purpose: "Ports that wait for credits: which device is slow and who it hurts.", needs: ["MDS"] },
      { path: "/flows", label: "SAN flows", icon: "flows", purpose: "Latency measured by the switch for each host-to-array flow.", needs: ["MDS"] },
      { path: "/optics", label: "Optics", icon: "optics", purpose: "Light levels on every switch optic: find a dirty fibre or failing SFP.", needs: ["MDS"] },
      { path: "/switch-health", label: "Switch health", icon: "switchhealth", purpose: "CPU, memory, crashes and locks on each MDS switch.", needs: ["MDS"] },
      { path: "/switch-config", label: "Switch configs", icon: "switchconfig", purpose: "Daily config backup of each MDS switch: what changed, and where switches differ that should match.", needs: ["MDS"] },
    ],
  },
  {
    title: "Change and maintenance",
    pages: [
      { path: "/events", label: "Events", icon: "events", purpose: "What hosts and switches logged: QUEUE FULL, dead paths, port-monitor trips, new log lines." },
      { path: "/history", label: "What changed", icon: "history", purpose: "Every change in zoning, masking, logins and firmware, and ONTAP events, by time.", needs: ["VMware", "Aria", "PowerMax", "PowerFlex", "NetApp", "MDS", "UCS", "OpenShift"] },
      { path: "/rollouts", label: "Rollouts", icon: "rollouts", purpose: "Is a new firmware or ESXi build bringing more faults than the old one? Stop or continue.", needs: ["VMware", "PowerMax", "PowerFlex", "MDS", "UCS"] },
      { path: "/change", label: "Check a change", icon: "change", purpose: "Before a change: what it touches, what the plan misses, the quietest window. After it: what really changed.", needs: ["VMware", "Aria", "PowerMax", "PowerFlex", "NetApp", "MDS", "UCS", "OpenShift"] },
      { path: "/whatif", label: "What if", icon: "whatif", purpose: "Before you move, clone or grow a workload, see what it does to pools, ports and ISLs.", needs: ["PowerMax", "PowerFlex", "NetApp", "MDS"] },
      { path: "/advisories", label: "Advisories", icon: "advisories", purpose: "Vendor advisories, known bugs and end-of-support dates that hit the versions you run.", needs: ["VMware", "PowerMax", "PowerFlex", "NetApp", "MDS", "UCS"] },
      { path: "/impact", label: "Maintenance impact", icon: "impact", purpose: "What loses its path if you take down a switch, port, FI, array port, director, host or PowerFlex SDS.", needs: ["VMware", "Aria", "PowerMax", "PowerFlex", "NetApp", "MDS", "UCS", "OpenShift"] },
    ],
  },
  {
    title: "Capacity",
    pages: [
      { path: "/capacity", label: "Capacity", icon: "capacity", purpose: "How full each pool is, when it runs out, and pools that grew suddenly.", needs: ["PowerMax", "PowerFlex", "NetApp"] },
      { path: "/reclaim", label: "Reclaim and risks", icon: "reclaim", purpose: "Storage nobody uses that you can take back, and risky leftovers.", needs: ["VMware", "PowerMax", "PowerFlex", "NetApp", "OpenShift"] },
    ],
  },
  {
    title: "System",
    pages: [
      { path: "/alerts", label: "Alert drafts", icon: "alerts", purpose: "Write an alert in plain words, see how often it would have fired in 30 days, copy it to Grafana." },
      { path: "/sources", label: "Sources", icon: "sources", purpose: "Is SANset getting fresh data from every vCenter, array and switch, did an answer change shape, and which certificates or contracts end soon?" },
      { path: "/settings", label: "Settings", icon: "settings", purpose: "Sources, owners, thresholds and the metrics database." },
    ],
  },
];

const byPath = new Map(sections.flatMap((s) => s.pages).map((p) => [p.path, p]));

// The page for a URL: its first segment (/vms/vc/name belongs to /vms).
export function pageFor(pathname: string): PageInfo | undefined {
  const first = pathname.split("/").filter(Boolean)[0] ?? "";
  return byPath.get(`/${first}`) ?? (first === "hosts" ? byPath.get("/vms") : undefined);
}
