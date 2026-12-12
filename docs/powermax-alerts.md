# PowerMax alerts and PowerFlex cluster state ("is anything broken on the box?")

## PowerMax: Unisphere alert list

The only new Unisphere call of the 2026-12 gaps round. Per Unisphere server (not per array),
through the source's own budget and queue, inside the 5-minute cycle:

| Call | When | Answer used |
| --- | --- | --- |
| `GET /univmax/restapi/{ver}/system/alert?created_date_milliseconds=>{newest seen - 1 s}` | every cycle | alert ids only |
| `GET /univmax/restapi/{ver}/system/alert/{id}` | only for ids not seen before, at most 20 per cycle (the rest next cycle) | one alert |
| `GET /univmax/restapi/{ver}/system/alert?acknowledged=false` | first cycle and hourly | ids only: count of open alerts, drops acknowledged or cleared ones |

So a quiet server costs one call per 5 minutes. Filter names are the ones PyU4V
`system.get_alert_ids` sends. A server that refuses the filter (400) is listed unfiltered and new
ids are found by difference. A server without the endpoint (404 and similar) is not asked again
for an hour and is shown **"alerts not read"**, never "no alert".

Metrics (state, re-emitted every 5 minutes): `sanset_powermax_alert{instance,array,id,severity,state,type,object,object_type,text}`
(value = created time), `sanset_powermax_alerts_read{instance}`, `sanset_powermax_alerts_open{instance}`.

Where they show:

- **Array page**: open alerts under the header; health reasons line and the health score's
  *components* category (critical and fatal = crit, major and warning = warn). With no alert list
  read, *components* says **not read**, not 100.
- **Home problems**: critical and fatal alerts.
- **Events**: "PowerMax alerts" block. **Incidents**: signal source `arrayalert`.
- API: `GET /api/powermax/alerts?array=&level=crit,warn&limit=`.

Director and port status: **not added**. The existing front-end director and port reads do not
select a status field, and adding one risks the answer dropping fields on older releases. A failed
director or port shows through its alert (object `FA-2D`, `FA-2D:4`).

### Check on site

- The filter spellings (`created_date_milliseconds=>…`, `acknowledged=false`) on your Unisphere release.
- Detail field names: `alertId`, `array`, `severity`, `state`, `type`, `object`, `object_type`,
  `created_date_milliseconds`, `description`, `acknowledged`. Array serials without leading zeros and
  lowercase director names are normalised.

## PowerFlex: MDM cluster, SDS maintenance, disk errors

No new PowerFlex call: extra fields on reads SANset already makes.

| Existing read | Extra fields |
| --- | --- |
| System (`/api/types/System/instances`) | `mdmCluster.clusterState`, `clusterMode`, `goodNodesNum`, `goodReplicasNum`, MDM versions |
| SDS list | `maintenanceState`, `softwareVersionInfo` |
| Device list | `errorState`, `deviceState` |

Shown on the system page (Storage servers tab), in the health score (MDM degraded = crit, single
MDM = warn, SDS in maintenance = warn, disk error = warn), in impact (an SDS in maintenance counts as
already down; a degraded MDM cluster makes the answer "check first") and in the setup checks
(`pflex_mixed_versions`). API: `GET /api/powerflex/state?system=`. Field names: check on site.
