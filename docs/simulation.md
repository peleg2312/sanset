# Full-scale simulation (`sansim`)

`cmd/sansim` serves fake versions of every source at the site's scale, so the
real `sanset collector`, topology build and API run end to end without the site.
No outbound calls: everything listens on 127.0.0.1.

    go build -o /tmp/sansim ./cmd/sansim && go build -o /tmp/sanset ./cmd/sanset
    /tmp/sansim -dir /tmp/sansim -scale full -port 19000      # or -scale small (or 2x: twice the site); -vm URL if VictoriaMetrics is not on 127.0.0.1:8428
    SIM_PW=x /tmp/sanset probe     -config /tmp/sansim/config.yaml
    SIM_PW=x /tmp/sanset collector -config /tmp/sansim/config.yaml
    SIM_PW=x /tmp/sanset api       -config /tmp/sansim/config.yaml   # UI on 127.0.0.1:18100

For tests, `scripts/fullscale.sh up` does all of this in about a minute from a
saved snapshot (docs/testing.md). `-api-listen` and `-collector-listen` move the
api and collector addresses in the written config.

It writes the kuparashit exports, a self-signed CA (`ca.pem`) and a config
with 45 sources (ports 19000-19044).

kuparashit: by default the config reads the fake kuparashit API (source
`kuparashit`, GET /esx, /vm, /ds, token in `<dir>/kuparashit-token`, a wrong
token gets 401) and the collector writes one file per vCenter into
`<dir>/kuparashit-api`. The folder export in `<dir>/kuparashit` stays, for
`sanset topology -kuparashit`. `-kup-shape a|b|c` picks the shape of the
downloads (a: by vCenter, b: rows in `{"data": [...]}`, c: by name;
docs/kuparashit.md). `-kup-folder` points the config at the folder instead
(needed for the `kup-partial` fault, which cuts a folder file). The written config turns on the
PowerMax per-device pull (`unisphere.device_metrics`, docs/per-lun.md); `-device-metrics=false`
leaves it off. `-unisphere-version some` (servers 2 and 4) or `10.5` (all) makes Unisphere servers answer
as 10.5: the bulk performance read and the arrays' FPIN notices, so one estate runs both paths at once
(docs/powermax-105.md). `-telemetry telemetry` (or `auto`) also makes the arrays of those 10.5 servers push their
numbers as OpenTelemetry (OTLP/HTTP) to the collector's receiver, written into the config with `perf_source`
(`-telemetry-listen`, `-telemetry-every`, `-telemetry-json`, `-telemetry-outage`; docs/powermax-telemetry.md).
The collector writes to a
VictoriaMetrics at 127.0.0.1:8428 if one runs there.

## What the estate holds (`-scale full`)

14 vCenters, 2,540 ESXi hosts (2 HBAs each, fabric A and B), 159 clusters,
36,180 VMs of which 1,100 carry 20 to 60 RDMs, 9,740 datastores (100 of them on
PowerFlex, the other 100 PowerFlex volumes are RDMs; one cluster in ten also has
4 NetApp datastores and 6 NetApp RDMs, reached over FC through 2 ONTAP FC LIFs per
cluster and fabric, each listed in its Harvest's `fc_lif_labels`; a third of the VMs in those clusters live there), 24 PowerMax arrays on 5 Unisphere servers (64k devices, 6,800 of them OpenShift PVs, storage
groups per cluster and per RDM VM, a few hot groups per array for latency),
12 MDS switches in 2 fabrics (zones mostly by pWWN; one host HBA in 20 zoned by
device-alias only and one in 50 by `interface fcX/Y swwn ...`, resolved through
`show device-alias database` and `show wwn switch`), 16 UCS domains under one UCS Central, 20
PowerFlex systems, 4 OpenShift clusters with 3,100 PVs each (PowerMax and
PowerFlex CSI, one in ten Trident NVMe and one in ten Trident NFS). Six hosts have their fabric-B HBA logged out on purpose.
VM names clash across vCenters, as on site: in every second vCenter (vc02, vc04...) about 1% of the estate's VMs
(364 at full scale, 52 per pair of vCenters) take the name of a VM in the vCenter before it; the renamed one is slow in Aria and the other
healthy, whatever their storage groups do (`makeClashes` in `estate.go`, `Estate.Clash`).
`TestSimVMNameClash` (internal/api) runs them through the Aria collector and the API: VM page, list sort, diagnosis.
Every OpenShift PV has its own volume: PowerMax PVs get new devices in `SG_OCP1..4`, PowerFlex PVs a
volume past the ESXi and unmapped ones. Two cases on purpose (`Estate.TwoOwners`): one PowerFlex volume
bound by PVs in clusters 1 and 2, and the first datastore's device also under a PV (check `volume_two_owners`).
vc01's export also carries ESXi multipath records under `luns_detail` (path_policy, iops_limit, satp, dqlen,
path_states) and `hba_driver`/`hba_firmware`/`hba_model`; six of its hosts break one multipath check each
(`Estate.MPBadHosts`, docs/multipath.md).
Each cluster also answers a Thanos `/api/v1/query` for `kubelet_volume_stats_*` on its own address (sansim sets
`openshift.thanos_url`): PVC fullness with some claims nearly full and some 1 TiB claims barely used (`TestSimThanos`).
To see hour-of-week normals within days, set `api.thresholds.learn_days` under 7 (the season becomes one day).
Data problems: three VMs keep an RDM no host sees (`rdm_no_hosts`), and two datastores in use are also
an RDM of another VM of their cluster (`lun_conflict`). Every switch has two TE port channels (ISLs).
`TestSimTopologyCases` (internal/sim) builds the topology and finds each case.
18 ONTAP clusters behind fake Harvest exporters (plain HTTP `/metrics`, the ports after
the sources, not in the config): 24,000 LUNs in ~6,800 LUN volumes (most sized right, some too big,
some too small, some thick with fractional reserve, some covered by autosize), NAS volumes and SnapMirror
destinations with their SnapMirror relationships (one lagging on the first cluster) and `volume_snapshot_count`
(one volume with 320). The ESXi NetApp LUNs are among them (`lun_labels{serial_hex}`). LUNs report
read/write ops and bytes (8-32 KB I/O; the first LUN of each `vol_san_0002` moves 512 KB), and storage
groups report `HostReads`/`HostWrites` (one in three hot groups moves 256 KB I/Os: slow, large I/O). Each aggregate
has `aggr_space_used` and `aggr_space_total` for the Capacity page. The exporters also serve Harvest EMS
`ems_events` (docs/ems.md): on the first cluster `lun_0003_0` goes offline for the first 10 minutes of every hour
(`LUN.offline`, 0 when it is back), `vol_san_0005` is full (`wafl.vol.full`), an FC port went down and came back,
ARP is learning on a NAS volume, plus `callhome.battery.low`, which SANset must drop; the second cluster has a
SnapMirror out of sync. A vmagent stand-in copies
the exporters into VictoriaMetrics every minute (`-harvest-push`, 0 turns it off).
ONTAP read directly (`-ontap-rest all|both|some`, docs/vendor/ontap-rest.md): a fake ONTAP REST API per
cluster (`ontap-NN`, after the brain's ports, counted by `-meter`) from the same estate as the Harvest exporter,
written into the config as `type: ontap-rest` sources. `all`: every cluster direct and no Harvest copy; `both`: direct
and Harvest for every cluster (the dedupe shows each once; `-ontap-prefer harvest` hands them to Harvest); `some`:
odd clusters direct, even ones through Harvest. Its counter tables hold cumulative counters whose rates over any
window inside one 5-minute bucket are the exporter's own numbers. `-ontap-rest-version 9.8` (or 9.9, 9.10) answers
like those releases: no counter tables (404), `statistics` on the objects, later fields refused with 400.
NetApp managers (`-netapp-manager aiqum|aiqum-nogw|console|both`): a fake Active IQ Unified Manager over every
cluster (`aiqum-01`; its API gateway passes each GET to that cluster's ONTAP REST fake; `aiqum-nogw`: gateway off) and
a fake NetApp Console agent (`console-01`: working environments and volumes; the volume list needs the agent id the
about page gives), served after everything else and written as `type: netapp` sources with no kind (found on their
own). Harvest is still pushed, so the per-kind choice is at work. `go test ./internal/sim -run 'AIQUM|Console|DetectHarvest'`
checks the detection, that a read through Unified Manager equals the direct read of the same cluster, that an
excluded cluster is never asked, the no-gateway reason, and Console's volume sizes.
`go test ./internal/sim -run ONTAPRest` checks that the direct read writes the Harvest exporter's series (names,
labels, values within rounding) on both paths, and its EMS events.
Reclaim cases: every tenth PowerFlex volume is mapped to no SDC (the ones ESXi uses as datastores show as
`powerflex_unmapped_in_use` risks), plus two
unmapped snapshots per system; 40 PowerMax devices per array in no storage group; two devices are datastores in
two vCenters (one used in one and empty in the other, one empty in both). Unisphere reports `allocated_percent`
and PowerFlex VTree space in use.
Masking (enhanced `masking-views`, `port-groups`, `hosts`, `host-groups`): per array one host group per
cluster (`HG_<cluster>`, hosts `IH_<host>` with both HBAs), one masking view per storage group and cluster
with the array-wide port group `PG_ALL`. The planted narrow case (`NarrowPortGroup()`): the first host logged in
on both fabrics (`esx0002` at small scale, `esx0007` at full) is out of its cluster's host group and has its own
views; for its cluster storage group the port group `PG_<host>_NARROW` holds one of the two array ports it is
zoned to on each fabric. Taking those two ports down makes its VMs on that group lose access; zoning alone
says fewer paths (`TestSimPortGroupImpact`).

### Names that repeat across systems

As at the site, storage names repeat across systems, and each clash pairs a hot
object with a calm one, so anything keyed by name alone shows the wrong numbers
(`TestNameClashes` in `internal/sim/estate_test.go`):

- PowerMax: storage group `SG_SHARED_APP` on arrays 0 and 1 (two RDMs on the
  first VM of a cluster on each), hot on array 0 only, on a normal day and a bad one.
  Device ids (`00001`...) repeat on every array anyway.
- PowerFlex: volume `app-shared-01` is volume 0 of systems 3 and 4 (`pflex-03`,
  rebuilding on a bad day, and `pflex-04`); both are ESXi datastores.
- ONTAP: every cluster has `svm_san1..3`, `vol_san_0000`..., `lun_0000_0`... and
  aggregates `aggr1_01..04`. `vol_san_0000` (with ESXi LUNs) is always on node 01,
  so on a bad day it sits on the hot aggregate of the hot clusters and on a
  healthy one elsewhere. Every Harvest series carries `cluster` (fcp too), and the
  numbers are seeded by cluster, so same-named LUNs answer differently.

The fakes follow the documented behaviour that matters for load and parsing:
Aria paged resources (UUID resource ids; VMs carry `resourceIdentifiers` `VMEntityVCID`, a UUID per vCenter, and
`VMEntityObjectID`, a moref) and the "VMwareAdapter Instance" list (`VCURL` `https://vcNN.corp.local/sdk`, so the
collector maps it to the kuparashit name `vcNN` by its first DNS label) and the stats query; Unisphere enhanced performance
categories with `time_range` and `id in` filters (RDFA too); the classic replication API (RDF groups, replicated
storage groups with SRDF state and SnapVX counts: on the first array one group suspended, one with 248 snapshots); NX-API switching to XML above
1 MB, refusing more than 10 commands, and the `nxapi_auth` session cookie;
UCS Central XML; PowerFlex `querySelectedStatistics`; Kubernetes
`limit`/`continue` paging.

## Results (Dec 7 2026, cloud sandbox, 4 vCPU)

| Step | Result |
| --- | --- |
| Aria cycle (18k VMs, 8 metrics) | ~4.6 s, 19 batches, ~17 MB, ~290k samples |
| Unisphere cycle (5 servers) | ~3-4 s each, 26-32 calls |
| MDS (12 switches) | 1.8 MB answers came back as XML and parsed |
| Topology build (all sources) | ~8.5 s, ~100 MB file |
| Collector memory, steady | ~600 MB |
| API: search, lists, VM page | 1-40 ms |
| API: VM list sorted by latency or IOPS | ~0.4 s for the first page (one VictoriaMetrics query over 36k VMs), 3-5 ms per page after (sorted list cached 1 min) |
| API: LUN list sorted by storage group latency or IOPS (57k devices) | ~0.25 s first page, 3-5 ms per page after |
| API: impact of a fabric | ~320 ms; heatmap ~380 ms (VictoriaMetrics) |
| API: NetApp volume sizes (24k LUNs, 6.8k volumes) | ~0.44 s first answer (9 queries), under 1 ms per page after (cached 1 min) |
| Links | 9,920 of 9,920 PowerMax and PowerFlex OpenShift PVs (plus 1,240 Trident NVMe and 1,240 Trident NFS since PR 45), 200 of 200 PowerFlex datastores |

## Twice the site (`-scale 2x`)

`sansim -scale 2x` serves 28 vCenters, 5,080 hosts, 72,360 VMs, 48 PowerMax
arrays on 10 Unispheres (~128k devices), 36 ONTAP clusters (48k LUNs), 24 MDS
switches of 1,000 ports, 40 PowerFlex systems, 8 OpenShift clusters and 4 Aria
instances: ~188k LUNs, 1.8M host-LUN rows, ~2.2M active series. It needs
~2 GB for sansim alone (use `GOMEMLIMIT`), so run it only on a machine with
room. Measured Dec 8 2026 on the shared 4-vCPU sandbox (load average 20-70,
so wall times are high; CPU times are the steadier number):

| Step | 1x | 2x |
| --- | --- | --- |
| kuparashit parse (LoadDir) | 3.9-5.2 s | 7.3-8.2 s |
| Topology build, offline (`sanset topology`) | 18 s, peak 294 MB | 27-37 s, peak 620 MB (59 s before the Trident index fix) |
| Topology build in the collector (busy box) | ~22 s | 231 s (budget 10 min) |
| topology.db | 195 MB | 400 MB |
| API snapshot download + swap (loopback) | - | 0.7 s |
| Collector peak RSS | ~0.75 GB | 2.3 GB (limit 4 GiB) |
| API RSS after warm pass | ~0.8 GB | 1.4 GB (limit 6 GiB); warm pass 31 s |
| Aria / Unisphere / MDS cycle | 5 s / 3.4 s / 1 s | 28 s avg (44 s with refill) / 4.1 s / 3.5 s avg (28 s max); deadline 180 s |
| API search, lists, VM page, Home (warm) | 0-60 ms | 0-170 ms (VM diagnosis 125-170 ms) |
| VM latency map (one query over all VMs) | 2.5 MB, ~0.2 s | 5.4 MB, 2.7-4 s |
| Largest estate-wide query (ONTAP `lun_labels`) | - | 7.7 MB, 3.4 s |

## Found and fixed by the simulation

- Topology rebuilt every 30 s while switch inventories arrived one by one, and
  API replicas downloaded ~100 MB each time. Now at most one build per
  `collector.topology_gap` (default 5 min) after the first.
- A first start (or a long outage) refilled a whole day of Aria data in one
  cycle and the collector ran out of memory at 11 GB. The gap checker now
  ignores the time before a source's first sample, and Aria refills in
  30-minute steps (see docs/gaps.md).
- OpenShift PVs on PowerMax devices that no ESXi host sees had no device link
  (0 of 9,300). Those devices now get a LUN row of kind `openshift`, so the PV
  shows its array, device and storage groups and the device page opens.
- API replicas left every old snapshot (~100 MB) on disk across restarts. A
  restarted replica now serves the newest one it has while the collector is
  unreachable and deletes the rest.
- Kubernetes list paging restarts once on 410 Gone (expired continue token).

## Switch config backup in the simulator
Every switch answers `show running-config` (cli_show_ascii) with its zones (at most 500). The config changes a
little each UTC day (a port shut, zone members, a port-monitor threshold); switch 3 strays from the port-monitor
policy of the others, so the golden rule and its twin compare show it (docs/config-backup.md).
Slow-drain protection differs by switch position (i % 4): DIRL and FPIN with slowport monitor, FPIN only, the sample's
portguard flap, nothing; with `-mds-releases mixed` some run 8.2/8.4 (no DIRL or FPIN). `-day bad` slow-drain ports
become repeat offenders once a few days of history exist (docs/slow-drain-protection.md).
The config carries Cisco's sample edge and core port-monitor policies (9.4 syntax) with a few gaps per fabric for
the port-monitor audit: mds-a02 no core policy, mds-a05 slowport-monitor off on core, mds-b03 portguard errordisable,
mds-b06 txwait not monitored (docs/port-monitor.md).

## SAN Analytics in the simulator
3 MDS per fabric answer `show analytics query` (cli_show_ascii); the rest refuse it,
like a switch without analytics. Each host HBA has IT flows to its two zoned FE
ports. About 8% of hosts on a hot storage group get slow flows (array verdict) and
about 0.7% of flows lose time in the fabric (fabric verdict). ITL answers up to 64
LUNs per initiator. Unisphere answers the per-device Volume/metrics POST (60 min max).
The periodic ITL read (`select <fields> from fc-scsi.scsi_initiator_itl_flow [where port=X] limit N`)
answers every flow's LUNs with only the asked fields, plus bytes, aborts, failures, outstanding I/Os and the
write host/array delay. One path is degraded: host `DegradedPathHost()`'s second fabric A array port, ~10 ms
with DAL 8% and aborts (docs/path-latency.md).

## Planted peer outlier
Every estate (normal day and bad day) has one host whose VMs are all slow in Aria while its storage group is
cool and the other hosts of its cluster are fine: the second host of the first cluster whose group is not hot
(`Estate.PeerOutlierHost`). `/api/outliers` lists it as a host-on-storage outlier (docs/outliers.md).

## ESXi hosts in Aria
Each Aria fake lists the HostSystems of its vCenters (every third named short, `esx0003`, while kuparashit has the
FQDN) with `numberofPath`, `numberofActivePath`, `multipathPolicy` and `storageAdapter:vmhba2/3|port_WWN` (vmhba0 a
local controller with no WWN), and instanced `storageAdapter:<vmhba>|...` and `disk:<naa>|...` stats.

| Planted | Where | Expect |
|---|---|---|
| Fewer active paths than paths | one host in 97 (`AriaInactiveHost`) | host page Paths card amber "N paths not active (dead or standby) — Aria"; check `esx_paths_inactive` |
| A slow HBA | vmhba3 of the middle host (`Estate.AriaSlowHBA`), ~30x latency | its row red on the host page; the VM path view's HBA card shows it |

## A bad day (`-day bad`)

`sansim -day bad` serves the worst plausible morning, to prove the backend
stays fast when most of what it shows is a problem (`internal/sim/badday.go`):

- About 8,300 of 36,180 VMs slow (23%). A VM is slow when its own path is: one cluster
  storage group in seven and one RDM storage group in five are hot (Aria, Unisphere,
  the device POST and SAN Analytics); its PowerFlex volume is on a rebuilding system;
  its ONTAP LUN is on a hot aggregate; or its host's HBA port is slow drain (FC disks
  only: PowerFlex goes over IP). A VM on other storage in a cluster with a hot group
  is not slow. Slow VMs queue more I/O; their CPU ready stays normal.
