// Plain language for the "Why is it slow" causes (docs/diagnosis.md codes), for people who are not
// storage experts: what is wrong in everyday words, which team can fix it, and what the reader can do now.

export type Team = "storage" | "san" | "vmware" | "app";

export const teamName: Record<Team, string> = {
  storage: "Storage team",
  san: "SAN network team",
  vmware: "VMware team",
  app: "VMware team or the app owner",
};

export type PlainCause = { what: string; team: Team; todo: string };

const byCase: Record<string, PlainCause> = {
  "pmax-io-limit": { what: "The storage has a speed cap (host I/O limit) on this storage, and the load is hitting it.", team: "storage", todo: "Ask the storage team to raise the limit, or move part of the load elsewhere." },
  "pmax-fe-director": { what: "The array's front end, shared with many other servers, is overloaded.", team: "storage", todo: "Tell the storage team; it usually eases when the busy workload (often a backup) ends." },
  "port-one-of-n": { what: "One of the several array ports this VM uses is busy or slow, the others are fine.", team: "storage", todo: "Ask the storage team to look at that port (who else uses it) and check the VM's path policy is round robin." },
  "port-all-busy": { what: "Every array port this VM uses is busy or slow.", team: "storage", todo: "Ask the storage team to add array ports or spread the load." },
  "pmax-fe-port": { what: "One of the array's front-end ports is overloaded.", team: "storage", todo: "Ask the storage team to spread the load over more array ports." },
  "pmax-pool": { what: "The array's disks (its back end) are overloaded, for every server on it.", team: "storage", todo: "Tell the storage team. Nothing to change on the VM." },
  "pmax-write-pending": { what: "The array's write cache is almost full, so it holds new writes back.", team: "storage", todo: "Tell the storage team. Large write jobs (backups, loads) make it worse." },
  "pmax-srdf-sync": { what: "Each write waits for a copy at the other site (synchronous replication).", team: "storage", todo: "Ask the storage team to check the replication link and the remote array." },
  "pmax-group-load": { what: "Its storage is doing much more work than usual: the workload grew.", team: "app", todo: "Check what the application is doing now (batch job, backup, report). The storage is answering the extra work." },
  "pmax-group": { what: "The storage it lives on is slow, and the rest of the path is fine.", team: "storage", todo: "Tell the storage team the storage group name below." },
  "host-over-group": { what: "Most of the delay is added in the VM or its ESXi host; its storage is a little slow too.", team: "vmware", todo: "Check the VM and its ESXi host first, then tell the storage team the storage group name below." },
  "pmax-few-devices": { what: "A few of its disks (LUNs) on the array are slow; the rest are fine.", team: "storage", todo: "Tell the storage team which LUNs: they are in the details below." },
  "pf-rebuild": { what: "PowerFlex is rebuilding after a failure, which slows everyone on it for a while.", team: "storage", todo: "Usually nothing: it recovers when the rebuild ends. Tell the storage team if it lasts." },
  "pf-degraded": { what: "PowerFlex storage is not fully protected after a failure; a rebuild is due.", team: "storage", todo: "Tell the storage team now: a second failure could lose data." },
  "pf-rebalance": { what: "PowerFlex is moving data between its servers.", team: "storage", todo: "Usually nothing: it eases when the move ends." },
  "pf-disk": { what: "One disk in the PowerFlex pool is slow and holds up the rest.", team: "storage", todo: "Tell the storage team: the disk may need replacing." },
  "pf-pool-load": { what: "The PowerFlex pool is busier than usual.", team: "storage", todo: "Tell the storage team; check if your app started a heavy job." },
  "pf-sds-network": { what: "Writes are slow and reads are fine: the network between PowerFlex servers is slow.", team: "storage", todo: "Tell the storage team (PowerFlex network)." },
  "pf-volume": { what: "Its PowerFlex volume is slow while the pool and disks are fine: network or a busy PowerFlex server.", team: "storage", todo: "Tell the storage team the volume name below." },
  "vast-nodes-down": { what: "Some VAST nodes are down, so the rest of the VAST cluster carries all the work.", team: "storage", todo: "Tell the storage team which VAST cluster." },
  "vast-cluster": { what: "The whole VAST cluster is slow, not only this disk.", team: "storage", todo: "Tell the storage team the VAST cluster name below." },
  "vast-volume": { what: "Its VAST volume is slow while the VAST cluster is fine: a QoS limit or the network to VAST.", team: "storage", todo: "Tell the storage team the volume name below." },
  "na-fcp-port": { what: "A NetApp port to the servers is overloaded.", team: "storage", todo: "Tell the storage team (NetApp FC port)." },
  "na-misaligned": { what: "Writes are not aligned to the storage blocks, so NetApp does extra work for each one.", team: "vmware", todo: "Check the disk partition alignment in the guest or the LUN OS type." },
  "na-throttle": { what: "A speed cap (QoS limit) on the NetApp LUN or its volume is slowing it on purpose.", team: "storage", todo: "Ask the storage team to raise the QoS limit if the load is expected." },
  "na-qosmin": { what: "Other NetApp volumes have guaranteed speed and get served first.", team: "storage", todo: "Tell the storage team." },
  "na-disk": { what: "The NetApp disks are busy.", team: "storage", todo: "Tell the storage team." },
  "na-network": { what: "NetApp is waiting on the network between it and the server.", team: "san", todo: "Tell the SAN network team." },
  "na-node": { what: "The NetApp controller is overloaded.", team: "storage", todo: "Tell the storage team." },
  "na-aggr": { what: "The NetApp disk group (aggregate) is overloaded.", team: "storage", todo: "Tell the storage team." },
  "na-indirect": { what: "Its I/O takes the long way, through the NetApp controller that does not own the disk.", team: "vmware", todo: "Check the ESXi multipathing for this LUN (it should prefer the owning controller)." },
  "na-lun-load": { what: "Its NetApp LUN is doing much more work than usual: the workload grew.", team: "app", todo: "Check what the application is doing now." },
  "fi-uplink-down": { what: "Some of the server chassis' links to the SAN (UCS fabric interconnect uplinks) are down, and the rest are overloaded.", team: "san", todo: "Tell the SAN network and UCS teams: the down uplinks need their cable or optic (SFP) checked." },
  "fi-uplink-busy": { what: "The server chassis' links to the SAN (UCS fabric interconnect uplinks) are full.", team: "san", todo: "Tell the SAN network and UCS teams: spread the servers over more uplinks." },
  "fi-port-errors": { what: "A bad cable or optic between the server chassis and the SAN switch is corrupting data.", team: "san", todo: "Tell the SAN network and UCS teams: the uplink's cable or optic (SFP) needs replacing." },
  "fi-server-link": { what: "The link between one server blade and its UCS fabric interconnect (the blade's adapter, the chassis I/O module or the cable to the interconnect) is losing data.", team: "san", todo: "Tell the UCS team: the blade's adapter (VIC), its I/O module port or the cable to the fabric interconnect named below needs checking." },
  "fi-fault": { what: "UCS reports a fault on a link between the server chassis and the SAN.", team: "san", todo: "Tell the SAN network and UCS teams the fault below." },
  "fab-credit-loss": { what: "A SAN switch port is losing its traffic credits: a network fault.", team: "san", todo: "Tell the SAN network team the switch port below." },
  "fab-overload": { what: "A SAN network link is full.", team: "san", todo: "Tell the SAN network team the switch port below." },
  "fab-slow-drain-host": { what: "A slow device on the server side is holding up the SAN network.", team: "san", todo: "Tell the SAN network team; the host's HBA or interconnect may need a check." },
  "fab-slow-drain-array": { what: "The array port is slow to take data and holds up the SAN network.", team: "san", todo: "Tell the SAN network and storage teams." },
  "fab-crc": { what: "A bad cable or optic is corrupting data on the SAN network.", team: "san", todo: "Tell the SAN network team: the cable or optic (SFP) needs replacing." },
  "fab-between": { what: "Time is lost between the host and the array where no switch port shows it: on the server chassis' links to the SAN (UCS uplinks), or between switches where the path crosses them.", team: "san", todo: "Tell the SAN network team." },
  "fi-pc-imbalance": { what: "One of the server chassis' links to the SAN carries most of the traffic while the others idle.", team: "san", todo: "Tell the SAN network and UCS teams the port-channel and member below." },
  "fab-rxwait-host": { what: "A SAN switch is holding back the server chassis' traffic because it is congested elsewhere.", team: "san", todo: "Tell the SAN network team: find the congested port on that switch." },
  "fab-noisy-neighbour": { what: "Another server sends most of the traffic to the array port this VM uses.", team: "san", todo: "Tell the SAN network and storage teams the host named below." },
  "host-hba-one": { what: "One of the ESXi host's two SAN cards (HBAs), or its path, is slow; the other is fine.", team: "san", todo: "Tell the SAN network and VMware teams the HBA and switch port below." },
  "host-lun-one": { what: "One of the VM's disks (LUNs) is slow; its others are fine.", team: "storage", todo: "Tell the storage team the LUN below." },
  "host-lun-qdepth": { what: "The ESXi host lets too few requests go to this disk at once, so the rest wait in the host.", team: "vmware", todo: "The VMware team can raise the LUN queue depth (within the array vendor's guidance) or spread the busy VMs." },
  "host-psp-not-rr": { what: "The ESXi host sends this disk's I/O down one path only, instead of all of them.", team: "vmware", todo: "Set the LUN's path policy to Round Robin on the host." },
  "path-dead-events": { what: "Paths to its storage are failing (ESXi logs say so).", team: "san", todo: "Tell the SAN network and VMware teams now: if the last path fails, the VM loses its disk." },
  "lun-masking": { what: "The array stopped showing this disk to one of the host's two HBAs, so half its paths are gone.", team: "storage", todo: "Tell the storage team: add the host's HBA back to the LUN's initiator group, then rescan the host." },
  "host-queue-full": { what: "The array keeps answering 'busy', so ESXi slows down its I/O.", team: "storage", todo: "Tell the storage team (QUEUE FULL from the array)." },
  "host-wide": { what: "Many VMs on this ESXi host are slow while the storage is fine: the host is the problem.", team: "vmware", todo: "Check the host: its HBAs, driver, queues. Moving the VM to another host is a quick test." },
  "host-peer-outlier": { what: "This ESXi host is slower than the other hosts on the same storage.", team: "vmware", todo: "Check this host's HBAs, driver and paths. Moving the VM to another host is a quick test." },
  "host-queue": { what: "The VM sends more work than its virtual disks can take at once.", team: "app", todo: "Check the app's load; the VMware team can add virtual disk controllers (PVSCSI) or spread the disks." },
  "host-cpu": { what: "The VM is waiting for CPU, not for storage.", team: "vmware", todo: "The VMware team can move it to a less busy host or check its CPU settings." },
  "host-guest": { what: "The storage and the SAN are fine: the delay is inside the VM or its ESXi host.", team: "app", todo: "Check the app and the guest OS first; the storage is not the cause." },
};

