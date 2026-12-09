// Plain words for SAN jargon, for people who are not storage experts (a VMware admin, an app owner).
// <Term> and <Plain> (components/Term.tsx) show these as a tooltip on the word. Keep each one sentence
// or two, no other jargon in it, and say why it matters when that is not obvious.

export type Entry = { term: string; text: string };

const g: Record<string, Entry> = {
  latency: { term: "Latency", text: "How long one read or write takes, in milliseconds (ms). Lower is better. Most VMs are fine under 5 ms." },
  ms: { term: "ms", text: "Milliseconds: thousandths of a second. Disk answers usually take 0.5 to 5 ms." },
  iops: { term: "IOPS", text: "Reads and writes per second: how much work the disks are doing." },
  normal: { term: "Normal", text: "What this object usually does: the median of the last 4 weeks, or the same hour in past weeks. 'x3' means three times its normal." },
  hba: { term: "HBA", text: "The server's storage network card (host bus adapter). A host normally has two, one per fabric, so it keeps working if one fails." },
  fabric: { term: "Fabric", text: "One of the two separate storage networks (A and B). Every server and array connects to both, so one can fail without an outage." },
  fi: { term: "Fabric interconnect", text: "The Cisco UCS switch that connects the blade servers to the storage network. One per fabric (FI-A, FI-B)." },
  mds: { term: "MDS switch", text: "A Cisco storage network (SAN) switch. Servers and arrays plug into these." },
  san: { term: "SAN", text: "Storage area network: the separate network that carries disk traffic between servers and storage arrays." },
  esxi: { term: "ESXi host", text: "The physical VMware server the VM runs on." },
  lun: { term: "LUN", text: "One disk the storage array gives to servers. A datastore or an RDM sits on one LUN." },
  datastore: { term: "Datastore", text: "A VMware disk area (on one LUN) where many VMs keep their virtual disks." },
  rdm: { term: "RDM", text: "Raw device mapping: a LUN given straight to one VM (often databases and clusters), not through a shared datastore." },
  sg: { term: "Storage group", text: "A set of LUNs on a PowerMax array that are managed together; latency is measured per group." },
  srp: { term: "SRP (pool)", text: "The PowerMax disk pool behind all the storage groups: the array's back end." },
  fe: { term: "Front end (FE)", text: "The array's ports and directors that talk to the servers. Overloaded front ends slow every server that uses them." },
  director: { term: "Director", text: "A PowerMax front-end board that runs several ports. When it is busy, everything on its ports slows down." },
  txwait: { term: "TxWait", text: "Time a switch port had to wait before it could send, because the device on the other end was not ready. High TxWait means congestion." },
  slowdrain: { term: "Slow drain", text: "A device that takes data too slowly and holds up the switch, slowing other servers on the same network." },
  crc: { term: "CRC errors", text: "Corrupted data on a link, usually a bad cable or optic (SFP). Needs a hardware check." },
  b2b: { term: "Buffer credits", text: "How a SAN link paces traffic. Lost or zero credits stop traffic on that link." },
  portchannel: { term: "Port-channel", text: "Several cables bundled into one link. If one cable fails, traffic keeps flowing on the others, just with less bandwidth." },
  uplink: { term: "Uplink", text: "A cable from the UCS fabric interconnect to an MDS switch. The blade servers' storage traffic leaves through these." },
  isl: { term: "ISL", text: "Inter-switch link: a cable between two SAN switches." },
  zone: { term: "Zone", text: "A SAN switch rule that says which server can talk to which array port. A port in no zone reaches nothing." },
  masking: { term: "Masking", text: "The array's rule for which servers may see which LUNs." },
  portgroup: { term: "Port group", text: "The array ports a masking view lets servers use." },
  path: { term: "Path", text: "One route from the server to a LUN: HBA, switch, array port. Several paths give redundancy and speed." },
  sdc: { term: "SDC", text: "The PowerFlex driver in ESXi. PowerFlex disks travel over the IP network, not through the SAN switches." },
  sds: { term: "SDS", text: "A PowerFlex storage server. Many of them together hold the data." },
  powerflex: { term: "PowerFlex", text: "Dell storage built from many servers over the IP network (software-defined)." },
  powermax: { term: "PowerMax", text: "Dell's high-end storage array, connected through the SAN." },
  netapp: { term: "NetApp", text: "NetApp ONTAP storage. Its LUNs live inside volumes." },
  volume: { term: "Volume", text: "A unit of storage on the array. On NetApp a volume holds LUNs; on PowerFlex a volume is the disk itself." },
  aggregate: { term: "Aggregate", text: "A NetApp group of physical disks that volumes live on." },
  qos: { term: "QoS limit", text: "A speed cap set on the storage. When a workload hits it, the array slows it down on purpose." },
  iolimit: { term: "Host I/O limit", text: "A PowerMax speed cap on a storage group. Hitting it slows the VMs on purpose." },
  srdf: { term: "SRDF", text: "PowerMax replication to another array. In synchronous mode every write waits for the remote copy." },
  writepending: { term: "Write pending", text: "Writes held in the array's cache waiting to reach disk. Near its limit, the array slows new writes." },
  rebuild: { term: "Rebuild", text: "The storage re-copies data after a disk or server failed. It is busy until it ends and everyone on it can be slower." },
  multipath: { term: "Multipathing", text: "How ESXi spreads I/O over all paths. 'Round Robin' uses all of them; 'MRU' or 'Fixed' uses only one." },
  pvc: { term: "PVC", text: "An OpenShift volume claim: the disk a pod asked for." },
  pv: { term: "PV", text: "An OpenShift persistent volume: the real disk behind a claim." },
  naa: { term: "NAA / WWN", text: "A LUN's or port's world-wide unique ID. Use it to find the same object in vCenter, the array or the switch." },
  wwn: { term: "WWN", text: "World-wide name: the unique address of an HBA or array port on the SAN, like a MAC address." },
  peak: { term: "Peak", text: "The worst moment: short spikes that an average hides." },
  outstanding: { term: "Queued I/O", text: "Reads and writes waiting their turn. A long queue means the disks cannot keep up." },
  cpuready: { term: "CPU ready", text: "Time the VM waited for a CPU. High CPU ready feels like slowness but is not storage." },
  ect: { term: "ECT", text: "Exchange completion time: how long one I/O takes end to end, as the SAN switch measures it." },
  dal: { term: "DAL", text: "Data access latency: the array's share of that time, from the switch's view." },
  vmminus: { term: "VM minus array", text: "Time added before the storage array: in the guest OS, the ESXi host and the SAN network. High means the array is not the cause." },
  utilisation: { term: "Utilisation", text: "How full a link or port is, as a share of its speed. Near 100% it queues traffic." },
  wwpn: { term: "WWPN", text: "The unique address of one HBA port or array port on the SAN, like a MAC address on a network. Zones list these." },
  vsan: { term: "VSAN", text: "A virtual SAN inside a switch: devices in different VSANs cannot talk to each other." },
  fcid: { term: "FCID", text: "The short address a switch gives a device when it logs in. It changes if the device moves to another port." },
  flogi: { term: "Login (FLOGI)", text: "When an HBA or array port connects, it logs in to the switch. No login means the cable, port or device is down." },
  alias: { term: "Device-alias", text: "A friendly name the SAN team gives a WWPN, such as the host and HBA name." },
  zoneset: { term: "Zoneset", text: "The set of zones a fabric uses right now. Only the active zoneset counts." },
  vhba: { term: "vHBA", text: "A virtual HBA that UCS gives a blade server. It reaches the SAN through a fabric interconnect." },
  sfp: { term: "Optic (SFP)", text: "The small plug-in module that turns the electric signal into light for the fibre cable. A failing one causes errors or a down link." },
  pinning: { term: "Pinning", text: "Which uplink UCS sends a server's storage traffic through. If that uplink fails, UCS moves the server to another one." },
  creditloss: { term: "Credit loss", text: "The switch lost track of a link's buffer credits and had to reset the link. Each one pauses traffic for a moment." },
  nxos: { term: "NX-OS", text: "The software release that runs on a Cisco MDS switch." },
  licence: { term: "Licence", text: "Switch features such as extra ports or SAN analytics need a licence. When it ends, the feature stops." },
  busy: { term: "Busy", text: "How full the link is: traffic as a share of its top speed. Over about 80% the link starts to slow things down." },
  eport: { term: "E port", text: "A switch port that connects to another switch (one end of an ISL)." },
  snapshot: { term: "Snapshot", text: "A point-in-time copy kept by the array. Many snapshots can make writes slower." },
};