- One array in four with saturated front-end directors (85-99% busy, deep
  queues), a slow SRP and its array ports near line rate.
- About 2% of host switch ports slow drain (TxWait ~30%, credit loss, timeout
  discards, Tx credit zero); about 1% of host HBAs flap (logged in every other 5 minutes).
- One PowerFlex system in four rebuilding (rebuild traffic, slow volumes and SDS disks).

`-mds-dual mixed` (or `all`) runs both fabrics on one switch as two VSANs (VSAN 10 = A, 20 = B) for every
third switch pair (or every pair): docs/vsan-fabrics.md.

`-mds-releases mixed` (or `8.2`, `8.4`, `9.2`, `9.4` for every switch) makes the MDS switches answer NX-API the
way the site's NX-OS releases differ (internal/sim/mdsrelease.go): 9.4 answers zoneset, transceiver details
and cfs lock with JSON keys the parsers do not know, adds `single-session: unsupported` to zone status, and
has no JSON for creditmon (which also ends a joined call); 8.4 has no JSON (code 501) for transceiver
details, zone status, cfs lock, cores, module and creditmon. Every switch prints every command as text.
`TestMDSReleases` runs the collector against each.
Each switch reports its release in `show version` (9.4(2a), 8.4(2c), 9.2(2), 8.2(1); 8.x as `sys_ver_str`),
so the Sources page shows the mix.

`-pflex-gen2 some` (or `all`) makes one PowerFlex system in three (pflex-03, -06, ...) answer like 5.x:
`genType` "EC", storage nodes, device groups, NVMe/TCP hosts, `querySelectedStatistics` refused, numbers from
`/dtapi/rest/v1/metrics/query` (docs/powerflex.md, "PowerFlex 5.x"). Same volumes and load as the Gen1 systems.
- One ONTAP cluster in three with a hot aggregate: slow LUNs, busy disk delay
  center, FC target ports near full (the fake Harvest exporters now also serve
  RestPerf numbers: LUN latency and ops, delay centers, fcp, headroom).