/** Plain words for a diagnosis case; falls back by its prefix, so a new code still reads well. */
export function plainCause(code: string, layer = ""): PlainCause {
  if (byCase[code]) return byCase[code];
  if (code.startsWith("na-ems")) return { what: "NetApp logged a fault on this storage.", team: "storage", todo: "Tell the storage team (ONTAP event)." };
  if (code.startsWith("na-")) return { what: "The NetApp storage behind it is slow.", team: "storage", todo: "Tell the storage team." };
  if (code.startsWith("pf-")) return { what: "The PowerFlex storage behind it is slow.", team: "storage", todo: "Tell the storage team." };
  if (code.startsWith("pmax-")) return { what: "The PowerMax storage behind it is slow.", team: "storage", todo: "Tell the storage team." };
  if (code.startsWith("fab-") || layer === "host-port" || layer === "array-port" || layer === "flows") return { what: "The SAN network between the host and the array is slowing it.", team: "san", todo: "Tell the SAN network team." };
  if (code.startsWith("host-") || layer === "vm") return { what: "The delay is in the VM or its ESXi host, not the storage.", team: "vmware", todo: "Tell the VMware team." };
  return { what: "Something on its storage path is slow.", team: "storage", todo: "Open the details below." };
}

/** "31 ms, about 15 times its usual 2 ms": plain, rounded. */
export function plainSpeed(now: number | null | undefined, normal: number | null | undefined): string {
  if (now == null) return "";
  const f = (v: number) => (v < 10 ? (Math.round(v * 10) / 10).toString() : Math.round(v).toString());
  if (normal == null || !(normal > 0)) return `${f(now)} ms`;
  const x = now / normal;
  if (x >= 1.5) return `${f(now)} ms, about ${x >= 10 ? Math.round(x) : Math.round(x * 10) / 10} times its usual ${f(normal)} ms`;
  return `${f(now)} ms, as usual (${f(normal)} ms)`;
}

