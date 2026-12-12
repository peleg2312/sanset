# QoS page

Menu: Across the SAN > QoS (`/qos`). API: `GET /api/qos`, `GET /api/qos/plan`, `GET /api/qos/plan.csv?file=tiers|vms|exceptions`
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
| Exceptions | check tier, routine jobs over the limit, level change, substantial peaks, latency | the same five (per day), plus a vCenter limit below the need, few days |
| Outputs | Hebrew HTML report, _tiers.csv, _vms.csv, _exceptions.csv | the page in English, the same three CSVs (script columns first, then SANset's) |
| Limits in place | none | vCenter disk IOPS limits, NetApp QoS policy groups (fixed, adaptive, shared), PowerMax host I/O limits + service levels, PowerFlex per-host volume limits, VAST view QoS: use now, day peak, time held back, VMs behind each |
| Storage view | none | per array: VMs per tier and how far the planned limits oversubscribe it (sum of limits / sum of usual day highs) |

Gilad 2026-12-12: "make it work similar to the script, just add more things, keep the core idea". The plan
follows the script's steps and numbers; what differs only comes from SANset storing daily numbers from Aria,
not every 20-second sample:

- Day high: the script takes the level held for 60 s in total (4th highest 20 s sample). SANset takes the
  day's 2nd highest 5-minute peak (`quantile_over_time(0.9965, peak[1d])`): a spike under a minute fills one
  window, so it is left out the same way.
- Routine jobs: found from when the day's busiest moment happened (`tmax_over_time`), same rule as
  mark_recurring (within 30 min on 60% of days, 4+ runs; weekly: same weekday, 3+ runs; a run over 2x the
  job's usual is not routine). A job that holds its level for more than a few minutes raises the held day high, so
  it counts in the need (like `--fit-routine`; the rest of the day cannot be split from it without every
  sample); a short one does not. Runs over the limit are listed for the owner, as in the script.
- Exceptions are per day (busiest sample of the day over the tier limit), not 20-second runs.
- VM IOPS = read + write of the whole VM; the script's default is the busiest VMDK (per-disk peaks are not
  in Aria). That gives a higher, safer need.
- Days are UTC days; routine job times are shown in the browser's time zone.

## Rules (qos_plan.go)

- Day high = read peak + write peak, held level (above); busiest sample = max_over_time of the peaks.
- Need = highest normal day x headroom. Normal = not Tukey far out on a log scale (q3 + 3 IQR) and not over
  2x q3 (7+ days); with 3-6 days the top day is dropped only if over 3x the next. Under 7 days: provisional.
- Level change: on the daily 95th percentile of 5-minute IOPS, working days only (weekend fri,sat;
  weekend= changes it): median after / before >= 1.8 (or <= 1/1.8), 2+ days, floor 50 IOPS, first changed
  day changed and 80% of later days beyond the half-way level. Up or down, the need counts from then when
  2+ days follow.
- Idle: need < 50 IOPS and < 1 MB/s: tier 1, not in the tier maths.
- Substantial peaks: busiest sample over max(2x usual day high, 500 IOPS) or over max(2x usual MB/s, 50 MB/s),
  routine runs excluded. Shown with one-off days over the limit.
- Check tier: one-off days over the limit on 2+ days and 30%+ of the days used; suggested tier = lowest limit
  >= p75 of those days' peaks.
- High latency: the day's worst 5-minute latency >= max(20 ms, 3x the VM's 30-day p95).

## Limits in place (qos.go)

State: held (PowerMax over the limit >= IO-limit threshold % of time, NetApp throttle delay >= 0.5 ms, or
use >= 95%), near (>= 80%), room, idle (no I/O in 24 h), unread (PowerMax time over a limit whose value
Unisphere does not give). Metric names the collectors send: sanset_vm_disk_iops_limit{vc,vm,disk},
sanset_powerflex_volume_sdc_limit_iops|_mbs{system,volume,sdc}, sanset_vast_view_qos_max_iops|_mbs{cluster,view,policy,dir},
sanset_vast_view_qos_info{mode}; NetApp from Harvest (qos_workload_labels, qos_policy_fixed_*,
qos_policy_adaptive_labels); PowerMax sanset_powermax_sg_host_io_limit_*. Field names marked unverified in
each source's doc. VAST per-TB policies are shown as "per TB" (not sized).
