// What a late or failing source makes unreliable, in a junior admin's words: Home's source rows and the Sources
// page's alerts say it next to "late", so "aria-1 is late" also reads "VM latency may be old".
export const feeds: Record<string, string> = {
  aria: "VM and host latency, IOPS, slow VMs (for VMs no vCenter source reads)",
  unisphere: "PowerMax latency, IOPS, busy directors and pool space",
  mds: "switch ports, optics, congestion and zoning",
  powerflex: "PowerFlex latency, rebuilds and pool space",
  openshift: "OpenShift PVs and which pods use them",
  ucs: "UCS fabric interconnect ports and vHBAs",
  kuparashit: "the VM, host and LUN map (paths, datastores, RDMs)",
  ontap: "NetApp latency and volume space",
  "ontap-rest": "NetApp latency, LUNs, LIFs and space (from the cluster, Unified Manager or Console)",
  vcenter: "VM latency, IOPS and CPU ready (20 s), ESXi paths and HBAs",
  vast: "VAST latency, IOPS, volumes, views and capacity",
};