// A few words for the status pill next to the title ("Slow: host I/O limit").
const shortBy: Record<string, string> = {
  "pmax-io-limit": "host I/O limit", "pmax-fe-director": "busy array front end", "pmax-fe-port": "busy array port", "port-one-of-n": "one array port busy", "port-all-busy": "all array ports busy", "pmax-pool": "busy array disks",
  "pmax-write-pending": "array write cache full", "pmax-srdf-sync": "waits for replication", "pmax-group-load": "its load grew", "pmax-group": "storage group",
  "pmax-few-devices": "a few LUNs", "pf-rebuild": "PowerFlex rebuild", "pf-degraded": "PowerFlex degraded", "pf-rebalance": "PowerFlex rebalance", "pf-disk": "a slow PowerFlex disk",
  "pf-pool-load": "busy PowerFlex pool", "na-throttle": "NetApp QoS limit", "na-qosmin": "NetApp QoS", "na-disk": "busy NetApp disks", "na-node": "busy NetApp node", "na-aggr": "busy NetApp aggregate",
  "na-lun-load": "its load grew", "na-misaligned": "misaligned writes", "na-indirect": "wrong NetApp node", "fab-credit-loss": "SAN credit loss", "fab-overload": "full SAN link",
  "fab-slow-drain-host": "SAN slow drain", "fab-slow-drain-array": "SAN slow drain", "fab-crc": "bad cable or optic", "host-psp-not-rr": "one path only", "path-dead-events": "paths failing", "lun-masking": "LUN not shown to an HBA",
  "host-queue-full": "array busy (queue full)", "host-wide": "its ESXi host", "host-peer-outlier": "its ESXi host", "host-queue": "too much queued I/O", "host-cpu": "waits for CPU", "host-guest": "inside the VM or host", "host-over-group": "mostly the VM or host",
  "fi-pc-imbalance": "uneven UCS uplinks", "fab-rxwait-host": "SAN congestion spreading", "fab-noisy-neighbour": "busy neighbour host", "host-hba-one": "one slow HBA", "fi-server-link": "blade link errors", "host-lun-one": "one slow LUN", "host-lun-qdepth": "LUN queue too small",
};
export const shortCause = (code: string): string | undefined => shortBy[code];