- Outages that leave gaps to refill: aria-1 answers 503 in minutes 20-34 of each
  hour (it goes stale: only its vCenters' VMs show "as of"), the other Arias in
  minutes 50-54, Unisphere 2 in minutes 40-59 (its arrays stay on Home, "as of").

Incidents (docs/incidents.md): the api groups the bad day's root causes, stale sources and off-normal
objects by itself. `-alerts http://127.0.0.1:18100/api/alerts/grafana` also plays the site's Grafana:
every 5 minutes it posts storage group, FE director, VM disk latency and HBA alerts for the hot groups
and busy arrays (`internal/sim/alerts.go`) with the token in `<dir>/grafana-webhook-token`, which the
written config names.

Two helpers make the run realistic and measurable:

    sansim backfill            # 28 days of normal history for what the 28-day medians read (~2 billion samples, ~6 min)
    sansim load -users 50 -for 3m [-cold] [-json out.json]   # many people on many pages at once

`backfill` copies every series that exists now back in time at 5-minute steps,
at a normal level, so today's bad day stands out against four normal weeks and
the long-range queries cost what they cost on site. `load` runs virtual users
that each open a page (all its API calls at once, as the UI does), pause about a
second, and open the next; VM and device pages favour the slow VMs. It prints
p50/p95/p99/max per endpoint. Run the API with `SANSET_PPROF=127.0.0.1:6062` to
profile it under load (`go tool pprof http://127.0.0.1:6062/debug/pprof/profile?seconds=30`).

## Optics wearing out

About one switch port in 300 loses 0.1 dB of Rx light a day and about one in 400 has CRC errors that grow
day by day, both through a 40-day cycle counted from the Unix epoch (internal/sim/optics_wear.go), so the
optics forecast (docs/optics.md, Forecast) has cases once VictoriaMetrics holds two weeks or more. Every
optic also reports its high temperature warning (70 °C).

## Diagnosis accuracy (ground truth)

`Estate.PlantedCauses` (`internal/sim/truth.go`) derives, for every VM, whether the
simulator made it slow and which "Why is it slow" causes (docs/diagnosis.md codes) a
correct diagnosis may give: a hot group on a busy array (`pmax-fe-director`, or
`pmax-pool` when the host's directors are fine), a lone hot group (`pmax-group`), a
rebuilding PowerFlex system (`pf-rebuild`), a hot ONTAP aggregate (`na-*`), slow drain
(`fab-slow-drain-host`), the peer-outlier host, or nothing on the SAN (`host-*`). Where
plants coincide (the syslog's dead path and QUEUE FULL hosts, vc01's MRU host, array
ports near line rate on busy arrays) the other finding is accepted too.
`TestDiagnosisTruth` (internal/api) asks a running stack for every slow VM's diagnosis
and a sample of healthy ones, reads Home's causes, and prints recall per planted cause,
precision per verdict and Home's placement:

    SANSET_TRUTH_API=http://127.0.0.1:18105 SANSET_TRUTH_SCALE=full SANSET_TRUTH_SAMPLE=150 \
      go test ./internal/api/ -run TestDiagnosisTruth -v -timeout 60m

Small scale: start `sansim -scale small -day bad` with its collector and api and leave
out `SANSET_TRUTH_SCALE`. Run it at minutes 5-19 of the hour, after the stack has been up
10 minutes: the bad day's outages (aria-1 at 20-34, Unisphere 2 at 40-59) leave VMs and
arrays unread, which the test then counts as misses. `SANSET_TRUTH_MIN` sets the recall
and precision floor (0.8); a healthy VM with a cause always fails.

### Combined causes (`-fault combo`)

`-fault combo` (internal/sim/faults_combo.go) plants causes with side effects on
three PowerMax arrays past array 0, none busy on a bad day nor on Unisphere 2:

- **xcopy**: one cluster group (`SG_CL-*`, not hot already) is slow and copies
  600-900 MB/s with VAAI XCOPY; the array's FE directors' QueueDepthUtilization
  is 88-96 % with PercentBusy normal. Cause `pmax-xcopy`, side effect `pmax-fe-queue`.
- **drives**: one group slow; the disk group answers in 6-8 ms and the back-end
  directors are 86-94 % busy. Cause `pmax-drives`, side effect `pmax-be-director`.
- **warning**: back-end directors 86-94 % busy and no group slow: its VMs must
  stay clean (decoy `pmax-be-director`).

`sansim -fault combo -truth <file>` (same `-day` as the running estate) writes the
ground truth as JSON and exits: up to 25 VMs per case (only disk: its datastore
on that group) with cause, side effects and decoys, and a seeded sample of 500
other VMs (`Healthy` when Aria does not show them slow). Score a running estate:

    scripts/fullscale.sh up --slot 4 -- -fault combo
    scripts/diag-accuracy.sh --slot 4

It runs TestDiagAccuracyLive (internal/api) and prints the same table as the demo
scorer (docs/diagnosis-accuracy.md). The sim's faults are steady (no ramp), so
the side effects there can only be told apart by mechanism, not by which rose first.

## Brain (fake GitLab and MCP servers)

sansim also serves the storage team's brain (docs/brain.md), on the ports after
the Harvest exporters (`-scale full`: GitLab on 19063, MCP servers on 19064-19066):

- **GitLab** (HTTPS, the same self-signed `ca.pem`): project `storage/brain-san`,
  branch `main`, the sample `paas-brain-san` repository (`internal/brain/sample`:
  plugin, skills, agents, hooks, team.json, knowledge/, rules/). Token
  `sim-gitlab-token-0123456789` (PRIVATE-TOKEN or Bearer), written to
  `<dir>/brain-gitlab-token`; a wrong token gets 401. It answers the branch head
  and the archive of that commit only.
- **MCP servers** (plain HTTP, Streamable HTTP with sessions, bearer token):
  `powermax` (`sim-powermax-token-0123456789`), `mds` (`sim-mds-token-0123456789abcd`)
  and `docs-search` (`sim-docs-token-0123456789abc`), on the three ports after
  GitLab. The repository's `.mcp.json` points at them; its `docs-local` (stdio),
  `ontap` (placeholder) and `sanset` (SANset itself) entries stay as on site and
  are not used.

The config gets `brain: {gitlab_url, project, ref, token_file, ca_file}`. The
meter counts them as `gitlab-brain`, `brain-powermax`, `brain-mds`, `brain-docs-search`.

Each fake MCP server also offers write tools that SANset must never call:
powermax `delete_volume` (no read-only hint) and `set_host_flags` (marked
read-only by mistake), mds `run_command`. `FakeMCP.CallCount` stays 0 for them
in the tests; `sanset probe brain -config <dir>/config.yaml` lists them as hidden.
`TestBrainEndToEnd` (cmd/sansim) runs GitLab -> collector sync -> api replica ->
MCP calls and checks the budget under 50 parallel calls and the pause after a 429.

## Syslog events (fake VictoriaLogs)

sansim serves VictoriaLogs' query API (`/select/logsql/query`) on the port after
the Harvest exporters and the brain, and writes `api.events.url` into the config.
It answers from eight days of sample lines (`internal/events/sample.go`): ESXi,
MDS, UCS and PowerFlex noise every hour, and in the last day a planted QUEUE FULL
host (the first host, its first LUN, two paths, every 4 minutes for 5 hours), a
dead path on the second host, a port-monitor trip that error-disables `fc1/12` on
the first switch, credit loss, FPIN, a zone change and a burst of aborts (a
spiking pattern). `-syslog-to 127.0.0.1:1514` also sends the lines of each minute
over UDP (RFC 3164) to a real VictoriaLogs listener. docs/events.md.

## Counting calls per source (`-meter`)

sansim counts every request each fake source serves: calls, sign-ins, the
peak per minute and per second, the most in flight at once, status codes and
calls per path. It serves them at `-meter` (default `127.0.0.1:19099`):

    curl -s 127.0.0.1:19099/load            # per source
    curl -s '127.0.0.1:19099/load?paths=1'  # with calls per path
    curl -s -XPOST 127.0.0.1:19099/load/reset

docs/source-load.md has the measured numbers at full scale.

For MDS switches `logins` counts NX-API calls sent with basic auth (no
`nxapi_auth` cookie: a full AAA login on the switch), and `logins_per_hour`
shows them per switch per hour (steady state with 5-minute cycles: about 6 per hour, as the
cookie is dropped after 7 minutes).

## Partial outages (`-fault`)

`-fault` takes a comma list. Each mode breaks one object of one source, so you
can check that the rest keeps flowing and that good inventory is not wiped.
Modes are cheap and can be combined with `-day bad`.

    sansim -dir /tmp/sansim -scale small -fault kup-partial,empty-list,nxapi-reject

| Mode | What breaks | What SANset should do |
|---|---|---|
| `kup-partial` | The first vCenter's kuparashit file is cut in half (as if caught mid-write). | Skip the file, keep that vCenter's last good parse (after a restart: leave it out), build the topology from the rest. `sanset_source_problems_total{source="kuparashit",kind="bad_file"}` counts it. |
| `hostfab` | Host and fabric depth of the slow-VM diagnosis: one host's first LUN at queue depth 16 with 6 ms QAVG, another host's first LUN at 40 ms DAVG, RxWait 20 % on the first FI uplink port of the first switch, one host's flows at 30x their IOPS (`faults_hostfab.go`). Every host LUN reports queue depth 64 without it. | The diagnosis names `host-lun-qdepth`, `host-lun-one`, `fab-rxwait-host`, `fab-noisy-neighbour` for slow VMs there; `sanset probe` shows "aria LUN queue depth". |
| `vmconf` | VM configuration in the fake vCenter vc01 only (`faults_vmconf.go`): the first VMs of vc01 nothing else slows get a 3-deep snapshot chain, a 150 IOPS limit on every disk, swapping (6 GB swapped, 4 MB/s read back, 2 GB ballooned), and a home datastore at 2 % free; each of them is slow in the fake vCenter. | With a vcenter source on vc01 the diagnosis names `host-vm-snapshot`, `vm-iops-limit`, `host-vm-swap`, `host-ds-full` for them; through Aria the step is "not collected". |
| `host-scsi-aborts`, `host-thinprov-space`, `host-vmfs-heartbeat`, `host-reservation-conflict` | ESXi log, host side (`faults_esxlog.go`): each on a host and device of its own (the k-th suitable host from the 3rd, not the peer-outlier host, not on a hot group), the syslog sample gets H:0x5 aborts with resets and "state in doubt" / thin soft threshold then writes refused (sense 0x7 0x27 0x7) / ATS heartbeat miscompares and lost access with paths up / D:0x18 reservation conflicts, and the VMs on that datastore of that host are slow in Aria. | The diagnosis names the cause of the same name for those VMs (ground truth: `-truth` lists it); the Events page shows the new kinds. |
| `fab-timeout-drops` | Timeout discards (about 120 an hour, no TxWait) on the second FI uplink port of the first switch (`faults_hostfab.go`). | The diagnosis names `fab-timeout-drops` for slow VMs behind that FI uplink. |
| `fab-path-aborts` | Aborted and failed I/Os (about 1 in 10,000) on the first fabric A path of one host (`FabPathAbortsHost`), its other paths clean (`faults_hostfab.go`). | Path latency shows errors per minute on that path; the diagnosis names `fab-path-aborts` for its slow VMs. |
| `fab-write-host-delay` | On one host's fabric A paths (`FabWriteDelayHost`) the host takes 4.5 ms to send write data after XFER_RDY; write completion 5 ms longer, the array's wait normal (`faults_hostfab.go`). | Path latency shows the write host delay; the diagnosis names `fab-write-host-delay` for its write-slow VMs. |
| `fab-link-reset` | About 6 link resets an hour (OLS and LRR) on the third FI uplink port of the first switch (`faults_mds_link.go`); every port prints OLS/NOS/LRR, link failure and FEC keys in the spelling of the faked release. | The diagnosis names `fab-link-reset` for slow VMs behind that FI uplink. |
| `fab-fec-degrading` | FEC corrected blocks about 40,000 an hour (usual 1-20) and 4 uncorrected on the fourth FI uplink port of the first switch (`faults_mds_link.go`). | The diagnosis names `fab-fec-degrading` for slow VMs behind it. |
| `fab-dirl-active` | `show fpm ingress-rate-limit status` lists the first FI uplink port of the first switch at 40 % (dynamic); 8.2/8.4 releases answer "unknown command" (`faults_mds_link.go`). Without the fault the command answers with no rows. | `sanset_mds_port_dirl_rate_percent` is 40 there; the diagnosis names `fab-dirl-active`. |
| `empty-list` | `pflex-01` answers `[]` for volumes; the first array of `unisphere-1` answers `[]` for volumes. | Keep the last good inventory (also the saved file after a restart). Believe an empty list only after 3 reads in a row. `sanset_inventory_kept` is 1 meanwhile. |
| `array-broken` | One PowerMax array (last array of `unisphere-2`) answers 500 on `/volumes`. | The other arrays of that Unisphere keep inventory and performance. The broken one keeps its last good inventory and is tried again next hour. |
| `ucs-empty` | UCS domain `ucs-01` reports 0 vHBAs. | Keep `ucs-01`'s last good file until 3 reads in a row. A domain missing from `computeSystem` is kept the same way; its file is removed only after 3 reads in a row. |
| `ucs-no-stats` | UCS Central answers `fcStats`, `fcErrStats`, `dcxVc` and the server-port counters (`etherErrStats`, `etherTxStats`, `adaptorVnicStats`) with no objects (as Central 2.0+ most likely does). | FI page says "no port counters", load and errors come from the MDS end; pinning comes from the fabric logins. |
| `ucs-fi` | `ucs-01` FI-B uplink 1/4 down with a major fault, `ucs-02` FI-A uplinks at about 92%, `ucs-03` FI-B uplink 1/2 counting CRC errors (UCS counters and MDS end). | FI cards on the paths turn yellow/red; Why-is-it-slow names `fi-uplink-down`, `fi-uplink-busy`, `fi-port-errors` for slow VMs behind them. |
| `ucs-server-link` | The first host's blade (ucs-01) loses frames on fabric A: CRC errors on its IOM 1 host port and receive errors on its VIC host-fc-1, about 0.5 a second; FI server ports and the MDS stay clean. Without it every chassis has 4 links per IOM (10 Gbps) and clean counters (docs/ucs.md, "Server ports, IOMs and VIC"). | The host page's "Blade side of each HBA" and the FI step's "Blade link errors" turn red; Why-is-it-slow names `fi-server-link` for a slow VM on that host. |
| `ucs-session-expiry` | The first cookie of each login pair stops working after 2 reads (552 "Authorization required"), as when Central's refresh period passes or it fails over mid-read. | Log in again once, finish the read, log out the new session: no failed hourly read, no leaked session. |
| `ucs-odd-wwpns` | `adaptorHostFcIf` WWPNs without colons, with `0x`, upper case, every 7th `N/A`, every 11th all zeros; `switchId` lower case. | WWPNs normalised; `N/A` and zeros read from vnicFc addr or vnicFcIf initiator; every 21st has none and is kept with no WWPN, keyed by profile, vHBA name and FI ("N vHBAs have no readable WWPN in any UCS class"). |
| `ucs-class-error` | Every second hourly read answers `fcPIo`, `fabricFcSanPc`, `fabricFcSanPcEp` with an `errorCode` in a 200. | The hourly read still succeeds; uplinks, port-channels and pinning are kept from the last read (problem `class_refused_kept`). |
| `ucs-no-adaptors` | `adaptorHostFcIf` answers no objects; `lsServer`/`vnicFc` carry the vHBAs plus one unassociated profile (off while `ucs-empty` is on). | vHBAs read from the service profiles (2 calls, only then); the unassociated profile is left out and counted. |
| `ucs-zoned-times` | `timeCollected` and fault `created` end in `Z`; one more open fault. | Counters carry UCS's time, not the read time. |
| `ucs-bad-xml` | `computeSystem` answers with an ISO-8859-1 declaration and descriptions holding a Latin-1 byte, a control character and `&nbsp;`; `adaptorHostFcIf` rows a Latin-1 description. | The hourly read succeeds with every vHBA; the characters are read as Latin-1 or spaces and counted ("ucs data" probe line, problem `xml_cleaned`). |
| `ucs-domain-states` | After the first read `ucs-02` is `lost-visibility` with no name and no vHBAs; one more domain `sys-1900` named `UCS-01` (ucs-01 in another case) has no vHBAs, as an Intersight-managed one. | `ucs-02` keeps its name and last good vHBAs for as long as Central says so (problem `domain_stale_kept`); the namesake is `UCS-01 sys-1900`, never sharing ucs-01's file. |
| `ucs-dup-vhbas` | Every 5th `adaptorHostFcIf` row is answered twice, the copy on another blade with no profile (a profile moving). | One vHBA per WWPN, the one with the profile; counted ("N vHBA WWPNs answered more than once"). |
| `ucs-session-limit` | Central caps sessions at 32 per user and starts with 32 open sessions of another tool (they end after 10 minutes): `aaaLogin` answers 572 "User reached maximum session limit"; reads with a logged-out cookie answer 552. | The cycle fails with "the UCS user has all its sessions open (32 per user by default) ..." and no second login; once the old sessions end, every cycle logs out (0 sessions left open after 40 cycles). |
| `ucs-error-200` | `computeSystem` reads in threes: good, an `<error errorCode="1">` answer, an HTML sign-in page; all HTTP 200. | The failing reads are errors with the reason (no "0 domains"), every domain keeps its last good data, no session is left open. |
| `ucs-lost-visibility` | `ucs-02` lost visibility: `extpolClient` says `lost-visibility`/`lost-connectivity`; no object under `compute/sys-1002` in any class (off while `ucs-empty` is on). | `ucs-02` keeps its last good vHBAs and uplinks for as long as it lasts, `sanset_ucs_domain_stale` = 1, problem `domain_stale_kept`. |
| `ucs-slow` | Every call waits 3 s (`sim.UCSSlowDelay`). | Reads finish (UCS calls may take 2 minutes to start answering); calls are not repeated. |
| `harvest-gap` | The first ONTAP cluster's Harvest exporter still answers but is not pushed into VictoriaMetrics. | The ONTAP inventory keeps that cluster's LUNs, marked stale with its old collected time (up to 7 days). Harvest queries look back 6 h. |
| `harvest-vserver` | Every fake Harvest exporter names the SVM `vserver`, not `svm`, on every series (a Harvest or template that does not rename it). | The inventory and every NetApp read still work: queries that group by `svm` also keep `vserver` and answers get `svm` filled from it (`internal/metrics/harvestsvm.go`); Settings and `sanset probe` still warn that the template differs. |
| `ontap-lun-path` | `ntap-01`'s `lun_labels`, `lun_size` and `lun_size_used` have no `lun` label, only `path`, and `vserver` for `svm` (a trimmed Lun template); `ntap-02`'s `lun` label holds the full path. | Every LUN keeps its own name, volume, qtree and size (not one size per volume); Reclaim's NetApp tab counts each LUN. `sanset probe` says how the site names LUNs ("NetApp LUN names"). |
| `ontap-bad-line` | `ntap-01`'s exporter serves a label value with a raw newline and a `lun_size` of `N/A` among its good lines. | The exporter scrape skips the 3 bad lines and pushes the rest; `sanset_source_problems_total{source="ontap",kind="harvest_bad_lines"}` counts it; Settings' exporter test warns. An HTML page with 200 is an error. |
| `ontap-nan-size` | `ntap-01` reports one `lun_size` NaN and one `volume_size` -1. | Those two sizes are left out (last good kept), not saved as garbage; "2 NetApp LUN or volume sizes SANset cannot read" in problems and `sanset probe`. |
| `ontap-qtree-dup` | `ntap-01` has two LUNs named `lun_q` in qtrees `q1` and `q2` of `vol_san_0001`. | Both LUNs are in the inventory with their own size (keyed by qtree too). |
| `ontap-lun-deleted` | 5 minutes after start, `ntap-01`'s last SAN LUN is deleted (the exporter stops serving it). | It leaves the ONTAP inventory at the first hourly read 2 h later (not after 6 h) while the cluster still reports; `sanset probe` notes the count. |
| `ontap-no-lif-template` | `ntap-01`'s Harvest is the site's own: no `fc_lif_labels`, only Harvest's default `fcp_lif_total_ops{svm,lif,node,port}`; `ntap-02`'s `fc_lif_labels` name the SVM `vserver` and the WWPN `port_address`. | `ntap-02`'s LIFs are read; for `ntap-01` `sanset probe` warns `0 FC LIFs with a WWPN: Harvest has no fc_lif_labels ...; Harvest's fcp_lif perf names N FC LIFs ...: add sanset_fc_lif.yaml`. |
| `ontap-harvest-old` | `ntap-01`'s Harvest is 24.05 (`-harvest-version 24.05` does it for all): no `serial_hex` on `lun_labels`, no `lun_total_ops`. | `ntap-01` LUNs have no NAA and the read says "N NetApp LUNs without a serial ... only from 26.02 ... add sanset_lun_serial.yaml"; NetApp IOPS come from read + write ops (docs/vendor/harvest.md). |
| `ontap-harvest-old-template` | as `ontap-harvest-old`, plus SANset's `sanset_lun_serial.yaml`: `lun_serial_labels{serial_number}` per LUN. | every `ntap-01` LUN has its NAA again. |
| `ontap-perf-lun-path` | `ntap-01`'s perf `lun_*` series (`lun_total_ops`, `lun_avg_*_latency`, ...) hold the full path in `lun` and name the SVM `vserver`; `lun_labels` and `lun_size` keep the default names. | The LUN list's per-LUN numbers, the VM diagnosis, the delete check and Reclaim's NetApp LUNs still match each LUN to its I/O (keyed as the inventory keys it). `sanset probe` names the perf template's form ("NetApp LUN names (lun_total_ops)"). |
| `ontap-two-pollers` | `ntap-01` is polled by two Harvest pollers: every `lun_*`, `volume_*` and `ems_events` series is served twice, the second with `datacenter="sim-b"`. | Volume and array IOPS are not doubled (each LUN taken once before a sum); each EMS event is listed once; `sanset probe` warns "NetApp LUNs exported twice". |
| `ontap-perf-stopped` | `ntap-02`'s Harvest exports its LUN labels and sizes but no RestPerf `lun_*`/`volume_*` numbers (perf poller dead or Lun/Volume perf templates missing). | The Sources page shows a `harvest` row `ntap-02` "late" with "Harvest sends ... LUN list but no LUN performance"; `sanset probe` and source problems say it; Reclaim lists none of its LUNs or volumes as idle (counted under "no data"). |
| `netapp-health` | `ntap-01`: a broken disk on `ntap-01-01`, no spare on `ntap-01-02`, a reconstructing disk in `aggr1_01` (disk `state` and aggregate labels, as a site template or the direct reader writes), aggregate `aggr9_01` subscribed 133% with three LUN volumes filling (`vol_fill_sql` 93% no autosize, `vol_fill_gold` 88% grow, `vol_fill_redo` 72%), the `-03`/`-04` pair near 62% of its optimal point each. Every cluster gets `node_labels` with HA partners, `disk_labels` and volume used/total (`harvest_health.go`). | The array page's Nodes tab lists the broken disk, the node with no spare, the rebuilding aggregate and the pair that cannot carry a takeover; Capacity search `kind=volume` lists the three volumes; check `ontap_lun_volume_full` fires; docs/netapp-health.md. |
| `ontap-cluster-gone` | 5 minutes after start, `ntap-03`'s Harvest exporter answers 503 with an HTML page. | After 2 h its `harvest` row is failing ("Harvest has sent nothing new for NetApp cluster ntap-03 for over 2 hours"), after 6 h "Harvest reports nothing ... its LUNs are kept as last read, up to 7 days"; its LUNs stay in the topology, not shown as gone; the Grafana stale-source alert fires after 3 h.  |
| `ip-hosts` | The NetApp host cluster (else the last cluster) reaches PowerMax and NetApp over iSCSI: its masking views use port group `PG_ISCSI` (SE-1G ports, no WWPN) and its igroups say `iscsi` with an IQN. Its hosts keep FC HBAs. | VM and device pages show one "ip" row for those devices (no HBA, fabric or array port); switch impact does not list them; the other clusters stay FC. |
| `throttle` | Every fake source allows 2 calls a second and answers 429 (`Retry-After: 1`) above that, like a rate-limited API. | The source's whole budget pauses and runs at half rate for 5 minutes (not only the retried call), so 429s stay few. See docs/source-load.md. |
| `rollout` | Every other switch reports NX-OS 9.4(2) instead of 9.4(1); the first host cluster reports ESXi 8.0.3-24280767 (instead of 8.0.3-24022510) and its HBAs are down one poll in 12. | Start without it, restart with it: the next build records `version` changes; Rollouts shows NX-OS looking fine and the ESXi build with more path flaps (docs/rollouts.md). |
| `field-drift` | 5 minutes after start, `unisphere-1`'s FEPort answers call `PercentBusy` `PercentBusyPct` (an upgrade renamed it). The collector samples answers every 2 minutes (`collector.drift_every`). | A new-field note at once, then "Unisphere answer for FEPort dropped field metric_instances.metrics.PercentBusy used by SANset" (critical) on Setup checks and the Sources page after two samples. See docs/drift.md. |
| `drop-field` | `unisphere-1`'s StorageGroup answers never carry `WriteResponseTime`. | Sources page, Site assumptions: "fields: ... 1 missing (StorageGroup WriteResponseTime): pages affected: VM page, Device page, Latency diagnosis, Heatmap" after the first checked cycle (every `collector.drift_every`), and a Problem on Home. See docs/field-checks.md. |
| `pflex-odd-types` | Every Gen1 PowerFlex system sends numbers as strings and floats: `sizeInKb` "104857600", `sparePercentage` "13", disk `maxCapacityInKb` as a float, statistics `*InKb` as "1,234" and BWC windows with string fields. | Nothing changes: same volumes, sizes and samples as without it. |
| `pflex-bad-item` | `pflex-01`: one volume with `sizeInKb` "N/A", one volume object that does not decode, an SDC with no name, one write window with `numSeconds` 0, pool degraded "N/A" and used capacity null. | The bad volume is left out, the rest flow; collector log and `sanset probe` say "1 volumes SANset cannot read" and "1 volumes with a size SANset cannot read"; `sanset_pull_unreadable_objects` 2; no NaN, no 0-capacity pool. |
| `pflex-gen2-nulls` | 5.x `/dtapi` answers (with `-pflex-gen2`) carry epoch-millisecond timestamps and a null as each metric's newest value. | Numbers keep flowing (the newest non-null value) with the source time. |
| `pflex-token-expiry` | Every Gen1 PowerFlex gateway forgets the session after 6 calls until the next login: 3.6 answers 401, 4.x PowerFlex Manager answers 403 (odd systems) or its HTML login page with 200 (even systems). | Every system stays OK: the collector logs in again on 401, 403 or an HTML answer and repeats the call once. |
| `pflex-unnamed-volumes` | `pflex-01`: two volumes have no name (null, and blanks). | They are shown and labelled by their volume id, not as "" (which made all unnamed volumes of a system share one latency cell and one change-list key). |
| `pflex-dup-sdc-names` | `pflex-01`: an ESXi SDC and a Linux SDC carry the same name and volume 1 is mapped to both. | Both mappings stay in the topology as "name (sdc id)": the Linux SDC still marks the volume in use for the delete check and Reclaim. |
| `pflex-map-all` | `pflex-01` volume 10 is mapped to every SDC the old ScaleIO way: `mappingToAllSdcsEnabled` true, `mappedSdcInfo` null. | The volume is mapped to every SDC (not NVMe hosts); its LUN page never says "safe to unmask"; `sanset probe` notes how many volumes are mapped to all SDCs. |
| `pflex-gen2-plain-system` | With `-pflex-gen2`, the 5.x System object is shaped as goscaleio's types show it: no `genType`, no `mdmCluster`, version "PowerFlex". | The system is still read as 5.x (from its pools' `genType` "EC"): numbers flow from /dtapi, no Gen1 refusals, no inventory re-read every cycle. |
| `pflex-error-details` | With `pflex-delete`, 4.x gateways refuse a call naming a deleted volume with `{"message":"Error with details",...,"details":[{"error":"VOL_NOT_FOUND"}]}` (HTTP 500). | Read as "volume deleted": no retries, the volume is dropped, every other volume keeps its numbers and the source stays OK. |
| `pflex-gen2-strict-metrics` | With `-pflex-gen2`, /dtapi answers 400 to a pool query naming a metric Dell's clients do not use (`raw_used`); without a metric list it answers every metric of the type. | Pool capacity keeps flowing: one more call asks the pools with no list and that form is kept; log line and `sanset probe` warning say the names were refused. |
| `pflex-old-paths` | The type lists answer as missing paths do on other versions: Sdc 303 with no Location, Sds an HTML page, Device 400 "no route handled", StoragePool 404, Volume 501, ProtectionDomain 405, bulk statistics 405. The same objects are served through the `relationships` paths. | Every list is read by the next way, nothing is called unreadable, the working way is asked first for an hour, no extra sign-ins. |
| `nxapi-reject` | The first switch stops a joined NX-API call at `show zoneset active` (alone, it answers 400). | Counters still flow. Inventory commands are re-run one by one: FLOGI and version are read, the old zones are kept. |
| `nxapi-large` | Every switch answers 413 to a reply over 1 MB (NX-API does above 10 MB); chunk mode still answers. Needs `-scale full` (the zoneset is about 2 MB). | Inventory commands are re-run one by one and `show zoneset active` is read in chunk mode; `sanset probe` notes `chunk mode`. |
| `aria-odd-values` | Aria stats values come as strings (`"1.25"`), `null`, `"NaN"`, `"Infinity"`, `"N/A"`; some timestamps as strings or epoch seconds. | Readable points are kept, the rest left out (never read as 0) and counted: `sanset_source_problems_total{source="aria",kind="stats_unreadable"}`, a line in `sanset probe`. The cycle succeeds. |
| `aria-vanished` | Each Aria lists one VM that no longer exists; a stats query naming it is refused whole (404). | The batch is split once: the half without it keeps its numbers, the refused half is left out until the next resource list (`kind="stats_refused"`, a probe line). No split every cycle. |
| `aria-token-expiry` | A token is refused (401) after 2 stats queries, as if it expired mid-cycle; the token the next login gives lasts. | Log in again once (parallel batches share the login) and go on; the probe says "logged in again". |
| `aria-paging` | The resource list has no `pageInfo.totalCount` and pages by at most 100 whatever `pageSize` asked. | Page with the server's size until an empty page; every VM is listed, the list counts as complete. A server that repeats a page stops paging (no endless loop). |
| `aria-not-existing` | Each Aria also lists 3 VMs deleted in vCenter that Aria keeps as `resourceState` NOT_EXISTING until its deleted-objects retention ends; they have no numbers. | They are left out of the cycle (not asked, not counted missing, not re-fetched): `sanset_aria_resources_not_existing`, an info line in `sanset probe`. |
| `aria-powered-off` | One VM in 16 (powered off, a template) is left out of every stats answer. | Re-fetched once (no-gap rule 4), then not re-fetched again while it stays empty: one stats query per cycle, not two. Still counted in `sanset_pull_missing_objects`. |
| `aria-unknown-key` | `virtualDisk\|vDiskOIO` is unknown to this "version": no values for it in any answer. | `kind="stat_key_empty"` problem once, `sanset_aria_stat_key_samples{key}` = 0, a WARN line in `sanset probe` naming the key and the metric that is missing. |
| `aria-aggregate-keys` | VMs have `vDiskOIO` only per disk and as `virtualDisk:Aggregate of all instances\|vDiskOIO`; `GET resources/{id}/statkeys` lists them. | Collector asks statkeys once, logs "stat key read under the name this Aria uses", stores the aggregate as `sanset_vm_outstanding_io`; note `stat_key_alias`. |
| `aria-peak-keys` | The VMs keep the "within collection cycle" peaks under KB-style names (`virtualDisk\|peakReadLatency`, `virtualDisk\|peakWriteLatency`, `virtualDisk:Aggregate of all instances\|vDiskPeakLatency` and `\|peakNumberRead/WriteAveraged`, `guest\|Peak Disk Queue`, throughput `virtualDisk\|read_peak` / `write_peak`); the default `readLatency_peak` / `writeLatency_peak` come back empty. | The collector reads statkeys once per resource list, logs "aria: peak stats found", asks the peak keys in the same stats call and stores `sanset_vm_{read,write}_latency_peak_ms`, `sanset_vm_latency_peak_ms`, `sanset_vm_{read,write}_iops_peak`, `sanset_vm_disk_queue_peak`, `sanset_vm_{read,write}_kbps_peak`; `sanset probe` prints an `aria peak keys` line naming them. |
| `aria-host-keys-variant` | The ESXi hosts' keys are spelled the other way (`configuration\|storagedevice\|plugstoretopology\|numberofpath`, `StorageAdapter:vmhba2\|Port_WWN`, `StorageAdapter:vmhba2\|TotalReadLatency_average`) and per-LUN `disk:<naa>` stats are off (Aria's default policy). | The collector learns the spellings from one host's properties and statkeys, still stores `sanset_esx_paths{,_active}`, `sanset_esx_multipath_policy` and `sanset_esx_hba_*`; no `sanset_esx_lun_*`. The probe's `aria per-LUN DAVG/KAVG` line says "not collected"; the host page shows "Aria has no per-LUN latency". |
| `aria-orphan-vcid` | One VM in 100 carries the VCID of a vCenter no adapter names, one in 300 no VCID. | VCIDs mapped by VM-name vote against kuparashit, single VMs by a unique name; `vc_unmapped` only for the rest, as a note (source stays healthy). |
| `aria-bad-password` | aria-1 refuses every sign-in (401 "Invalid username or password"), as after an AD password rotation the Secret missed. | One sign-in try, then none with that password for 30 minutes (shared by every instance using the same directory account), so AD never locks the account; a changed Secret is tried at once. aria-1 is `failing` on the Sources page with the reason ("sign-in held ... AD lockout"); the other Arias carry on. `sanset_source_login_refused_total`, `sanset_source_login_held_total`. |
| `aria-not-collecting` | aria-1 answers every stats query 200 with empty stat lists and lists its vCenter adapters as `NO_DATA_RECEIVING` (a vCenter certificate expired). | The cycle fails with a plain reason naming the adapters and Aria's status message, instead of counting as success ("healthy" with no data); the empty VMs are not all asked again. `sanset_aria_adapter_collecting{vc}` = 0, `kind="adapter_not_collecting"`, probe lines. |
| `aria-gone-vms` | Each Aria also lists 20 VMs as `NOT_EXISTING` (deleted or moved, kept by Aria's deletion policy), and every 10th VM as `NO_DATA_RECEIVING` with no numbers (powered off). | The gone VMs are never asked for numbers (`sanset_aria_resources_not_existing`); the powered-off ones are asked with the others but not re-fetched one by one every cycle. |
| `unisphere-perf-na` | `unisphere-1`'s StorageGroup and FEPort answers send `HostIOs` as text, `ResponseTime` as `"NaN"`, `HostMBs` as -1, and some `Timestamp`s as strings. | Text numbers and string timestamps are read; `NaN`/`N/A`/negative values are left out (never stored as 0 or -1) and counted: `sanset_source_problems_total{kind="perf_values_unreadable"}`, a probe line per category. |
| `unisphere-string-sizes` | `unisphere-1` sends volume `cap_gb`/`allocated_percent` as text (`"1,024.00"`), every 50th device `"N/A"`, and SRP capacity as text. | Sizes are read; a device with an unreadable size is kept without a size and counted (`kind="volume_values_unreadable"`, probe "N volumes with a size SANset cannot read"). |
| `unisphere-array-503` | The last array of `unisphere-1` answers 503 on every `/systems/{id}/...` call (offline or degraded). | Only that array is skipped (one call per cycle); the other arrays keep inventory and performance; the cycle is partial, the breaker stays shut (`kind="array_busy"`). Busy for the whole server only when a second array also answers 503. |
| `unisphere-perf-refused` | The first array of `unisphere-1` answers 400 "not registered for performance" to every category. | The other arrays go on; the cycle is partial (a 401/403 for one array no longer opens the breaker for the server); `kind="array_perf_refused"` names the array. |
| `unisphere-sg-gone` | `unisphere-1`'s first array lists a storage group that no longer exists, its bulk StorageGroup answer leaves out one real group, and an `id in (...)` re-fetch naming the gone group is refused with 400. | The refused re-fetch is split (at most 6 times); the real group comes back; the gone one is not asked again until the next inventory (`kind="refetch_refused"`). |
| `unisphere-ports-shape` | `unisphere-1`'s `/systems/{id}/ports` items have no `id` (`director_id` + numeric `port_id`), the WWPN as `wwn_port_name`, a null `warnings` next to the list, and one iSCSI port. | Every FC front-end port is read (`FA-1D:4`, its WWPN); `sanset probe` prints `array X: N front-end ports from /systems/X/ports (keys seen: ...)`. |
| `unisphere-ports-classic` | `unisphere-1` has no enhanced ports object (404); the ports are in the classic `sloprovisioning/symmetrix/{id}/port` list and one `symmetrixPort` per port. | Ports are read through the classic API (front-end directors only, at most 256 calls per array per hour, cached 24 h); the probe line says `from classic`. |
| `unisphere-empty-sg` | `unisphere-1`'s first array lists a storage group with no devices (`SG_EMPTY_SIM`); it never reports numbers, also asked by id. | Groups no device names are not expected each cycle: no re-fetch by id every 5 minutes, `sanset_pull_missing_objects` stays 0. |
| `unisphere-perf-message` | `unisphere-1`'s first array answers StorageGroup with 200 `{"message": "No performance data available ..."}` and no `metric_instances`. | One call per cycle, not one more per 50 groups (no re-fetch of every group); the cycle is partial, `kind="perf_empty_answer"` and a probe line quote the message. |
| `unisphere-device-odd` | `unisphere-1`'s ranged per-device answers name devices `"a1f"` (lower case, no leading zeros), send every third `timestamp` as text, `IoRate` -1, `ResponseTime` `"NaN"`, and end with a summary row naming no device. | The summary row is left out (per-device numbers are no longer switched off for an hour); `"a1f"` matches device `00A1F`; text timestamps read; -1/NaN never stored. |
| `unisphere-repl-refused` | `unisphere-1`'s first array answers 403 with Unisphere's error body (`{"message","httpStatusCode","errorCode"}`) on every `/replication/symmetrix/{id}/...` call. | `sanset_powermax_replication_read{array}` 0 for it (`kind="replication_unread"`, probe line "SRDF and SnapVX not read"); its devices' LUN page lists SRDF and SnapVX as not checked, Reclaim never calls them safe, Protection does not call its groups unprotected and names the array under Not checked. Other arrays unchanged. |
| `unisphere-ports-none` | `unisphere-1`'s first array answers `[]` for `/systems/{id}/ports` and 404 for the classic port list; its FEPort and FEDirector numbers still come. | Array page: "Partly read" line, ports listed from their numbers (no WWPN), directors count them; VM SAN path: its PowerMax targets carry a `Note` why no FA port; what-if of its director/array answers "cannot judge ... front-end ports not listed" instead of "unknown director". |
| `unisphere-masking-forms` | `unisphere-1`'s masking views on a host group carry `"host_id": ""` next to `host_group_id`; every host also has an NVMe NQN (uuid) and an iSCSI IQN initiator. | Views keep their host group; NQN/IQN names are not read as WWPNs (their last 16 hex digits made fake WWPNs that marked groups as masked to non-ESXi hosts on Reclaim). |
| `unisphere-rep-forms` | `unisphere-1`'s SRDF group `numDevices` as text, `remoteSymmetrix` as a number (leading zeros lost); storage group `rdf` as `"true"` and `numSnapVXSnapshots` as text. | SRDF state is read (it was skipped: `"true"` is no bool), device counts are not 0, the partner array id gets its 12 digits back, snapshot counts are read. |
| `unisphere-paging` | `unisphere-1`'s enhanced-API lists (volumes, storage-groups, ports, masking-views, port-groups, hosts, host-groups) come in pages of about a third: `{"<objects>": [...], "paging": {"resume_token", "total_instances", "remaining_instances"}}`, next page with `&resume_token=` (gopowermax v2.15.0). | Every page is read: all devices have their NAA, all groups, views and ports are in (page 1 only before: two thirds of the devices had no NAA). |
| `unisphere-strict-select` | `unisphere-1`'s volume list refuses (400, vendor error body) a select naming an attribute the 10.1-10.3 metadata does not list, answers only the selected attributes, `effective_used_capacity_gb` instead of `allocated_percent`; serves `/systems/volumes/metadata`. | No 400 on the hourly volume read (it was 400 + metadata + retry per array per hour); reclaim gets the space each device holds. |
| `unisphere-slow-sg` | `unisphere-1`'s StorageGroup performance answers take 20 s per hour of `time_range` (about 1.7 s for the newest interval only), and the volume list of its last array takes 40 s (`sim.UniSlowPerHour`, `sim.UniSlowVolumes`). | Inventory first, in its own share of the cycle (60% when performance data flows), each array with its own time: NAAs are saved as soon as an array is read; an array not read in time is read next cycle, not next hour (`kind="array_inventory_missing"`, `"inventory_continues"`). Each performance call gets a third of the time left: a timed-out StorageGroup read never starves the other arrays/categories. Its next window is 1 hour at most, then the newest interval only (the window moves forward, the gap is reported): "array X StorageGroup: read timed out after 60s with a 8-hour window; asking a 1-hour window at most next cycle" (`kind="perf_read_timeout"`); clean again within 2-3 cycles. |
| `unisphere-volume-nested` | `unisphere-1`'s `performance/Volume/metrics` answers in the vendor's shape (gopowermax `VolumeResult`): one result per device with its intervals under `volumeResult`. | Per-device latency is stored (`sanset_powermax_device_*`) and the LUN page's live device chart has points; before, both were silently empty. |
| `unisphere-feport-names` | `unisphere-1`'s FEPort rows carry `IOs` and `MBs` (the real FEPort metric names, PyU4V `performance_category_map`), no `HostIOs`/`HostMBs`. | Port traffic is stored as `sanset_powermax_fe_port_host_ios` / `_host_mbs` (before: only `percent_busy`). |
| `unisphere-slow-all` | `unisphere-1`'s StorageGroup asked with `metric_type=All` waits `sim.UniSlowAll` (90 s) even for the newest interval; the KPI answer is quick and has no `AllocatedCapacity`. | After one timed-out newest read the key asks KPI metrics only for a day: "... asking only the newest interval with the KPI metrics only (no allocated capacity) for a day next cycle" (`kind="perf_read_timeout"`); the next cycles are clean (before: partial every cycle, for ever). |
| `unisphere-not-registered` | `unisphere-1`'s first array is not registered for performance (`performance/Array/registrationdetails` says `diagnostic: false`) and its categories answer 200 with no `metric_instances`. Every array of every Unisphere answers the registration calls. | The cycle is partial and says why: "array X is not registered for performance (diagnostic) data on this Unisphere ..." (`kind="array_not_registered"`, asked at most once an hour per array); `sanset probe` shows the same line per array. |
| `unisphere-numeric-ids` | `unisphere-1`'s RDFS and RDFA instance ids (RDF group numbers) are JSON numbers. | The answer is read (before: the whole category answer failed to decode). |
| `unisphere-be-busy` | `unisphere-1`'s first array: back-end directors (BEDirector `PercentBusy`) at 86-94 %, few compressed requests. Normal values everywhere else (faults_pmax_deep.go). | The number is stored (`sanset_powermax_*`, deep.go); a slow VM on it gets `pmax-be-director` (a slow group on it). |
| `unisphere-compression` | `unisphere-1`'s first array: back-end directors 85-92 % busy, 80 % of `Reqs` are `CompressedReqs`. Normal values everywhere else (faults_pmax_deep.go). | The number is stored (`sanset_powermax_*`, deep.go); a slow VM on it gets `pmax-compression`. |
| `unisphere-drive-rt` | `unisphere-1`'s first array: DiskGroup `ResponseTime` 6-8 ms (normally 0.2-0.5). Normal values everywhere else (faults_pmax_deep.go). | The number is stored (`sanset_powermax_*`, deep.go); a slow VM on it gets `pmax-drives`. |
| `unisphere-wp-limit` | `unisphere-1`'s first array: Array `SystemWPEvents` 30-50 per interval while `PercentCacheWP` stays normal. Normal values everywhere else (faults_pmax_deep.go). | The number is stored (`sanset_powermax_*`, deep.go); a slow VM on it gets `pmax-wp-limit`. |
| `unisphere-sg-wp` | `unisphere-1`'s first array: the first storage group's `WPCount` at 93-99 % of its `MaxWPThreshold`. Normal values everywhere else (faults_pmax_deep.go). | The number is stored (`sanset_powermax_*`, deep.go); a slow VM on it gets `pmax-sg-write-pending`. |
| `unisphere-rdf-busy` | `unisphere-1`'s first array: RDFDirector `PercentBusy` 90-97 %, `AvgIOServiceTime` 4-6 ms. Normal values everywhere else (faults_pmax_deep.go). | The number is stored (`sanset_powermax_*`, deep.go); a slow VM on it gets `pmax-rdf-director` (with SRDF/S). |
| `unisphere-write-pacing` | `unisphere-1`'s first array: the first storage group's `AvgWritePacedDelay` 3-4 ms. Normal values everywhere else (faults_pmax_deep.go). | The number is stored (`sanset_powermax_*`, deep.go); a slow VM on it gets `pmax-srdfa-pacing`. |
| `unisphere-xcopy` | `unisphere-1`'s first array: the first storage group's `VAAIXCopyMB` 600-900. Normal values everywhere else (faults_pmax_deep.go). | The number is stored (`sanset_powermax_*`, deep.go); a slow VM on it gets `pmax-xcopy`. |
| `unisphere-read-miss` | `unisphere-1`'s first array: the first storage group's `PercentReadHit` 15-25 %, `ReadMissResponseTime` 5-7 ms. Normal values everywhere else (faults_pmax_deep.go). | The number is stored (`sanset_powermax_*`, deep.go); a slow VM on it gets `pmax-read-miss`. |
| `unisphere-fe-queue` | `unisphere-1`'s first array: FEDirector `QueueDepthUtilization` 88-96 % with `PercentBusy` 20-40 %. Normal values everywhere else (faults_pmax_deep.go). | The number is stored (`sanset_powermax_*`, deep.go); a slow VM on it gets `pmax-fe-queue`. |
| `unisphere-hot-device` | `unisphere-1`'s first array: the first device of the first storage group answers in 20-30 ms (`performance/Volume/metrics`). Normal values everywhere else (faults_pmax_deep.go). | The number is stored (`sanset_powermax_*`, deep.go); a slow VM on it gets `pmax-hot-device` (with `unisphere.device_metrics`). |
| `mds-bad-json` | `mds-a02` copies a port description into its `show interface` JSON unescaped (raw tab, `C:\data`, non-ASCII), as NX-OS does; at full scale that answer is above 1 MB and goes out as XML, so `show version` carries the same text in an extra `description` key. Strict JSON decoding fails the whole answer. | The answer is repaired (control characters and stray backslashes escaped) and read: counters and inventory as usual; problem `json_repaired`, `sanset probe` notes `json repaired`. |
| `mds-zone-forms` | Fabric A's zoneset and device-alias database give pWWNs without colons in upper case; zone `z_fault_forms` adds an interface member on `san-port-channel1` and one by domain id (`interface fc1/1 domain-id 2`). | Same pWWN members and aliases as without the fault; the san-port-channel member keeps its name; the domain-id member resolves to the logins on that port of the switch with that domain (FCID), not of the switch that reported the zone. JSON and text read the same. |
| `mds-site` | The site's shape: UCS FIs reach the MDS through F port-channels (`port-channel101`+domain, members in mode TF, trunking VSANs 10/11 or 20/21): the FI logs in once per VSAN on the port-channel and its vHBAs FDISC behind it; no ISL on the odd switches of each fabric (one director per fabric at the second site); a second VSAN `BACKUP_x`; fabric A zones by device-alias in enhanced mode, fabric B by pWWN in basic mode; `analytics type fc-scsi` in the running config of the analytics switches, and the third one of fabric B answers `fc-scsi.logical_port` with no row. PowerMax FE ports stay plain F ports. Sim limit: hosts and arrays keep their switches, so some lanes join an ISL-less switch with no route (impact counts them as no ISL route). | Connected tab: ISL 0 on ISL-less switches, FI port-channels under FIs with their hosts; VM path MDS port = the FI's port-channel; analytics on via the running config; zones resolve through the alias database. Snapshot key changes: `--fresh` once. |
| `mds-fcalias` | Every zone member is an fcalias the zoneset does not expand, with its smart-zoning role (`dev_type` init for HBAs, target for array ports; one array port in the first zone has none); "show fcalias" prints each alias, plus `FA_LEFTOVER` (a pWWN that logs in nowhere) and the empty `FA_EMPTY`. Without the fault too, "show zone status" says `smart_zoning: enabled`. | Same zoned pWWNs as without the fault; roles and fcalias names kept; `zone_smart_no_role` 1, `fcalias_unused` and `fcalias_dead_member` for `FA_LEFTOVER`, `fcalias_empty` for `FA_EMPTY`; no "Several hosts" flag (smart zoning on). |
| `mds-npv` | The last switch runs in NPV mode: it refuses `show flogi database`, `show zoneset active`, `show device-alias database` and `show fcns database local` (JSON and text). Its hosts show "not logged in" (no core switch carries them in the sim). | Its ports are saved with no logins and no zones; the cycle does not fail; FLOGI is asked hourly, not every cycle; problems `flogi_refused`, `zoneset_refused`; `sanset probe` notes `flogi: refused ... (NPV mode?)`. |
| `mds-iface-keys` | Switch 1 (`mds-a02` at small scale) answers `show interface` JSON with the row name under `interface_name`, upper case with leading zeros (`FC01/01`) and port-channels spaced (`port-channel 1`). | Same ports and counters as without the fault (names read case-insensitively from any interface key and normalised to `fc1/1`, `port-channel1`). |
| `mds-iface-text` | Switch 2 (`mds-b01` at small scale) refuses `show interface` JSON (501 "Structured output unsupported"); its printed form answers. | Ports and counters read from the printed text (`ParseInterfacesText`), JSON not asked again for a day; `sanset probe` line `text mode` names `show interface`. With neither readable the error lists the keys seen. |
| `mds-odd-keys` | Switch 3 answers the FLOGI JSON with `pwwn`/`nwwn`/`intf`/`fc_id`/`vsan_id` and the zoneset, device-alias, port-channel, topology, vsan, inventory, licence, environment and version JSON with every row key in upper case. | Same logins, zones and members, aliases, port-channels, ISLs, VSANs and hardware as without the fault (keys matched case-insensitively and by variant; JSON with rows nothing reads falls back to the printed form, remembered per switch for a day). |
| `mds-counter-windows` | `show interface counters detailed` also prints the percentage of the last 1s/1m/1hr/72hr without credits (`tx_wait_unavailable_1s` ...), changing every 5 minutes. | TxWait and RxWait totals are the same as without the fault: windowed, percent, average and peak figures are not added into a running total (no false counter resets). |
| `mds-psu-absent` | `show environment` lists PSU bays 3 and 4 as `Absent` and one sensor with `N/A`. | Empty bays are no fault on the Fabric map and get no `sanset_mds_env_ok` series; the sensor without a reading is left out, not 0 degrees. |
| `mds-flows-large` | A call joining both SAN Analytics flow queries answers HTTP 413 (too large); each query alone answers. | Each side is read in a call of its own (one more call); flows as usual; a side that still fails is problem `analytics_side_unread`, the other side's flows are kept. |
| `mds-auth-expire` | Every switch ends an `nxapi_auth` session `sim.MDSCookieLife` (600 s, as NX-OS) after it issued it and answers 401 to it. | No 401 in normal running: the client drops the cookie at 7 minutes and logs in again (`sanset_mds_nxapi_logins_total`, about one login per 7 min per switch; `sanset probe` line `nxapi session`). With a shorter life: one re-login, the call goes on. |
| `mds-reset` | The third switch (`mds-b01` at small scale) sends half of every 3rd answer and drops the connection. | The call is asked once more after 1 s (log `NX-API connection broke mid-answer`); counters and inventory as usual. |
| `mds-truncated` | The third switch ends every 3rd answer half-way and closes cleanly (JSON cut short, no length to check). | Asked once more (log `NX-API answer cut short`); counters and inventory as usual. |
| `mds-auth-fail` | The last switch refuses every login (401): a wrong or expired password. | One login per 15 minutes per switch at most (two switches refusing the same password hold it for all), so an AD/TACACS account is not locked; the error on the Sources page and in probe: `the switch refused the login (HTTP 401) (check the username and password Secret ...)`; other switches unaffected. A changed password Secret is tried at once. |
| `mds-nxapi-off` | The last switch's web server answers 502 Bad Gateway (nginx) to `/ins` (a guess at NX-API's back end down; a switch with `no feature nxapi` refuses the connection, which the client tells as `connection refused ... is 'feature nxapi' on`). | Error `the switch's web server answers but NX-API behind it does not (HTTP 502)` with what to check; the joined call is not split (no extra calls). |
| `mds-cisco-json` | Every switch answers JSON in Cisco's real layouts where they differ from the first assumptions: zoneset/zone `name` + `vsan` with an fcalias member (`fcalias_*` keys, an interface member whose `fcalias_wwn` is the switch WWN), `show topology` VSAN as `id`, transceiver rows keyed `interface_sfp`, `TABLE_port_channel_database` with member `state`, `total_no_of_flogi` (switch 2 loses a third of its FLOGI rows in JSON, text whole), 9.4 temperatures (`cur_temp`, `major_thres`, one sensor `--`). | Same logins (switch 2 read again as text, log `flogi JSON incomplete`), zones, zoneset names, members, ISLs (with VSAN), port-channel members as without the fault; optics read from JSON; the `--` sensor is left out. |
| `mds-analytics-text` | Fabric A's analytics switches answer the flow queries with a text line (`% Query timed out`) instead of JSON. | Flows read fails with the text in the source error (Sources page, probe); no flow samples, no "0 ms". |
| `mds-analytics-nolat` | Fabric A's analytics rows come without the time totals. | Flows read fails naming the missing field; not shown as 0 ms latency. |
| `mds-analytics-half` | The target-side view is refused on analytics switches. | Initiator rows are kept; the error names the failed side (warning, source degraded). |
| `mds-flogi-empty` | The last switch answers `show flogi database` with 200 and an empty table while its F ports are up and its zoneset reads fine. | Its source shows `show flogi database: no login read although N F ports are up: kept the last N logins`; the saved inventory keeps the last logins, so no flood of `hba_not_logged_in`. |
| `mds-counters` | `mds-a01`'s cumulative counters restart from 0 every 20 minutes (`clear counters` / reload); its port-channels report no `oper_speed` and its first port gives `oper_speed` as the JSON number `32`; `show interface counters detailed` adds percentage and window fields (`tx_wait_pct_1s`, `rx_wait_1m`, `tx_wait_unavbl_72hr`) and a unicast group repeating `tx_wait_cnt`. | TxWait / RxWait stay the tick counts alone; the bare `32` is 32 Gbps; each port-channel gets the sum of its up members' speeds and a utilisation; no sample is NaN, negative or a utilisation above 1; the API's plausible-step reading absorbs the reset. |
| `mds-auth` | Switch 2 (`mds-b01` at small scale) answers HTTP 401 to every NX-API call (password rotated, account locked, or its TACACS server down). | The other switches carry on. The Sources page: that switch "failing: no success for ...: login refused (HTTP 401): wrong user or password, account locked, or the switch cannot reach its AAA ..."; one `mds: switch not read` log line when it starts (not a new one every cycle); `sanset probe` FAILED line starts with the same reason. |
| `mds-flogi-fail` | Switch 3 refuses `show flogi database` (JSON and text, CLI error) while its counters answer. | Counters flow (last success moves). The last inventory is kept; the hourly read is tried again every 15 minutes, not every cycle. Sources: "partial: inventory 1h20m old (last read failed: show flogi database: command refused ...)" (after a restart: "no inventory yet: ..."). |
| `ocp-quantities` | PV sizes come as plain bytes, a decimal exponent (`1073741824e2`), lower-case kilo (`107374182.4k`); one PV per cluster says `N/A`. | Every size is read; the `N/A` one is left out of the size and named on the source's problems and in `sanset probe` ("1 PVs with a size SANset cannot read"). |
| `ocp-continue-expired` | Every continue token has expired when it comes back (410 Gone); the 410 Status carries a fresh token. | The list goes on with the fresh token (no restart, no page twice); a problem line says how often. |
| `ocp-continue-ignored` | The last OpenShift cluster ignores `continue` (a proxy dropping it) and answers the first page every time. | The list stops at the second answer with an error ("continue token twice") instead of calling until the deadline; the last good inventory stays. |
| `ocp-pods-forbidden` | `ocp-1` answers 403 to the pod list (an account that may read PVs only). | The PVs are read; the pod links of the last good read are kept; a problem line and the probe say pods cannot be listed. |
| `ocp-fc-wwid` | Every ninth PowerMax PV is a static FC PV whose WWID is written as `scsi-3...`, `wwn-0x...`, `naa.`, `0x` upper case or with colons; some say `TBD`. | All readable forms map to the device NAA; `TBD` ones get no device and are counted ("static FC PVs with a WWID SANset cannot read"). |
| `ocp-thanos-nan` | `ocp-1`'s Thanos answers `NaN` and `+Inf` for some claims. | Those samples are left out; the last value is re-emitted. |
| `ocp-thanos-shared` | `ocp-1`'s Thanos answers for two clusters (ACM observability): a `cluster` label, the same claims again for `ocp-other`; a `cluster="..."` matcher narrows it. | Nothing is stored as `ocp-1`'s (problem line and probe WARN name `openshift.thanos_selector`); with `thanos_selector: cluster="ocp-1"` only `ocp-1`'s claims are stored. |
| `ocp-thanos-forbidden` | The last cluster's Thanos answers 403 (token without `cluster-monitoring-view`). | A `pvc_fullness` source problem and a probe WARN say the token needs `cluster-monitoring-view`; the inventory is unaffected. |
| `ocp-thanos-exported` | Every Thanos gives the claim's namespace as `exported_namespace` (namespace `kube-system`), as a Prometheus without honor_labels does. | Samples carry the claim's own namespace. |
| `ocp-claim-reused` | Every 50th PV (Released) keeps the claimRef of the Bound PV before it (claim made again, reclaim policy Retain). | PVC fullness and surge attribution show the Bound PV's device, not the Released one's. |
| `ocp-unreachable` | `ocp-2` closes every connection without an answer. | The cycle fails with no progress; Sources and the OpenShift page say "connection reset ..." for `ocp-2`; its last inventory stays until it is 3 h old, then the cluster is listed as not read. |
| `ocp-token-expired` | `ocp-3` answers 401 to every call but `/version`. | "sign-in refused (HTTP 401 ...): token or password wrong or expired" on Sources, the OpenShift page and in `sanset probe` (step "token and rights"). |
| `ocp-rbac` | The last cluster answers 403 to storage classes, pods, nodes and volume attachments. | PVs are read; pods and classes are noted as refused with the API server's message; Sources says "partly read: pods cannot be listed". |
| `ocp-apf` | One list call in three answers 429 with `Retry-After: 1` (API Priority and Fairness). | Each is waited out and asked once more; the source slows; every PV is read. |
| `ocp-handles` | PowerMax SRDF Metro handles, a renamed PowerMax driver, an array no Unisphere has (`000199990000`), PowerFlex handles with no system id or with its name, Trident PVs without `protocol` or `internalName`, one NFS PV per cluster. | All resolve (Trident SAN/NAS from the storage class, FlexVol name derived); the unknown array's PVs show "array 000199990000 is not read by SANset". |
| `ocp-failed` | Every 50th PV (offset 25) is Failed, offset 40 Available still naming its claim. | Neither gets pods; both count as released when they hold a device. |
| `ocp-thanos-down` | `ocp-1`'s Thanos answers 503. | The inventory cycle is fine; "PVC fullness not read" is logged once and shown on Sources; asked again each cycle. |
| `ocp-thanos-partial` | Every Thanos answer carries a partial-response warning. | Values are kept; Sources says "PVC fullness partial". |
| `ocp-node-over-device` | On ocp-1 the first Bound PowerMax PV's multipath device waits 25 ms on its node (node-exporter through the cluster's Thanos); the array is fine. | Its PV page names `ocp-node-over-device`. |
| `ocp-path-lost` | On ocp-1 one PV sits on worker-07 with 2 of its array's 4 paths. | Check `ocp_path_lost`; its PV page names `ocp-path-lost`. |
| `ocp-no-multipath` | On ocp-1 one PV sits on worker-08 with 4 sd devices and no multipath device. | Check `ocp_no_multipath`; PV page `ocp-no-multipath`. |
| `ocp-node-fenced` | On ocp-1 worker-06 carries `node.kubernetes.io/out-of-service` and is NotReady. | Check `ocp_node_fenced`; its PVs' pages name `ocp-node-fenced`. |
| `ocp-attach-stale` | On ocp-1 one PV is also in worker-07's `volumesAttached` while its pod runs on its own node. | After 30 minutes (two hourly reads), check `ocp_attach_stale`; PV page `ocp-attach-stale`. |
| `ocp-oauth-expiry` | OpenShift OAuth (`/.well-known/oauth-authorization-server`, `/oauth/authorize`, always served; use a source with `username`): tokens live 3 seconds, and the API answers 401 for an ended one. | The token is renewed at 80% of its life and, after a 401, once more; no failed cycle. |
| `ocp-oauth-bad-password` | OpenShift OAuth refuses every sign-in with 401. | One refused sign-in, then none for 30 minutes (what the AD lockout counts); the source shows "refused the user name or password", then "sign-in paused". |
| `kup-odd-types` | kuparashit API: a host's `pwwns` as objects, a host's `fi` as a list, a VM's `naas` as objects, a VM's `hostname` as a list and `url` as an object, a datastore's `cluster` as an object; shape b adds a `null` row. | Read every item (ids from the objects, first of a list); no vCenter or download fails. An item that still cannot be read is left out and named in problems and `sanset probe`. |
| `kup-placeholders` | kuparashit API: VM `naas` "N/A" / "none" / "-", each host's `luns` with its local boot disk `mpx.vmhba32:C0:T0:L0` and "N/A", one RDM as its `vml.` id. | No fake LUNs (`naa.n/a`, local mpx disks as unused LUNs); the vml id is read as its NAA. `sanset probe` prints "N device ids ... not SAN devices ... left out". |
| `kup-name-drift` | kuparashit API: VMs name their host in upper case or as FQDN of a short host name, their datastore with a trailing space or as "[ds] path"; the vm download spells `vc01` "VC01.corp.local". | Every VM still finds its host and datastore; vc01 stays one vCenter (named as the esx download names it). |
| `kup-html` | kuparashit API: GET /vm answers 200 with a proxy's HTML page. | The cycle fails with "vm download is an HTML or XML page titled ..."; the last files stay. |
| `kup-gzip-raw` | kuparashit API: GET /vm answers gzipped bytes without `Content-Encoding`. | The answer is unzipped and read as usual. |
| `kup-joined-ids` | kuparashit API: every VM's `naas` is one joined string (`"a, b"` / `"a;b"`), every host's `luns` one space-joined string. | Each id is a device: RDMs stay RDMs (before, joined `naas` were dropped and the RDM LUNs read as unused, "unmask them"). |
| `kup-device-forms` | kuparashit API: datastore `naa` as `naa.X:1`, `/vmfs/devices/disks/naa.X` and `EMC Fibre Channel Disk (naa.X)` in turn. | Read as `naa.X`: the datastore's LUN is a datastore LUN (before, a 33-digit phantom device or "not on a SAN device", and the real LUN read as unused). |
| `kup-left-out` | kuparashit API: the first datastore is a string (left out); the second has `naa` "ERROR: device lookup timed out". | Problems say both; the vCenter is "read in part" (issue `vcenter_partial`): its unused LUNs and stale RDMs say "check first", never "unmask"/"remove mapping". |
| `kup-boot-lun` | kuparashit API: every host also lists a boot LUN only it sees. | Such a LUN says "check first: most likely its boot LUN" on its page and on Reclaim, never "unmask from 1 host". |
| `kup-esx-eui-gaps` | kuparashit API: even hosts list naa devices only (no eui.), odd hosts give eui. devices as bare hex; datastores keep eui. ids. | PowerFlex VMs still see their volumes: the host is matched to its SDC (control device, SDC name, or SDC IP) and the volumes mapped to that SDC count as seen; the bare-hex spelling counts as the same device. |
| `id-spellings` | Every source spells the ids they share its own way (the estate is the same): kuparashit vc01 bare upper-case WWPNs, `NAA.`/`EUI.` upper case, vc02 dashed or `0x` WWPNs, bare or `0x` NAAs and EUIs, upper-case FQDN hosts, `VC02.corp.local`; MDS upper-case WWPNs and `fc01/01`; Unisphere server 1 upper-case bare WWPNs and NAAs, device ids without leading zeros, `fa-1d:04`; server 2 `0x` WWPNs and 34-character NAAs, lower-case device ids, `1D:4`, array serial without leading zeros; UCS lower-case or dashed WWPNs, service profiles as upper-case FQDN; PowerFlex upper-case ids, SDC names upper-case short; OpenShift handles with short lower-case PowerMax device ids and upper-case PowerFlex ids; Harvest dashed or bare LIF WWPNs, LUN serial as text (`serial_number`) or upper-case hex; Aria vCenter URL upper case with a port, or the short name. | Every count, join, impact answer, removal verdict and metric series equals the run without it (`TestSpellingsSite`, `TestSpellingsWithOtherFaults`); a LUN, WWPN or host is found in every spelling. |
| `same-array-names` | PowerFlex system 1 reports the name of NetApp cluster 1 (`ntap-01`); nothing else changes. | The Arrays list shows both; `/arrays/ntap-01?platform=powerflex` and `?platform=ontap` open the right one, a bare name opens one and lists the other (`Same`); links from LUN, VM, capacity, heatmap and zone pages carry the platform; the LUN list `?array=ntap-01&platform=powerflex` shows only that system's volumes. |
| `same-names-sites` | PowerFlex system 2 reports the name of system 1 (`pflex-01`): same platform, same name, two sites. | Arrays list shows `pflex-01@<site>` and `pflex-01@<site>` (or `@<source>` when the sites do not differ); a bare `/arrays/pflex-01` opens one and lists the other; series of the two stay apart by instance (`TestSameNamesSites`, `TestPFSameNameQuery`). |
| `ucs-same-names-sites` | A second UCS Central (`ucsc2` in sansim) holds one domain named `ucs-01`, like the first. | Fabric and FI pages show `ucs-01@<site>` (or `@<source>`); series carry a `source` label and stay apart; unique names keep the bare key and old series without `source` still join (`TestUCSSameNamesSites`, `TestUCSSameNameQuery`, `TestQualifyUCSDomains`). |
| `kup-vc-missing` | kuparashit API: the vm download leaves out the last vCenter (esx and ds still have it). | That vCenter's file keeps its last VMs (problem `shrink_kept_last_good`, `sanset_inventory_kept{object="<vc> vm"}`, Sources page late with the reason) until it repeats 3 fetches. |
| `kup-thin` | kuparashit API: the vm download has 1 in 10 of each vCenter's VMs (200, valid JSON). | Every vCenter keeps its last VMs, as for `kup-vc-missing`. |
| `kup-etag-churn` | kuparashit API: a new ETag and `Last-Modified` now on every answer, `If-None-Match` ignored, same body. | No file rewritten, no topology rebuild; lag stays from the files' time. |
| `kup-stale` | kuparashit API: `Last-Modified` three days old. | `sanset_pull_lag_seconds{source="kuparashit"}` about 72 h; Sources page: late, "the vCenter inventory has not changed for 3d"; probe warns. |
| `kup-plain-sizes` | kuparashit API: datastore `size` as plain GB numbers (`1689.75`). | Sizes read as GB (same as "1.65TB"), and the export's problems say so. |
| `vm-partial` | sansim puts a proxy in front of VictoriaMetrics; every query answer carries `"isPartial": true` (a cluster with a storage node down, on a vmselect that ignores `deny_partial_response`). | Queries fail with "answered with part of the data": no LUN is called idle or safe, no gap refill is asked, from a partial answer. |
| `vm-inf` | Through the proxy, each query_range series gets a `+Inf` and a `NaN` point (a ratio over zero I/O). | Those points are left out; pages still load (JSON cannot carry NaN or Inf). |
| `vm-write-413` | Through the proxy, writes over 64 KB get 413 (a proxy's body cap, nginx `client_max_body_size`). | The collector halves a refused batch (at most 6 times) and keeps the size that went through; nothing is lost. |
| `vm-query-len` | Through the proxy, a query over 16 KiB gets 422 "too long query" (VictoriaMetrics' default `-search.maxQueryLen`, kept by a site's own VictoriaMetrics). | A long name list (500 VM FQDNs, hundreds of groups) is cut into parts on that list, run one after another, and the answers joined; only queries whose aggregations keep the listed label are cut. |
| `vm-html-200` | Through the proxy, every query gets an HTML sign-in page with status 200. | Pages say the answer was a web page (a proxy or sign-in page in front of the database), not "invalid character '<'". |
| `vm-write-429` | Through the proxy, every other write gets 429 `too many concurrent requests` with `Retry-After: 1` (vmauth's `max_concurrent_requests` limit). | The writer waits and sends the batch again (as for a 5xx); nothing is lost. Before, a 429 was dropped as a 4xx. |
| `vm-read-401` | Through the proxy, every query gets 401 (vmauth's password rotated). | Pages and the Sources page say "check the metrics username and password", not a JSON decode error. |
| `topology-split-vc` | With `-kup-folder`: the first vCenter's kuparashit export is split in two files that both name it (`<vc>-dc2.json` holds half its hosts and their VMs, as an export per datacenter). | The topology reads both as one vCenter (issue `vcenter_split_export`); before, the build failed on the duplicate vCenter and kept an old snapshot. |
| `topology-broken-inventory` | Writes unreadable saved inventories to `<dir>/inventory` (point `collector.inventory_dir` there): an empty PowerMax file (power loss), a PowerFlex file cut short, an OpenShift file of another shape, a UCS file holding an HTML page. | Each is left out and reported once (`sanset_source_problems_total{kind="inventory_unreadable"}`); the topology still builds from every other file. Before, any one of them stopped every build. |
| `pflex-dup-volume` | `pflex-01` lists its first volume twice. | The topology keeps it once (issue `duplicate_object`); before, the build failed on the volume table's unique key and the site kept an old snapshot. |
| `pflex-delete` | About 1 PowerFlex volume in 40 per system is deleted at its own minute, 1 to 55 minutes after start (a PVC deleted in OpenShift). It leaves the volume list; a statistics call naming it gets HTTP 500 `Could not find the volume` (4.x), leaves it out (3.6) or HTTP 400 `not found` (5.x /dtapi). Its OpenShift PV leaves the PV list, one in four stays `Released` with the stale handle. | Every PowerFlex source stays OK (no "volumes missing" error). The collector re-reads the volume list once (1 GET), drops the deleted volumes from the inventory and topology at once, and asks again for the rest. `sanset_source_objects_deleted_total` counts them. |
| `net-<mode>` | A transport fault on `aria-1`, `kuparashit` and `ocp-1` (one instance of several down). Modes: `refused`, `tls-ca`, `tls-plain`, `tls-hang`, `hang`, `drip`, `truncate`, `reset`, `html`, `redirect`, `401`, `403`, `429`, `503`, `500` (internal/sim/faults_net.go). Any source, at run time: write `<source> <mode>` lines into `<dir>/netfaults` (`<source> ok` or an empty file ends it), e.g. `echo "unisphere-2 tls-ca" > ~/fullscale/slot4/sim/netfaults`. | The other instances keep flowing. The collector logs one line per new error (then hourly), the Sources page shows the source late, then failing, with the reason in plain words ("connection refused", "TLS certificate is not trusted", "sign-in refused (HTTP 401)", "the answer was cut off midway", "answered an HTML page"), the raw error folded under it, and "paused until" while the breaker is open. Freshness notes end with the reason. Recovery clears it at the next good cycle. |

A fresh install with a fault on (no last good yet) leaves only the broken
object out; nothing else is lost.

UCS Central's certificate ends 20 days after sansim starts (the others in a year, all in `ca.pem`), so the
Sources page, Home and the brief warn about it (docs/expiry.md).
| `unisphere-wrong-password` | The last Unisphere (`unisphere-2` in Small) answers every call 401 `{"message":"Unauthorized","httpStatusCode":401,"errorCode":0}`. | At most 2 failed sign-ins per 30 minutes (one refusal, one check of `/univmax/restapi/version`), not one per cycle (6 in 30 min, past an AD lockout of 5). Sources page and probe: "SANset stopped signing in after the source refused the user name or password ... tries once more at HH:MM". `sim.Refused401` counts them. |
| `pflex-wrong-password` | The last PowerFlex system refuses both logins (4.x `/rest/auth/login`, 3.x `/api/login`) with 401. | At most 2 failed sign-ins per 30 minutes (each statistics batch used to log in again: 2 per batch). Same plain reason as above. |
| `unisphere-conn-close` | The last Unisphere closes every 4th connection without an answer (a load balancer or its connection limit). | GETs are tried again; the cycle reads every array. An error that remains says "the source closed the connection without an answer", not "EOF". |

## Game days lab gear (`-lab`)

`sansim -lab` also serves a lab ONTAP cluster (REST, :19060: svm_lab, /vol/lab_vol1/lun1 and lun2 with
policy pg_gold, FC LIFs lab_fc_01/02), a lab MDS switch (NX-API, :19061: fc1/1-8, port-channel10, zone
lab_z_esx01 VSAN 10 basic zoning, lab_z_esx02 VSAN 20 enhanced) and a vCenter simulator (:19062), all
https, and writes `<dir>/gamelab.yaml` (the `game_lab` section; `export SANSET_LAB_PW=lab-only`). Used by
`TestGameLab` and for trying lab mode (docs/gamedays.md, "Lab mode").

## NVMe-oF hosts
Every 20th ESXi cluster (index 3, 23, ...; not a NetApp one) reaches its PowerMax devices over NVMe/TCP: datastores
are `eui.<nguid>`, two TCP controllers per host on 10.50.x and 10.51.x (the first host's second one inaccessible),
and Unisphere 10.5 servers give the volume `nguid`. NetApp namespaces get NVMe/FC controllers per HBA and LIF,
optimized on the namespace's node. The kuparashit export carries them as `NVMe Controllers` (docs/nvme-paths.md).

## Dell gaps: alerts, SRP efficiency, PowerFlex cluster state
internal/sim/dellgaps.go. Every Unisphere server answers `GET /univmax/restapi/{ver}/system/alert` (with the
`created_date_milliseconds` and `acknowledged` filters) and `/system/alert/{id}`; server 0 has a critical
"Director FA-2D offline" alert, written with a serial without leading zeros and a lowercase director, as some
releases do. SRP answers carry `srp_efficiency` (DRR, overall ratio, effective used) and snapshot keys.
PowerFlex: the System answer has `mdmCluster` (system 1 `ClusteredDegraded`), system 0 has one SDS in
maintenance and one device with an `errorState`, and SDSs and SDCs carry versions.