export const glossary: Readonly<Record<string, Entry>> = g;

// Words that <Plain> finds in running text, longest first so "storage group" wins over "group".
// Only words with a clear single meaning: "path" or "volume" in passing are left alone.
const auto: [RegExp, string][] = [
  [/\bstorage groups?\b/i, "sg"],
  [/\bfront[- ]end\b/i, "fe"],
  [/\bTxWait\b/, "txwait"],
  [/\bslow[- ]drain\b/i, "slowdrain"],
  [/\bCRC\b/, "crc"],
  [/\b(?:B2B|buffer) credits?\b/i, "b2b"],
  [/\bHBAs?\b/, "hba"],
  [/\bfabric interconnect\b|\bFI-[AB]\b/, "fi"],
  [/\bfabrics?\b/i, "fabric"],
  [/\bSRP\b/, "srp"],
  [/\bdirectors?\b/i, "director"],
  [/\bISLs?\b/, "isl"],
  [/\bzon(?:e|es|ed|ing)\b/i, "zone"],
  [/\bmasking(?: view)?\b/i, "masking"],
  [/\bport group\b/i, "portgroup"],
  [/\bRDMs?\b/, "rdm"],
  [/\bLUNs?\b/, "lun"],
  [/\bdatastores?\b/i, "datastore"],
  [/\bESXi\b/, "esxi"],
  [/\bIOPS\b/, "iops"],
  [/\bSDC\b/, "sdc"],
  [/\bSDS\b/, "sds"],
  [/\baggregates?\b/i, "aggregate"],
  [/\bQoS\b/, "qos"],
  [/\bhost I\/O limit\b/i, "iolimit"],
  [/\bSRDF(?:\/S)?\b/, "srdf"],
  [/\bwrite pending\b/i, "writepending"],
  [/\brebuild(?:ing)?\b/i, "rebuild"],
  [/\bRound Robin\b|\bMRU\b/, "multipath"],
  [/\bPVCs?\b/, "pvc"],
  [/\bsnapshots?\b|\bSnapVX\b/i, "snapshot"],
  [/\bCPU ready\b/i, "cpuready"],
  [/\boutstanding I\/O\b|\bqueued I\/O\b/i, "outstanding"],
  [/\bECT\b/, "ect"],
  [/\bDAL\b/, "dal"],
  [/\bVM minus array\b/i, "vmminus"],
  [/\butili[sz]ation\b/i, "utilisation"],
  [/\bWWPNs?\b|\bpWWNs?\b/, "wwpn"],
  [/\bVSANs?\b/, "vsan"],
  [/\bFCIDs?\b/, "fcid"],
  [/\bFLOGI\b/, "flogi"],
  [/\bdevice-alias(?:es)?\b/i, "alias"],
  [/\bzonesets?\b/i, "zoneset"],
  [/\bvHBAs?\b/, "vhba"],
  [/\bSFPs?\b|\boptics?\b/i, "sfp"],
  [/\bpinn(?:ed|ing)\b/i, "pinning"],
  [/\bcredit[- ]loss\b/i, "creditloss"],
  [/\bNX-OS\b/, "nxos"],
  [/\blicen[cs]es?\b/i, "licence"],
];

export type Piece = string | { text: string; k: string };

/** Splits text into plain pieces and glossary words; each glossary word is marked once (its first time). */
export function splitTerms(text: string, seen: Set<string> = new Set()): Piece[] {
  const out: Piece[] = [];
  let rest = text;
  for (;;) {
    let best: { i: number; len: number; k: string } | null = null;
    for (const [re, k] of auto) {
      if (seen.has(k)) continue;
      const m = re.exec(rest);
      if (m && (best == null || m.index < best.i || (m.index === best.i && m[0].length > best.len))) best = { i: m.index, len: m[0].length, k };
    }
    if (!best) break;
    if (best.i > 0) out.push(rest.slice(0, best.i));
    out.push({ text: rest.slice(best.i, best.i + best.len), k: best.k });
    seen.add(best.k);
    rest = rest.slice(best.i + best.len);
  }
  if (rest) out.push(rest);
  return out;
}
