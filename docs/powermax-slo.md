# PowerMax service levels: missing now and 30-day compliance

No new source call: built from numbers SANset already stores.

## Missing now (array page, Storage groups tab; `GET /api/powermax/slo`)

Every storage group with its service level (`sanset_powermax_storage_group_slo_info`, hourly) and
its write response time over the last 15 minutes. A group **misses its level** when the time is over
the line: twice the level's expected time and at least 1 ms over it (the storage-group page rule).
Groups with no level read are listed as **no service level**; Optimized/None as *no target*.
Three VictoriaMetrics queries for the whole estate, not one per group.

Parameters: `array`, `status=over,no_level,within,no_target,no_latency`, `q` (group or owner),
`sort=array|sg|level|now|ratio|iops|owner`, `desc=1`, `offset`, `limit`.

## Compliance (array page and monthly report; `GET /api/powermax/slo/compliance?array=&days=30`)

Per level, the share of 5-minute intervals in the last 30 days each group ran within the line,
from **one subquery per level** (five in all):

    avg_over_time((write_response_time <= bool LINE and on(array,id) slo_info{slo=~"(?i)LEVEL"})[30d:5m])

Averaged per level, per array and level, per owner and level (each group alike). The 20 groups
least often within are listed. Cached an hour. The monthly report has a "Service level compliance (PowerMax)" section.

Check on site: level targets (`pmaxSLOTargets` in internal/api/obj_pmaxslo.go) and that
write response time is the right measure for your groups.
