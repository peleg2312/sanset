# Deploying SANset (Helm + air-gap bundle)

## Install the 3 nodes (one command)
Plain-language picture of what runs where, the ports, the disk and what happens when a node dies:
[SANset on 3 nodes](https://claude.ai/artifact/ETUeTm8cKHmhUQtT4PMM8W) (private page, also in the project), and
[Layout on 3 nodes](#layout-on-3-nodes) below for the numbers.

**What you need first**
- 3 RHEL/Rocky 8 or 9 VMs: 16 vCPU, 32 GiB (fully reserved), one 600 GB disk on flash, DRS anti-affinity.
  Each with its own lowercase hostname (`hostnamectl set-hostname sanset-01`), a static IP on the same subnet,
  the clock synced to the site NTP (chronyd), swap off. With SELinux enforcing: `container-selinux` installed
  from the site's RHEL repo. RHEL 8: switch to cgroup v2 (see the check output).
- One free IP on that subnet for the UI (the virtual IP).
- Root SSH from node 1 to nodes 2 and 3 (a key: `ssh-copy-id root@<node>`), or a sudo user, or no SSH at all
  (`JOIN=manual`, below).
- The bundle `sanset-bundle-<version>.tar.gz`, unpacked on node 1.

**Install**
```
tar xzf sanset-bundle-<version>.tar.gz && cd sanset-bundle-<version>
cp cluster.env.example cluster.env               # 3 node IPs (node 1 first), virtual IP, network card
cp site-values.example.yaml site-values.yaml     # kuparashit API, AD sign-in, your Harvest (can be filled later)
sudo ./install.sh check                          # optional: read-only checks of this node
sudo ./install.sh cluster
```
`cluster` does, in order (each step prints what it does, and the whole run is safe to repeat):
1. Checks the bundle (SHA256SUMS) and node 1: CPU, RAM, free disk, swap, NTP, cgroup v2, `/tmp` exec, hostname
   (valid, unique, resolves), DNS server, default route, node IP and network card, k3s' pod and service ranges
   (10.42.0.0/16, 10.43.0.0/16) not used by the nodes or the virtual IP, SELinux packages, firewalld,
   free ports (6443, 2379-2380, 10250, 9440, 30081, 30427). `FAIL` stops with the fix; `WARN` goes on.
2. Over SSH: copies the bundle to nodes 2 and 3 (`/opt/sanset/`), runs the same checks there, and checks the
   three hostnames differ and the clocks are within 2 s.
3. Node 1: writes `/etc/rancher/k3s/config.yaml.d/50-sanset.yaml` (cluster token, node IP, kubelet reservations,
   etcd snapshots every 6 h kept 7 days, traefik off, flannel vxlan), runs preflight (opens
   firewalld ports, trusts the pod and service networks and the 3 node IPs, NetworkManager, SELinux policy, tuned profile and kernel settings: [Node tuning](#node-tuning-what-the-install-sets-and-why)), installs k3s with embedded etcd (`--cluster-init`) and kube-vip, loads the images, installs
   the upgrade agent.
4. Nodes 2 and 3, one after the other (etcd adds members one by one): the same, joining node 1.
5. Helm: namespace, the credentials Secret (from `CREDENTIALS_DIR`, or empty for now), the CA ConfigMap (from
   `CA_DIR`) and the UI's TLS Secret (from `TLS_CERT`/`TLS_KEY`), `helm upgrade --install` with your values and
   the virtual IP. If the values name a CA ConfigMap/Secret or TLS Secret that is neither given nor there, it
   stops before Helm and says which (the pods would wait for it, and the api stops on a missing `ca_file`).
6. Waits until every pod runs (the api pods turn Ready after the collector's first topology).
7. Prints the health summary (`sudo ./install.sh status` prints it again any time): nodes, etcd members, pods
   per node, volumes, whether the UI answers on the virtual IP and the NodePort, the upgrade agent, and
   `ALL GOOD` or a list of what to look at.

The cluster token is made once on node 1 and kept in the drop-in (mode 0600); a second run reuses it, keeps k3s
running (restarting a node, one at a time, only if its drop-in changed) and runs `helm upgrade`.

**No SSH between the nodes:** `JOIN=manual` in `cluster.env`. `cluster` sets up node 1, then prints one line
to paste on node 2 and then node 3 (inside a copy of the bundle there) and waits for both:
```
sudo env NODES='10.10.20.11 10.10.20.12 10.10.20.13' VIP_INTERFACE=ens192 ... SANSET_TOKEN=... \
  SANSET_SERVER=https://10.10.20.11:6443 ./install.sh node join
```
It holds the cluster token: paste it, do not save it.

**Credentials.** Put one file per password in a folder (file name = Secret key: `aria-1`, `unisphere-1`,
`harvest-credentials.yaml`, ...), set `CREDENTIALS_DIR` to it and run `cluster` again; it updates the Secret
`sanset-credentials`. Sources can also be added on Settings > Sources afterwards.
The CA files of the sources and AD go in another folder, `CA_DIR` (ConfigMap `sanset-ca`, mounted at
`/etc/sanset/ca`); the UI's certificate in `TLS_CERT` and `TLS_KEY` (Secret `sanset-tls`). The namespace does not
exist before the first run, so let `cluster` make them rather than `kubectl` by hand.

**Lab or smaller VMs:** `CPU_MIN`, `MEM_MIN_GIB`, `DISK_MIN_GB` in `cluster.env` lower the hard limits;
`NODES` with one IP makes a one-node lab (no redundancy).

Tested in the cloud sandbox on 3 systemd containers (Ubuntu, no SELinux or firewalld there): checks, SSH copy,
k3s with embedded etcd on 3 members, both joins, image import, agents, Helm install and upgrade, summary,
re-run and one node stopped (API keeps working on 2 of 3). Pods themselves cannot start in that sandbox (its
kernel refuses `oom_score_adj`), and SELinux, firewalld and kube-vip on real RHEL are first tried on site.

The single steps it runs are still there for doing it by hand: [Air-gap bundle](#air-gap-bundle).

## What runs
| Component | Kind | Replicas | Storage | Notes |
|---|---|---|---|---|
| `sanset collector` | StatefulSet | 2 | 20 Gi PVC each (topology.db, inventory) | One active via the Lease `<release>-collector`. The standby proxies `/topology.db` to the leader (`collector.peer_service`), so the API can poll either pod. |
| `sanset api` + UI | Deployment | 3, one per node | emptyDir (kept across container restarts, re-downloaded when the pod moves) | Ready once a topology snapshot is loaded. NodePort 30081 by default. |
| VictoriaMetrics single-node | StatefulSet | 2, on different nodes | 300 Gi PVC each | Retention 1y, dedup 1m. Each holds a full copy. |
| vmagent | StatefulSet | 2, on different nodes | 40 Gi PVC each (on-disk queue, 16 GiB per target) | Writes every sample to both VictoriaMetrics. Scrapes the pods of this release annotated `sanset.io/scrape`. |
| vmfine (20 s store) | StatefulSet | 2, on different nodes | 150 Gi PVC each | vCenter's 20 s VM samples, 30 days, dedup 20 s ([docs/vcenter.md](vcenter.md#20-s-for-30-days-gilad-2026-12-14)). The collector writes both copies; the API reads both. `vmfine.enabled: false` turns it off. |
| vmauth | Deployment | 2 | none | Read paths only (query, query_range, query_exemplars, series, labels, label values, metadata, status/buildinfo; no export, import or admin), first available VictoriaMetrics, retry on 5xx. Every read signs in: Grafana with basic auth, SANset with a token ([docs/grafana.md](grafana.md#sign-in-to-sansets-vmauth)). NodePort 30427 for Grafana. |
| Harvest | not on these nodes | | | **The site's own Harvest, on its own VM.** SANset only reads it (its database, or its exporter ports through vmagent): [Use the Harvest you already have](#use-the-harvest-and-victoriametrics-you-already-have). The chart can still run pollers (`harvest.pollers`), but the site layout and the bundle leave them out. |

Sizing, placement and resources for the site's 3 nodes: [Layout on 3 nodes](#layout-on-3-nodes) below.

## Layout on 3 nodes
Site: 3 k3s nodes, each a server (control plane + etcd) and a worker, 16 vCPU, 32 GiB RAM (fully reserved),
600 GB on a flash datastore, DRS anti-affinity. Kept back per node for the OS, k3s and etcd: 2 vCPU and 4 GiB
(kubelet reservations below) plus the 500 Mi memory eviction margin, so each node offers 14 vCPU and about
27.5 GiB to pods.

| Component | Replicas | Placement | CPU request / limit | Memory request / limit | Storage |
|---|---|---|---|---|---|
| api + UI | 3 | one per node: required anti-affinity, plus a soft spread | 3 / 8 | 6 Gi / 6 Gi | emptyDir, ≤ 10 Gi (snapshot) |
| collector | 2 (1 active) | required anti-affinity | 1 / 4 | 4 Gi / 4 Gi | 20 Gi PVC each |
| VictoriaMetrics | 2 | required anti-affinity | 4 / 4 (Guaranteed) | 8 Gi / 8 Gi | 300 Gi PVC each |
| vmagent | 2 | required anti-affinity | 0.5 / 2 | 1.5 Gi / 1.5 Gi | 40 Gi PVC each (queue) |
| vmfine (20 s store, 30 days) | 2 | required anti-affinity | 0.5 / 2 | 2 Gi / 2 Gi | 150 Gi PVC each |
| vmauth | 2 | preferred anti-affinity | 0.1 / 1 | 256 Mi / 256 Mi | none |
| Harvest | none: the site's own Harvest VM | | | | |
| **Total** | 13 pods | | **21.2 vCPU** of 42 | **49.5 Gi** of 84 (limits the same) | ~1,020 Gi of PVCs |

The busiest node (an api, a collector, a VictoriaMetrics, a vmagent, a vmfine and a vmauth) asks 9.1 vCPU and
22 Gi of its 14 vCPU and 27.5 Gi. With one node down, the busiest survivor (also the second vmauth) asks 9.2 vCPU
and 22 Gi.
Harvest runs on the site's own VM, so none of its pollers sit here. Every value is in `values.yaml`.

**The api is the biggest pod on purpose.** All the work is on the server so the browser stays light: the api
precomputes every page's first answer after each topology swap and every 5 minutes (the warm pass,
docs/backend.md), keeps them in memory and serves each page from there in a few milliseconds. It gets the most
CPU (request 3, limit 8: a warm pass or a burst of users uses 8 cores, and the rest of the node stays free) and
6 Gi (two open snapshots for 2 minutes after a swap, the answer caches and SQLite's page cache, with room to
spare: about 0.5 Gi in use at full scale in the demo). Collector and VictoriaMetrics stay safe: their requests
are reserved for them whatever the api does (CPU requests are guaranteed shares, memory request = limit), and
the api's CPU limit stops it from taking the whole node.

**Why this way**
- **Memory request = limit** for SANset and VictoriaMetrics: the scheduler never overcommits memory, so a busy
  node cannot OOM-kill them. CPU limits are well above requests: work bursts (topology build, heavy queries) use
  the idle cores, while one runaway pod cannot starve etcd.
- **Go runtime from the limits.** `GOMAXPROCS` comes from `limits.cpu` (8 for the api, 4 for the collector;
  `resourceFieldRef` with divisor 1 rounds a fractional limit up) and `SANSET_MEMORY_LIMIT` from `limits.memory`;
  sanset sets `GOMEMLIMIT` to 85% of it, leaving the rest for SQLite's own allocations and mapped pages. Since
  Go 1.25 (SANset builds with 1.26) the runtime also sets `GOMAXPROCS` from the cgroup CPU limit by itself (the
  limit rounded up, never more than the node's CPUs) and follows changes to it, so the env is belt and braces:
  it gives the same number, and keeps it right if the image is ever built with an older Go. Without the env the
  default would be the node's 16 CPUs, which under an 8-CPU limit means throttling. Go does not read the memory
  limit itself, hence `SANSET_MEMORY_LIMIT`. VictoriaMetrics, vmagent and vmauth read the cgroup limits
  themselves.
- **api: 3, one per node, no HPA.** Any node answers the NodePort; the load is a few dozen users on a local
  SQLite file, far below one pod's capacity, so scaling out buys nothing and a 4th pod has no node. The snapshot
  sits in an emptyDir, not a PVC: a PVC would pin the pod to a node and holds nothing the collector cannot send
  again in seconds, while emptyDir survives container restarts, so a restarted container serves its last
  snapshot at once (`resume()`) even if no collector answers. Probes: a startup probe (TCP, up to 2 minutes);
  readiness `/readyz` = a snapshot is loaded and the first warm pass has ended, at most 2 minutes after it (an api without one gets no traffic but is never restarted for it);
  liveness = TCP only, so a collector outage never restarts the api. `preStop` sleeps 5 s so the Service drops
  the pod before it stops accepting connections (Kubernetes 1.30+ `sleep` action; the image has no shell), then
  the server drains for 5 s within a 30 s grace period. Rolling update `maxSurge 0, maxUnavailable 1`; PDB keeps 2.
- **collector: 2, Lease.** The leader builds `topology.db` on its PVC and serves it on the `<release>-collector`
  Service; a standby that gets the request proxies it to the leader through the headless peer Service. Losing the
  leader's node: the standby takes the Lease within 15 s. The API never stops: running replicas keep their loaded
  snapshot (a failed or refused download changes nothing). A new leader's own `topology.db` and saved inventories
  date from its last term, so until it has built one itself it answers `304 Not Modified` to replicas that hold a
  snapshot and serves its file only to replicas that have none, and it waits `collector.topology_warmup` (6 min,
  one source cycle) before that first build. A file of another topology schema (left by another release) is no use
  to its replicas, so then it builds at once, and a replica that names its schema (`X-Sanset-Schema`) gets
  `409` instead of a file it cannot open (docs/upgrades.md). 4 Gi: ~300 MB last-value store for 1M series plus a topology
  build of ~1.6M objects with SQLite and FTS5.
- **VictoriaMetrics: 2 independent single-node copies** on different nodes, local-path PVCs. vmagent writes every
  sample to both; vmauth reads `first_available` and retries on 5xx, so reads survive one copy down. Sizing per the
  VictoriaMetrics capacity-planning docs: they give no fixed RAM per series and say to measure, and to keep
  **50% of RAM free, 50% of CPU spare and at least 20% of the disk free**. 1M active series and ~20k samples/s are
  tiny next to the single-node figures they publish (1.5M+ samples/s, 50M+ active series on one node), so 8 Gi
  and 4 vCPU (requests = limits, whole cores, as VictoriaMetrics advises for stateful parts) leave that headroom with room for heavy heatmap and Grafana queries. Caches take 60% of the
  limit by default (`-memory.allowedPercent`).
- **Disk for VictoriaMetrics.** Assumed series mix: ~600k SANset series written every 5 min (one sample per 5 min
  survives the 1-minute dedup) = 2,000 samples/s, and ~400k Harvest series scraped every minute by both vmagents
  = 13,300 samples/s ingested, 6,700/s stored after dedup. That is ~16-20k samples/s ingested and ~8,700/s stored,
  750M samples a day. At ~0.8 byte per sample (an assumption: VictoriaMetrics' case studies show well under 1 byte
  for gauges like these; its docs say to extrapolate from a day of real data) that is 0.6 GB/day, 220 GB for
  1 year, plus a few GB of index, divided by 0.8 for the free-space rule: ~280 GB, so 300 Gi. Check after the first
  day: `du -sh /storage` × 365. Harvest is most of it: if the site's ONTAP has fewer series, or you accept
  5-minute Harvest samples, the volume can shrink.
- **vmagent: 2, on-disk queue.** Each vmagent sends ~9k samples/s (the collector's pushes go to one of them, both
  scrape). 16 GiB per target holds several days of one VictoriaMetrics being down; two targets plus room = 40 Gi.
- **Harvest: not here.** The site already runs Harvest on its own VM; SANset reads it and never polls ONTAP
  itself. (Should the chart ever run pollers, `harvest.pollers`, it is one pod per ONTAP cluster, Harvest's own model.)
- **PriorityClasses** `<release>-critical` (100000: api, collector, VictoriaMetrics, vmagent, vmauth) and
  `<release>-harvest` (10000, `preemptionPolicy: Never`). If a node is ever short of room, pollers wait,
  SANset does not. `priorityClasses.create: false` with names reuses classes the site already has. The api
  does not get a class above the collector and VictoriaMetrics: it is one of three identical, stateless
  replicas (one per node, so a pending one has no other node to go to anyway), while the collector and
  VictoriaMetrics hold the data; a higher api class could only ever preempt them, which is the wrong way round.
- **PDBs**: api keeps `replicas - 1`, every other pair keeps 1, `unhealthyPodEvictionPolicy: AlwaysAllow` so a
  crash-looping pod never blocks a drain. Drain one node at a time.
- **Storage.** local-path on flash for everything (`global.storageClass`, or per component
  `<component>.persistence.storageClass`). local-path does not enforce sizes; the sizes say what to plan for.
  **One 600 GB disk per node is enough.** Per node at most: VictoriaMetrics 300 + vmagent 40 + collector 20 +
  api 10 = 370 GB of data, plus ~60 GB for the OS, k3s, images and etcd = ~430 GB, leaving ~170 GB (28%) free.
  The 20 s store (vmfine) adds ~75 GB per node in steady use, up to ~150 GB for a few days after a month turns
  (VictoriaMetrics frees a past month whole); it stops taking samples when the disk has under 150 GB free, so it
  gives way before the main store does.
  Because data and etcd share the disk, VictoriaMetrics stops taking writes when the disk has less than 120 GB free
  (`victoriametrics.minFreeDiskSpace`, `-storage.minFreeDiskSpaceBytes`); vmagent queues meanwhile, so etcd and
  the OS never run out of space. 120 GB sits above the kubelet's eviction line (`nodefs.available<10%` = 60 GB of
  600 GB), so VictoriaMetrics stops before the kubelet starts evicting pods. With a bigger or smaller disk keep
  `minFreeDiskSpace` at about 20% of it. Alert on node disk use above 80% in Grafana.
- **Query limits.** SANset's estate-wide queries are larger than VictoriaMetrics' defaults allow. The chart sets
  (`victoriametrics.search`):
  `-search.maxQueryLen=262144 -search.maxQueryDuration=5m -search.maxSamplesPerQuery=5000000000
  -search.maxUniqueTimeseries=3000000 -search.maxSeries=3000000`, and `-dedup.minScrapeInterval=1m`
  (`dedupInterval`). **An external VictoriaMetrics needs the same flags** (single-node: on the binary;
  cluster: on vmselect, and `-dedup.minScrapeInterval=1m` on vmselect and vmstorage). Without them some pages
  fail with "query too long", "exceeds -search.maxUniqueTimeseries" or time out.
  Late samples need no flag: SANset stores the source's time (Aria, Unisphere: 5-15 minutes old when it lands), and
  VictoriaMetrics caches answers older than 5 minutes, so a chart range that reaches into the last 45 minutes is
  asked in two parts, the older part from the cache and the last 45 minutes with `nocache=1`
  (`internal/metrics/query.go` freshCut). Works on any VictoriaMetrics with its default flags, single-node or
  cluster. The chart's own VictoriaMetrics also gets `-search.cacheTimestampOffset=30m` (`victoriametrics.search`).
- **Metrics retention.** 1 year (`victoriametrics.retention: 1y`) is about 220 GB per copy at the assumed series
  mix and fits. Expected disk use per copy: ~0.6 GB/day, ~110 GB at 6 months, ~220 GB at 1 year. Measure after the
  first week (`vm_data_size_bytes`) and lower retention to `6M` if the real rate is higher. With an external
  VictoriaMetrics (below) none of this disk is used on the nodes: each node then holds ~70 GB of SANset data.
- **NetworkPolicy** (checked for this layout): VictoriaMetrics accepts only vmagent and vmauth; vmagent only the
  collector and itself; the collector only the API, the other collector and vmagent (`/topology.db`, on-demand
  reads, the leader proxy, scrapes); Harvest only vmagent. The API and vmauth stay open for users and Grafana.
  Kubelet probes come from the pod's own node, which k3s' policy controller (kube-router) accepts. Egress is open: the
  collector and Harvest reach the sources.

**Reaching the UI: a virtual IP.** Users open `http://<virtual IP>/`. kube-vip (in the bundle, ARP mode, one
small pod per node) holds the address on one node and moves it to another within a few seconds when that node
goes down, so nobody changes bookmarks. It needs one free IP on the nodes' subnet and nothing else: no BGP, no
external load balancer. `./install.sh cluster` sets it up from `VIP` and `VIP_INTERFACE` in `cluster.env`; by hand: `VIP_INTERFACE=<nic> ./install.sh k3s-node ...` on every node (this also
turns off k3s' built-in service load balancer, which kube-vip replaces) and `api.service.virtualIP: <ip>` in the
values. `http://<any node IP>:30081` keeps working as a fallback. A site ingress or F5 in front works too
(`api.ingress`), but the virtual IP needs nothing outside the cluster. Without either, users must switch to
another node's IP when a node is down.

**One node down (N-1).** Degrades gracefully, nothing is lost:
- etcd keeps quorum (2 of 3); the cluster stays writable.
- api: 2 of 3 serve (the third cannot go to a node that already has one and stays Pending). The virtual IP moves
  to a surviving node within seconds; users on a bare node IP must switch to another node.
- collector, VictoriaMetrics, vmagent: the replica on the lost node stays Pending, because its local-path volume
  lives on that node. The other collector leads; the other VictoriaMetrics serves every read through vmauth;
  the other vmagent writes to both and queues for the missing one (16 GiB), which catches up when the node returns.
- vmauth reschedules onto the 2 nodes: the busiest survivor asks ~20 Gi of 27.5.
- Lose the node for good: delete the Pending pod's PVC (`kubectl delete pvc storage-<release>-vm-1`), and it
  starts empty on a surviving node; it fills from the queue, history stays in the other copy.
Two nodes down: etcd loses quorum. Running pods keep serving, nothing can be rescheduled until a node returns.

**Node preparation (each of the 3 VMs)**
- One 600 GB virtual disk on the flash datastore, paravirtual SCSI, ext4 or xfs with `noatime`. A second disk
  for pod data (~450 GB at `/var/lib/sanset-data`) is better isolation if it is ever available, but not needed.
  With SELinux enforcing, label such a folder like k3s' own storage before pods use it:
  `semanage fcontext -a -e /var/lib/rancher/k3s/storage /var/lib/sanset-data && restorecon -R /var/lib/sanset-data`
  (and point local-path at it); otherwise every pod with a volume there fails with "permission denied".
- Swap off (`swapoff -a`, and remove it from `/etc/fstab`). Full RAM reservation (already) means no ballooning.
  Time synced to the site's NTP (Leases and sample timestamps depend on it): chronyd on the site NTP servers, and
  VMware Tools periodic time sync off on these VMs (`vmware-toolbox-cmd timesync disable`) so the two never fight.
  If the clock is still set back, the collector waits for it to catch up (up to 15 min, log "clock went back")
  rather than write the same 5-minute slots twice; a bigger step is followed and logged as an error.
- k3s settings (`./install.sh cluster` writes them for you in `/etc/rancher/k3s/config.yaml.d/50-sanset.yaml`;
  by hand, put them in `/etc/rancher/k3s/config.yaml` before `./install.sh k3s-node`):
  ```yaml
  kubelet-arg:
    - system-reserved=cpu=1,memory=2Gi,ephemeral-storage=10Gi
    - kube-reserved=cpu=1,memory=2Gi
    - eviction-hard=memory.available<500Mi,nodefs.available<10%,imagefs.available<10%
  etcd-snapshot-schedule-cron: "0 */6 * * *"
  etcd-snapshot-retention: 28
  ```
  etcd is on the OS disk on flash; check `etcd_disk_wal_fsync_duration_seconds` p99 stays under 10 ms. Copy the etcd
  snapshots (`/var/lib/rancher/k3s/server/db/snapshots`) off the nodes.
- vSphere: keep the DRS anti-affinity rule, HA restart priority high for the 3 VMs, and their datastores on
  different arrays when possible.

## Node tuning (what the install sets, and why)
Checked against the vendors' own advice on 2026-12-08. `./install.sh cluster` (through `preflight` on each node)
sets the first four; the rest were looked at and left alone on purpose.

| Setting | Value | Why | Source |
|---|---|---|---|
| tuned profile | `virtual-guest` in a VM, `throughput-performance` on metal | Red Hat's profile for RHEL VMs: throughput-performance (CPU and disk for throughput) plus low swappiness | [RHEL 9: optimizing VM performance using TuneD](https://docs.redhat.com/fr/documentation/red_hat_enterprise_linux/9/html/configuring_and_managing_virtualization/optimizing-virtual-machine-performance-using-tuned_optimizing-virtual-machine-performance-in-rhel) |
| `/etc/sysctl.d/90-sanset.conf` | `fs.inotify.max_user_instances=8192`, `max_user_watches=1048576` | RHEL's 128 instances run out with kubelet, containerd and pods watching files | common k3s/Kubernetes node fix |
| same file | `vm.overcommit_memory=1`, `vm.panic_on_oom=0`, `kernel.panic=10`, `kernel.panic_on_oops=1` | what the kubelet expects; mmap-heavy Go and VictoriaMetrics never get a refused allocation while RAM is free; a hung kernel reboots instead of staying down | [k3s CIS hardening guide](https://docs.k3s.io/security/hardening-guide) |
| pod network | flannel `vxlan` (k3s default); `host-gw` only with `FLANNEL_BACKEND=host-gw` and all 3 nodes on node 1's subnet | vxlan wraps pod traffic in node-to-node UDP 8472, so it passes NSX SpoofGuard, distributed-firewall rules by IP and switch IP source guard. host-gw (plain routing, a little less CPU per packet, full 1500 MTU) sends packets with pod addresses (10.42.x) between the VMs, and any of those filters drops them silently: pods on different nodes cannot reach each other (DNS timeouts, the api never ready). The offline rig showed exactly that (docs/offline-install.md). SANset's traffic is small, so vxlan costs nothing noticeable. With firewalld the nodes trust each other's IPs. Fixed at the first install: a re-run never switches it | [k3s network options](https://docs.k3s.io/networking/basic-network-options) |
| VictoriaMetrics pods | CPU request = limit = 4, memory 8 Gi = 8 Gi | Guaranteed QoS, whole cores: stateful parts should have requests = limits and no fractional CPUs | [VictoriaMetrics best practices](https://docs.victoriametrics.com/victoriametrics/bestpractices/) |
| `check` warnings | VMXNET3 network card, Paravirtual SCSI disk, cgroup v2, swap off, NTP | the VMware paravirtual devices cost less CPU per packet and per I/O; swap off per k3s and VictoriaMetrics | VMware, k3s, VictoriaMetrics docs |

Already right, nothing to add: kubelet and system reservations and eviction thresholds (in the k3s drop-in);
`LimitNOFILE=1048576` on k3s (its install script); Go programs raise their own open-file limit (Go 1.19+), so
VictoriaMetrics and sanset need no ulimit change; `GOMAXPROCS`/`GOMEMLIMIT` from the pod limits; images
preloaded into every node (`./install.sh k3s`, re-imported at each k3s start); etcd's default heartbeat (100 ms)
and election timeout (1 s) suit nodes on one LAN, below 1 ms apart ([etcd tuning](https://etcd.io/docs/v3.5/tuning/)).

Left alone on purpose:
- **CPU manager `static` policy:** it pins whole cores only for Guaranteed pods and shrinks the shared pool the
  api bursts into (request 3, limit 8). The api's speed comes from bursting, so pinning would slow it.
- **etcd `ionice`:** etcd runs inside the k3s process, whose children (containerd and every pod) would inherit
  the same priority, and RHEL's `mq-deadline`/`none` schedulers on PVSCSI ignore it anyway.
- **Transparent huge pages:** RHEL's default is fine for Go 1.21.1+ and VictoriaMetrics; the Go GC guide only
  suggests `khugepaged/max_ptes_none=0` if memory grows after a Go upgrade, so it stays a fix to apply if seen.
- **Filesystem:** XFS (RHEL's default) or ext4 with the default `relatime`; VictoriaMetrics names no mount
  options and says no OS tuning is needed beyond open files.
- **CPU governor:** a VM has none; the ESXi host's power policy should be "High performance".
- **`protect-kernel-defaults`:** would stop the kubelet if anyone changes the sysctls above; more risk than gain here.

`SKIP_TUNING=1` leaves the tuned profile and sysctls alone (for a site whose own build sets them).

## Use the Harvest and VictoriaMetrics you already have
Both bundled parts are optional. Nothing changes for the sources: SANset still only reads them.

**Easiest: Settings, Metrics database tab.** Enter your VictoriaMetrics URL, or nothing for the built-in.
Enter Harvest exporters (`host:port`) or the URL of the database Harvest writes to (read only). Test, save.
It applies live, no helm; the built-in keeps a copy (docs/settings.md). The Helm values below are the
alternative that also drops the bundled pods.

**VictoriaMetrics.** Set `victoriametrics.external`:
```yaml
victoriametrics:
  external:
    enabled: true
    writeURLs: [http://vm01.corp.local:8428/api/v1/write]   # one per copy you keep
    readURL: http://vm01.corp.local:8428
    # username: sanset            # only if it sits behind vmauth or a proxy
    # passwordKey: vm-password    # key in credentials.existingSecret
    # caFile: ca.crt              # for https, a file in credentials.caSecret/caConfigMap
```
The chart then runs no VictoriaMetrics and no vmauth. SANset pushes into your VictoriaMetrics; you do not need to
add a scrape job there. We push rather than let your VictoriaMetrics scrape SANset because the collector writes
samples with the source's own timestamp and refills missed windows hours later (docs/gaps.md); a scrape only takes
"now" and would drop both. vmagent stays (2 pods): it keeps an on-disk queue, so nothing is lost while your
VictoriaMetrics is down or restarting, and it scrapes SANset's own `/metrics` (`sanset_pull_*`). The API and the gap
checker read from `readURL` (Prometheus query API, reads only). Grafana keeps using your VictoriaMetrics.
Size it for about 1M more active series and ~9k stored samples/s, roughly 0.6 GB/day (see the disk sum below).
`victoriametrics.replicas`, `vmauth.*` and the 300 Gi volumes no longer apply.

**A VictoriaMetrics cluster.** Writes go to vminsert, reads to vmselect, each with the tenant in the path:
`writeURLs: [http://vminsert:8480/insert/0/prometheus/api/v1/write]`, `readURL: http://vmselect:8481/select/0/prometheus`.
On Settings > Metrics database there is one URL: give `http://<vmauth>/select/<tenant>/prometheus` of a vmauth that routes
`/insert/.*` to vminsert and `/select/.*` to vmselect; SANset reads there and writes to `.../insert/<tenant>/prometheus`.
The chart refuses a `writeURLs` entry with no path and a `readURL` with `/api/v1` (see below why).

### Vendor behaviour (VictoriaMetrics) that SANset relies on
- vmagent drops a block the remote storage answers with 400 or 409, and counts it in
  `vmagent_remotewrite_packets_dropped_total`; it retries other answers (pkg.go.dev, VictoriaMetrics app/vmagent, v1.95.1 docs).
  So a wrong write path is silent data loss, not a retry: watch that counter.
- When the on-disk queue passes `-remoteWrite.maxDiskUsagePerURL`, vmagent drops the oldest data to keep the newest
  (docs.victoriametrics.com/victoriametrics/vmagent/). The chart's 16 GiB per target holds several days at ~9k samples/s.
- vmagent answers its own clients 429 "remote storage systems cannot keep up" only when it cannot queue
  (`ErrQueueFullHTTPRetry`, app/vmagent/remotewrite, v1.101.0). vmauth answers 429 Too Many Requests past
  `max_concurrent_requests` / `-maxConcurrentPerUserRequests` for longer than `-maxQueueDuration`
  (docs.victoriametrics.com/victoriametrics/vmauth/). SANset's writer retries a 429 like a 5xx (honouring `Retry-After`).
- VictoriaMetrics v1.158.0 (measured): a path it does not serve is `400 unsupported path requested: "<path>"` (plain text);
  a query over `-search.maxQueryLen` (default 16384 bytes) is `400 {"status":"error","error":"too long query; got N bytes; mustn't exceed -search.maxQueryLen=16384 bytes"}`.
  Settings > Test connection sends a 20 KB POST query like SANset's pages and warns when it is refused.
- A cluster: insert `http://<vminsert>:8480/insert/<accountID>/<suffix>`, select
  `http://<vmselect>:8481/select/<accountID>/prometheus/<suffix>`; `deny_partial_response=1` turns a partial answer into an error
  (docs.victoriametrics.com/victoriametrics/cluster-victoriametrics/, "URL format").

**Prometheus instead?** Not as SANset's store. Prometheus can't take this data the way SANset writes it: it
accepts pushed samples only with `--web.enable-remote-write-receiver`, and old samples (refills hours later) only
inside its `out_of_order_time_window`. A scrape would lose the source timestamps and the refills. A Prometheus you
already run can still read SANset's data: point Grafana at VictoriaMetrics (it speaks PromQL), or federate from it.

**Harvest.** Leave `harvest.pollers` empty, so the chart starts no poller. By default SANset reads Harvest's
metrics (`lun_*`, `volume_*`, `aggr_space_*`, `qos_detail_*`) from **Harvest's own database**, read only, never
from where SANset writes. Give its query URL (or set it later on Settings > Metrics database):
  ```yaml
  harvest:
    external:
      url: http://harvest-vm.corp.local:8428   # Prometheus or VictoriaMetrics base, no /api/v1
      # username: sanset / passwordKey: harvest-db-pw / bearerTokenKey / caFile / insecureSkipVerify
  ```
Or, instead, list its Prometheus exporter ports and SANset's vmagent scrapes them into SANset's database (plain
GET `/metrics`, it never talks to ONTAP; SANset then reads Harvest there):
  ```yaml
  harvest:
    external:
      scrapeTargets: [harvest01.corp.local:12990, harvest01.corp.local:12991]   # one port per poller
  ```
SANset needs Harvest's default Rest `Lun`, `Volume` and `Aggregate` templates (it finds NetApp LUNs by
`lun_labels{serial_hex}`) and RestPerf `Lun` and `Volume`. Add the chart's `rest-fc-lif.yaml` as
`conf/rest/9.10.0/sanset_fc_lif.yaml` with object `FcLif` (FC LIF WWPNs, docs/sources.md). Without it the NetApp
array port is matched by OUI only. `WorkloadDetail` is optional (where ONTAP spends the time).

**Only if the chart runs Harvest pollers (not the site layout): CA and older ONTAP.**
- CA: put the ONTAP CA in `credentials.caSecret` or `caConfigMap` and set `harvest.caFile: <file>` (or `caFile` per
  poller). It is mounted at `/etc/harvest/ca` and set as each poller's `ca_cert`. Leave `use_insecure_tls` off.
- Collectors are `Rest, Zapi` and `RestPerf, ZapiPerf` (`harvest.zapiFallback: true`): Harvest uses REST where the
  cluster has it and ZAPI on ONTAP 9.8-9.11.
- **Limit on ONTAP before 9.12.1:** the ZAPI LUN template has no `serial_hex`, so SANset cannot match those NetApp
  LUNs to VMware devices (NAA). The LUNs, volumes and their numbers show; the VM-to-LUN path and "can I remove this
  LUN" do not, for those clusters. Upgrade ONTAP to 9.12.1+ for full mapping.

**Bundle.** The Harvest image is left out by default (`EXTERNAL=harvest`); leave VictoriaMetrics out too with
`EXTERNAL="harvest victoriametrics" VERSION=v0.1.0 deploy/bundle/build.sh` (`EXTERNAL=` keeps every image). Compressed image sizes (amd64):

| Image | Size |
|---|---|
| sanset | ~11 MB |
| vmagent v1.157.0 | ~16.5 MB |
| VictoriaMetrics v1.157.0 | ~19 MB (left out) |
| vmauth v1.157.0 | ~12.6 MB (left out) |
| Harvest 26.11.0-1 | ~35.7 MB (left out by default) |

So the bundle drops from about 95 MB to about 28 MB.

## Hardening in the chart
- Every pod: non-root (65532, except Harvest which keeps its image user), read-only root filesystem, no privilege
  escalation, all capabilities dropped, seccomp RuntimeDefault.
- Service account tokens are mounted only where needed: the collector (Lease get/create/update on its own Lease name)
  and vmagent (list pods in the namespace for scraping).
- NetworkPolicies (`networkPolicy.enabled`): VictoriaMetrics only from vmagent and vmauth; vmagent only from the
  collector; the collector only from the API, the other collector and vmagent; Harvest only from vmagent.
  The API and vmauth stay reachable from outside for users and Grafana.
- vmauth routes no write paths, so Grafana and the API cannot change stored data.
- Credentials never go in values: create the Secret `credentials.existingSecret` yourself.

## HTTPS for the UI
Sign-in refuses passwords over plain HTTP. Set `api.tls.secret` to a `kubernetes.io/tls` Secret and the api pods
serve HTTPS on the same NodePort, or put an ingress with TLS in front. docs/signin.md "HTTPS".
The api pods are then marked `sanset.io/scheme: https` and vmagent scrapes their `/metrics` over HTTPS (without a
certificate check: the certificate names the UI address, not the pod IP).
With `api.tls` and an ingress, tell the ingress controller the backend speaks HTTPS (Traefik:
`traefik.ingress.kubernetes.io/service.serversscheme: https` on the Service; ingress-nginx:
`nginx.ingress.kubernetes.io/backend-protocol: HTTPS`).

## Before installing
1. Secret with one key per password file (plus a Harvest credentials file only if the chart runs pollers):
   ```
   kubectl -n sanset create secret generic sanset-credentials \
     --from-file=aria-1=./aria-1.pw --from-file=unisphere-1=./u1.pw ... \
     --from-file=harvest-credentials.yaml=./harvest-credentials.yaml
   ```
   `harvest-credentials.yaml` has Harvest's format: `Pollers: {ontap01: {username: harvest, password: ...}}`.
2. CA bundle for the sources: `credentials.caConfigMap` (or `caSecret`), mounted at `/etc/sanset/ca`; set `ca_file`
   per source. The sanset image has no system CA roots on purpose.
3. kuparashit: on site SANset reads it through its HTTP API (a `type: kuparashit` source with `url` and
   `token_file`, or Settings > Sources; docs/kuparashit.md); no NFS or folder is needed. Only for the older file
   mode: `kuparashit.volume` takes any volume source (NFS, hostPath, PVC); the default emptyDir only exists so the
   chart installs, and NOTES warns when neither an API source nor a volume is set. The collector runs as uid/gid 65532, and
   `fsGroup` does not apply to NFS or hostPath: the export files must be readable by others (or by gid 65532).
   With SELinux enforcing: for NFS, `setsebool -P virt_use_nfs 1` on every node; for a hostPath folder,
   `chcon -R -t container_file_t <folder>` (or a `semanage fcontext` rule). Without it the collector sees
   "permission denied" and the topology stays empty.
4. `config.sources` and `harvest.external` (where SANset reads the site's Harvest) in your values file. The chart fills every in-cluster URL and path.

## Air-gap bundle
On a connected build machine (go, npm, curl, docker or podman):
```
SANSET_SIGNING_KEY=release.key SANSET_PUBLIC_KEY=release.pub \
  VERSION=v0.1.0 deploy/bundle/build.sh    # -> dist/sanset-bundle-v0.1.0.tar.gz
```
Without the signing key the bundle installs but cannot be used for upgrades (the build warns).
`MIN_UPGRADE_FROM=v0.1.0` sets the oldest version that may upgrade straight to this one (docs/upgrades.md).
The image list comes from `images:` in the chart's values, so the bundle and the chart cannot disagree.
Carry the tarball in, unpack it, then either:
```
REGISTRY=registry.local:5000 ./install.sh push       # internal registry
helm upgrade --install sanset sanset-*.tgz -n sanset --create-namespace -f site-values.yaml \
  --set global.imageRegistry=registry.local:5000
```
or, without a registry, on each of the 3 nodes `./install.sh k3s`, then the same helm command without
`global.imageRegistry`. `./install.sh verify` checks SHA256SUMS; both modes run it first.

The bundle also carries k3s (`k3s/`: binary, air-gap images, install script, pinned by `K3S_VERSION`,
default `v1.36.7+k3s1`, checked against k3s's own checksums at build time), so it is the only thing carried in.
`K3S=0` leaves it out (about 255 MB smaller). With SELinux on (RHEL), `k3s-node` also installs the bundled
`k3s-selinux` policy RPM (`K3S_SELINUX_VERSION`, built for `RHEL_MAJOR=9`; it needs `container-selinux` from the
RHEL repo) and starts k3s with `--selinux`. To install k3s from it, as root on each node:
```
./install.sh k3s-node --cluster-init                                   # first node
K3S_TOKEN=<from /var/lib/rancher/k3s/server/token on node 1> \
  ./install.sh k3s-node --server https://<node1>:6443                  # nodes 2 and 3
./install.sh k3s                                                       # every node: import the images
./install.sh agent                                                     # every node: the upgrade agent
```
`agent` installs `sanset-upgrade`, the release key (`/etc/sanset/release.pub`, first install only; it prints the
key id, check it), Helm, and the systemd service `sanset-upgrade-agent` on port 9440, and records this bundle as
installed. `NAMESPACE` and `RELEASE` if not `sanset`. The agent speaks HTTPS only (certificate from k3s' server CA)
and listens on the node IP and 127.0.0.1; with firewalld on, `agent` lets only the nodes' IPs and k3s' pod network
(`cluster-cidr` in `/etc/rancher/k3s/config.yaml`, default 10.42.0.0/16) reach 9440, with rich rules. Run `agent`
on every node **after all three have joined k3s** (it reads the node list); after adding or replacing a node run
`sudo ./install.sh agent-firewall` on each node (`AGENT_NODE_IPS="ip ip ip"` if k3s cannot be asked).
Details: docs/upgrades.md "Agent security".

The bundle carries Helm (`bin/helm`, pinned by `HELM_VERSION`, checked against Helm's sha256 at build time);
`./install.sh agent` puts it at `/usr/local/lib/sanset/helm` and links `/usr/local/bin/helm` if the node has none,
so the site needs no Helm of its own.

Run `install.sh` with `sudo` from the bundle directory; it calls `/usr/local/bin/k3s` by full path (sudo's
`secure_path` leaves `/usr/local/bin` out). The `k3s` mode also copies `images.tar` to
`/var/lib/rancher/k3s/agent/images/`, so k3s imports it again at every start: the kubelet may garbage-collect an
unused image under disk pressure, and in an air gap nothing could pull it back.

**Pod and service ranges.** k3s gives pods 10.42.0.0/16 and services 10.43.0.0/16. If the site uses either
range anywhere SANset talks to (a source, AD, GitLab, a desk, Grafana), pods cannot reach it: their traffic to
those addresses stays inside the cluster. `check` fails when a node or the virtual IP is inside them; for the
rest, ask the network team. To use other ranges, before the first install put them in
`/etc/rancher/k3s/config.yaml` on all 3 nodes (the same on each; they cannot change later):
```
cluster-cidr: 172.30.0.0/16
service-cidr: 172.31.0.0/16
```

**Preflight.** `k3s-node` runs `./install.sh preflight` first (or run it alone). It stops on: swap on, clock not
NTP-synchronized (`timedatectl`), `/tmp` mounted `noexec`, SELinux enforcing without `container-selinux`. It
changes this node only:
- firewalld or ufw: opens 6443/tcp (API), 2379-2380/tcp (etcd), 10250/tcp (kubelet), 8472/udp (flannel VXLAN) and
  the chart's NodePorts (`NODEPORTS`, default `30081 30427`); trusts the pod and service networks (`cluster-cidr`
  and `service-cidr` in `/etc/rancher/k3s/config.yaml`, default 10.42.0.0/16 and 10.43.0.0/16) and the node IPs
  in `NODES` (`cluster` passes them; by hand: `NODES="ip ip ip" ./install.sh firewall`).
- NetworkManager: leaves `cni0` and `flannel.*` unmanaged; disables `nm-cloud-setup` (reboot after).
- SELinux enforcing (RHEL/Rocky 8 or 9): installs the bundled `k3s/selinux/k3s-selinux-*.el<N>.noarch.rpm` with
  `rpm -i` and adds `selinux: true` to `/etc/rancher/k3s/config.yaml`. It needs `container-selinux` from the site's
  OS repo first (`dnf install container-selinux`); preflight says so if it is missing.
`SKIP_PREFLIGHT=1` skips it.

**Push mode and k3s.** After `install.sh push`, k3s must pull from the internal registry. On every node,
`/etc/rancher/k3s/registries.yaml`, then `systemctl restart k3s`:
```yaml
mirrors:
  registry.local:5000:
    endpoint: ["https://registry.local:5000"]
configs:
  registry.local:5000:
    tls:
      ca_file: /etc/pki/ca-trust/source/anchors/site-ca.pem
    # auth: {username: ..., password: ...}    # or global.imagePullSecrets
```
and `global.imageRegistry: registry.local:5000` in the values.

**Building.** `build.sh` refuses `VERSION=dev`, a `-dirty` version or uncommitted changes, so a site bundle is
always a tagged commit; `FORCE=1` builds a test bundle anyway. It downloads the k3s-selinux el8 and el9 rpms
(`K3S_SELINUX_TAG`, `K3S_SELINUX_RPM`) at build time, outside the site.

## k3s certificates and etcd
**Certificates.** k3s client and server certificates are valid 12 months. k3s renews those that expire within 90
days, but only when k3s starts. A node that runs a full year without a restart has its API certificates expire and
the cluster stops answering. Once a year (or after any long uptime), on each node in turn:
```
sudo /usr/local/bin/k3s certificate check --output table   # expiry dates (k3s 1.29+)
sudo systemctl restart k3s                                   # renews what expires within 90 days
```
To renew now whatever the date: `sudo systemctl stop k3s && sudo /usr/local/bin/k3s certificate rotate &&
sudo systemctl start k3s`, one node at a time, waiting for `kubectl get nodes` Ready in between. Put a yearly
calendar reminder in. SANset has no Grafana alert for this yet: vmagent does not scrape the API server or the
kubelet, so no expiry metric reaches VictoriaMetrics. To check by hand:
`openssl x509 -enddate -noout -in /var/lib/rancher/k3s/server/tls/serving-kube-apiserver.crt`.

**etcd snapshots.** k3s takes an etcd snapshot every 12 hours and keeps 5 by default; with the node config above
(`etcd-snapshot-schedule-cron`, `etcd-snapshot-retention`) every 6 hours, 28 kept (7 days), in
`/var/lib/rancher/k3s/server/db/snapshots/` on each node. Copy them off the nodes (a node lost with its disk takes
its snapshots with it), for example daily to the backup share:
```
sudo /usr/local/bin/k3s etcd-snapshot save --name manual        # one now
rsync -a /var/lib/rancher/k3s/server/db/snapshots/ backup01:/backup/sanset-etcd/$(hostname)/
```
Also keep `/var/lib/rancher/k3s/server/token`: a restore needs it.

**One node lost:** the other two keep quorum. Reinstall the VM with the same IP and hostname, then on node 1 run `sudo ./install.sh cluster` again: it joins the new node and leaves the others as they are (first `k3s kubectl delete node <name>` for the dead node and `ssh-keygen -R <ip>` on node 1, since the new VM has a new SSH host key; if node 1 itself was lost, put a surviving node's IP first in `NODES` and run it there).
**Two nodes lost:** etcd has no quorum and the API stops. On the surviving node:
```
sudo systemctl stop k3s
sudo /usr/local/bin/k3s server --cluster-reset          # makes it a one-member cluster, keeps its data
sudo systemctl start k3s
```
(or `--cluster-reset --cluster-reset-restore-path=<snapshot>` to restore a copied snapshot). Then on each of the
other two nodes: `sudo systemctl stop k3s; sudo rm -rf /var/lib/rancher/k3s/server/db`, and join again. SANset's
own data is safe through this: VictoriaMetrics data is on the volumes, the topology is rebuilt by the collector.

## Upgrades
One signed file per release: the same `sanset-bundle-<version>.tar.gz`. Upload it on Settings > System, or on any
node `sudo sanset-upgrade apply sanset-bundle-<version>.tar.gz` (or `./install.sh upgrade` inside the unpacked new
bundle). The node agents check the signature, load the images on all 3 nodes, back up, upgrade k3s if the file
carries a newer one, run `helm upgrade` and roll back by themselves if health checks fail. Details: docs/upgrades.md. The manual way
(helm by hand, for a site without the agent) and its rollback caveats: docs/upgrade.md.

No downtime: the api rolls one pod at a time (no spare node, so `maxSurge 0, maxUnavailable 1`, and a new pod is
ready only once it has a topology snapshot), StatefulSets roll one pod at a time, PodDisruptionBudgets keep 2 api
pods and one of each other component, and `preStop` lets the Service drop a pod before it stops. Sources reload
without a restart (config re-read every 30 s); only `collector` or `api` settings restart those pods.

The api reaches the agent on its own node at `https://<status.hostIP>:9440` (`upgrade.agentPort`) with the token in
the Secret `<release>-upgrade` (made once, kept), and checks the agent's certificate against the ConfigMap
`kube-root-ca.crt` (`upgrade.caConfigMap`/`caKey`; k3s fills it with its server CA, which issues the agent
certificates). NetworkPolicies here only limit ingress, so nothing more is needed in the cluster; with firewalld on,
`./install.sh agent` lets the pod network and the nodes reach the port and nobody else (k3s' own advice, the
pod network in the trusted zone, is done by `preflight`). `upgrade.enabled: false` turns the upload off.

An install made before the 3-node layout (VictoriaMetrics 140 Gi, vmagent 20 Gi) cannot change a StatefulSet's
volume size in place; keep `victoriametrics.persistence.size: 140Gi` and `vmagent.persistence.size: 20Gi` in its
values (local-path does not enforce the size anyway), or delete the StatefulSet with `--cascade=orphan` before the
upgrade so Helm recreates it over the same volumes.

## Drains, probes and config edits: what the chart relies on

- **Config edit that does not validate.** The running config stays; the log says
  `config change rejected, keeping the running config` with the reason, and
  `sanset_config_reload_rejected` is 1 until the file is good again (or reverted). Alert on it in Grafana.
- **Drain with one replica.** A PodDisruptionBudget with `minAvailable: 1` on a 1-replica component allows no
  eviction, so `kubectl drain` waits forever. The chart renders `minAvailable: replicas - 1` (api) or
  `min(1, replicas - 1)` (others): 3 nodes keep 2 api pods and one of each pair; 1 replica gets 0 and the drain
  restarts it. Kubernetes: "Configure a Pod Disruption Budget"
  (https://kubernetes.io/docs/tasks/run-application/configure-pdb/): a drain only evicts while the budget allows it.
- **Probes.** Liveness must not look at anything outside the process, or a source or VictoriaMetrics outage would
  restart healthy pods. api: TCP liveness, `/readyz` readiness (snapshot loaded). collector: `/healthz`. VM, vmauth,
  vmagent: TCP liveness, `/health` readiness. Kubernetes: "Configure Liveness, Readiness and Startup Probes"
  (https://kubernetes.io/docs/tasks/configure-pod-container/configure-liveness-readiness-startup-probes/).
- **Node lost.** Volumes are local-path (node-bound, https://docs.k3s.io/storage): the pod of a lost node stays
  Pending until the node is back or its PVC is deleted. Anti-affinity is required, so the third api pod waits too.
- **Pod that cannot start during an upgrade.** `helm upgrade --wait` is silent until its timeout; the upgrade
  step now shows `ImagePullBackOff`, `CreateContainerConfigError` and similar with Kubernetes' own message
  (`kubectl get pod -o jsonpath='{.status.containerStatuses[*].state.waiting}'`), and the health step names it too.

## Grafana
Add a Prometheus data source pointing at `http://<node>:30427` (vmauth, basic auth user `grafana`, password in the
Secret `<release>-vmauth-auth`: [docs/grafana.md](grafana.md#sign-in-to-sansets-vmauth)), or at your own VictoriaMetrics when it is
external. Pull health per source:
`sanset_pull_*` and `sanset_source_last_success_timestamp`; gaps: `sanset_gap_coverage_ratio`.
Both collector pods are scraped; after a failover the old leader keeps its last pull gauges until it restarts,
so use `max by (source, instance)`.
Ready dashboards and alert rules: `grafana/` in the bundle, docs/grafana.md.

## Assumptions to confirm on site
- Only for pollers run by the chart: Harvest image `netapp/harvest:26.11.0-1` (from `ghcr.io/netapp/harvest`, not in the default bundle), started with
  `--poller <name> --promPort 12990 --config /etc/harvest/harvest.yml`, and custom templates named in
  `collectors: [Rest: [sanset.yaml]]` replacing the default object list. The RestPerf object template names
  (`fcp.yaml`, `system_node.yaml`, ...) follow Harvest's `conf/restperf/default.yaml`; check them against the
  bundled version with `harvest doctor` if a poller logs a missing template.
- VictoriaMetrics, vmagent and vmauth v1.157.0 (latest stable on Dec 7 2026).
- The series mix behind the disk sum (~600k SANset series every 5 min, ~400k Harvest series scraped every minute).
  Measure after the first day and resize.
- k3s local-path storage. Any RWO storage class works (`global.storageClass`).
