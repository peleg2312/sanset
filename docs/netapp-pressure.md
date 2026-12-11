# NetApp headroom and consistency points

ONTAP measures, for each node's CPU and each aggregate, where it sits on its own latency/utilisation
curve. The **optimal point** is the knee of that curve: below it more work costs little latency, past it a
little more work costs a lot. ONTAP learns the knee over weeks and says how sure it is (confidence 0-3).
Consistency points (CPs) are how a node writes NVLog (NVRAM) to disk; when they run into each other,
writes wait.

SANset shows these as **causes** in "why is this VM slow" (docs/diagnosis.md: `na-node`, `na-aggr`,
`na-back-to-back-cp`, `na-cp-nvlog-full`, `na-cp-deferred-b2b`, `na-cp-time`) and as **problems** even when
no VM is being diagnosed:

- `GET /api/netapp/pressure`: every node and aggregate past or near its optimal point, and nodes with CP
  trouble, across the estate, with the VMs behind each (VMs with a LUN on the node or on a volume of the
  aggregate). `?cluster=` returns every node and aggregate of one cluster. Cached a minute like the other
  estate answers; 14 instant reads per refresh, one series per node or aggregate (CP counts: one per CP
  type); the two 7-day medians (NVLog-full CPs, time in CPs) are the heaviest.
- Health score (docs/health-score.md): `na_headroom` and `na_cp` on the NetApp cluster, Performance.
- Pages: the NetApp cluster page (Arrays) shows every node's CPU headroom and CPs and every aggregate's
  headroom; the Health page lists the estate's problems. The component (`web/src/components/NetAppPressure.tsx`)
  takes a cluster and optionally one node or one aggregate, for the controller and pool pages.

## Rules (`internal/api/netapp_pressure.go`)

| Check | From | Warn / bad |
| --- | --- | --- |
| Headroom used | `current_utilization / optimal_point_utilization`, 15 min | 85 / 100 %. Past 100 % while the latency is under 90 % of the optimal point's stays a warning: the curve has not bent yet |
| Latency against the optimal point | `current_latency / optimal_point_latency` | 100 / 150 % |
| Spike or trend | `ewma_daily{metric="utilization"} / ewma_daily{metric="optimal_point_utilization"}` | past 100 % on the daily average: a trend (needs less load or more hardware); under 85 % while now is past: a spike (find what started) |
| Confidence | `optimal_point_confidence_factor`, 1 h | under 1.5: said in the note, the state is kept |
| Back-to-back CPs | `wafl_cp_count` back-to-back share of all CPs | 2 / 10 % |
| Deferred back-to-back CPs | deferred share | 5 / 20 % |
| NVLog-full CPs | NVLog-full CPs per minute against their median | warn: half the CPs or more and 2× the median (no median: 80 % of CPs); bad: also in CPs 70 % of the time |
| Time in CPs | `wafl_total_cp_util` | 70 / 90 %, not when no higher than 1.2× its median |

CP types are matched case- and separator-blind: `back_to_back_CP`, `back-to-back CP` and `back_to_back_cp`
are one type; `back-to-back CP start` and `total` are not counted (they repeat CPs counted under their type);
`nvlog replay takeover time limit CP` is not an NVLog-full CP.

How they fit together, for the diagnosis's side-effect table: busy or slow disks make CPs late, so
back-to-back CPs and WAFL suspends follow; the aggregate past its optimal point is the same thing seen by
ONTAP's model (it folds into "disks busy" when both fire); a write surge shows as NVLog-full CPs and ends in
back-to-back CPs; a CPU busy in WAFL or RAID makes CPs long; node headroom past the optimal point follows a
busy CPU domain, a SnapMirror transfer, a noisy neighbour or the LUN's own load.

## Sources

Harvest RestPerf and ZapiPerf (`resource_headroom_cpu.yaml`, `resource_headroom_aggr.yaml`, `wafl.yaml`,
on by default; KeyPerf has none of them), or the ontap-rest source on ONTAP 9.11+ (counter tables
`headroom_cpu`, `headroom_aggregate`, `wafl`), which writes the same names (docs/vendor/ontap-rest.md).
Names: docs/vendor/harvest.md. Without them the list says what was not read.

## Simulator and demo

sansim fault modes: `ontap-headroom-node` (ntap-01-01's CPU at ~140 % of its optimal point, a spike),
`ontap-headroom-aggr` (aggr1_01 at ~130 %, all day), `ontap-cp-nvlog-full`, `ontap-cp-deferred-b2b`,
`ontap-cp-time` (internal/sim/faults_ontap_headroom.go, faults_ontap_deep.go); the Harvest fake and the
ontap-rest fake serve the same numbers. Demo cases (their VMs keep neutral names, docs/diagnosis.md): na-node, na-aggr, na-cp-nvlog-full,
na-cp-deferred-b2b, na-cp-time, combo-na-disks-cp-head.

## Check on site

- `qos statistics resource cpu show -node <n>` and `qos statistics resource disk show` should agree with
  the headroom numbers; `node run -node <n> sysstat -x 1` shows CP types live (`B` back-to-back, `b`
  deferred, `F` NVLog full, `T` timer).
- Run `sanset probe` on one cluster and check `wafl_cp_count`'s `metric` labels: if a release spells a type
  differently than the table above, `cpKind` needs the spelling.
