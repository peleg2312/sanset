// One list of the app's pages: menu section, label, icon and a one-line purpose.
// The menu, the browser tab title and the line under each page title all read from here.
export type PageInfo = { path: string; label: string; icon: string; purpose: string };
export type Section = { title: string; pages: PageInfo[] };

export const sections: Section[] = [
  {
    title: "Start here",
    pages: [
      { path: "/", label: "Home", icon: "home", purpose: "What needs you now, across the whole SAN." },
      { path: "/incidents", label: "Incidents", icon: "incidents", purpose: "Problems that started together on one part of the SAN, as one incident each." },
      { path: "/ask", label: "Ask SANset", icon: "ask", purpose: "Ask a question in plain words and get an answer from SANset's data." },
      { path: "/report", label: "Daily report", icon: "report", purpose: "One printable page for the morning: slow storage, new findings, changes." },
    ],
  },
  {
    title: "Find",
    pages: [
      { path: "/vms", label: "Hosts and VMs", icon: "vms", purpose: "Find a VM or ESXi host and see its disks, latency and paths." },
      { path: "/luns", label: "LUNs", icon: "luns", purpose: "Find a LUN: who uses it, how fast its storage group is, and if you can remove it." },
      { path: "/ocp", label: "OpenShift volumes", icon: "ocp", purpose: "Find an OpenShift volume (PVC), the storage behind it, and claims nearly full or barely used." },
    ],
  },
  {
    title: "Performance",
    pages: [
      { path: "/heatmap", label: "Latency heatmap", icon: "heat", purpose: "See which arrays and groups were slow, hour by hour." },
      { path: "/health", label: "Health scores", icon: "health", purpose: "One score per array, switch and host, worst first." },
      { path: "/neighbours", label: "Noisy neighbours", icon: "neighbours", purpose: "Who is using too much of a shared port or pool, and who suffers." },
      { path: "/replication", label: "Replication", icon: "replication", purpose: "Is SRDF and SnapMirror in sync, and are snapshots piling up?" },
    ],
  },
  {
    title: "Fabric",
    pages: [
      { path: "/fabric", label: "Fabrics and zones", icon: "fabric", purpose: "Switches, ports and zones in fabric A and B, and what is wrong with them." },
      { path: "/checks", label: "Setup checks", icon: "checks", purpose: "Setup mistakes across hosts, zoning, VMware, multipathing and UCS: one-fabric hosts, unzoned HBAs, LUNs not on Round Robin." },
      { path: "/congestion", label: "Congestion", icon: "congestion", purpose: "Ports that wait for credits: which device is slow and who it hurts." },
      { path: "/flows", label: "SAN flows", icon: "flows", purpose: "Latency measured by the switch for each host-to-array flow." },
      { path: "/optics", label: "Optics", icon: "optics", purpose: "Light levels on every switch optic: find a dirty fibre or failing SFP." },
      { path: "/switch-health", label: "Switch health", icon: "switchhealth", purpose: "CPU, memory, crashes and locks on each MDS switch." },
    ],
  },
  {
    title: "Change and maintenance",
    pages: [
      { path: "/history", label: "What changed", icon: "history", purpose: "Every change in zoning, masking, logins and firmware, and ONTAP events, by time." },
      { path: "/change", label: "Check a change", icon: "change", purpose: "Before you change something, see what it would touch." },
      { path: "/impact", label: "Maintenance impact", icon: "impact", purpose: "What loses its path if you take down a switch, port, FI, array port, director or host." },
    ],
  },
  {
    title: "Capacity",
    pages: [
      { path: "/capacity", label: "Capacity", icon: "capacity", purpose: "How full each pool is, when it runs out, and pools that grew suddenly." },
      { path: "/reclaim", label: "Reclaim and risks", icon: "reclaim", purpose: "Storage nobody uses that you can take back, and risky leftovers." },
    ],
  },
  {
    title: "System",
    pages: [
      { path: "/alerts", label: "Alert drafts", icon: "alerts", purpose: "Write an alert in plain words, see how often it would have fired in 30 days, copy it to Grafana." },
      { path: "/sources", label: "Sources", icon: "sources", purpose: "Is SANset getting fresh data from every vCenter, array and switch?" },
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
