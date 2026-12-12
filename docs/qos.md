# QoS page

Menu: Across the SAN > QoS (`/qos`). API: `GET /api/qos`, `GET /api/qos/plan`, `GET /api/qos/plan.csv`
(internal/api/qos.go, qos_plan.go). Read only: SANset never sets a limit.

## Where it comes from

Gilad's team ran `vm_io_analyze.py` / `vm_io_web.py` (repo ilayazaria/qos): a separate collector wrote
20-second VM IOPS to a CSV, and the analyser proposed IOPS limit tiers per VM and listed the exceptions,
as a Hebrew HTML report. The QoS page does the same from data SANset already stores, and adds what is
already limited on vCenter and the arrays.

| | vm_io_analyze.py | SANset QoS page |
|---|---|---|
| Data | own collector, CSV, 20 s samples | Aria's 20-second peaks (sanset_vm_*_iops_peak); 5-minute averages where Aria keeps no peak |
| Scope | vCenter/cluster picked on the web page | vCenter, cluster, storage system, site; per vCenter, cluster and array roll-ups |
| Tiers | need = highest normal day x 1.5, Jenks on log scale, limit = need/0.8 rounded, tier 1 >= 1000 | same rules, settings on the page (tiers 2-6, headroom, days, 32 KB units, your own limits) |
| Exceptions | over the tier, routine jobs, level change, one-off peaks, latency | over the tier often (with a better tier), level change, one-off peaks, vCenter limit below the need, few days |
| Limits in place | none | vCenter disk IOPS limits, NetApp QoS policy groups (fixed, adaptive, shared), PowerMax host I/O limits + service levels, PowerFlex per-host volume limits, VAST view QoS: use now, day peak, time held back, VMs behind each |
| Storage view | none | per array: VMs per tier and how far the planned limits oversubscribe it (sum of limits / sum of usual day highs) |

Not carried over: routine-job detection by time of day (needs the 20 s series, not day highs) and the
per-VMDK "busiest disk" rule (SANset sums the VM's disks: a higher, safer need). Latency periods are on
the VM page and Why slow.

## Rules (qos_plan.go)

- Day high = highest sample of the day of read peak + write peak (never a peak added to an average).
- Need = highest normal day x headroom. Normal = not Tukey far out on a log scale (q3 + 3 IQR) and not over
  2x q3 (7+ days); with 3-6 days the top day is dropped only if over 3x the next.
- Level change: median after / before >= 1.8 (or <= 1/1.8) for 2+ days, the first changed day changed and
  80% of later days beyond the half-way level. A rise: the need counts from then on.
- Idle: need < 50 IOPS and < 1 MB/s: tier 1, not in the tier maths.
- Over often: over the tier limit on 2+ days and 30%+ of days; suggested tier = lowest limit >= p75 of
  those days.

## Limits in place (qos.go)

State: held (PowerMax over the limit >= IO-limit threshold % of time, NetApp throttle delay >= 0.5 ms, or
use >= 95%), near (>= 80%), room, idle (no I/O in 24 h), unread (PowerMax time over a limit whose value
Unisphere does not give). Metric names the collectors send: sanset_vm_disk_iops_limit{vc,vm,disk},
sanset_powerflex_volume_sdc_limit_iops|_mbs{system,volume,sdc}, sanset_vast_view_qos_max_iops|_mbs{cluster,view,policy,dir},
sanset_vast_view_qos_info{mode}; NetApp from Harvest (qos_workload_labels, qos_policy_fixed_*,
qos_policy_adaptive_labels); PowerMax sanset_powermax_sg_host_io_limit_*. Field names marked unverified in
each source's doc. VAST per-TB policies are shown as "per TB" (not sized).
