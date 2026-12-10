# vCenter (vSphere Web Services API): what SANset relies on, by version

Supported: vCenter 6.7, 7.0, 8.0, 9.0. Code: `internal/sources/vcenter` (govmomi v0.56.2, SOAP at `/sdk`). The
probe (`sanset probe -source <name>`) prints version and build, the API version, the query limit it read, counters
found and missing, object counts and one batch's timing: it checks every "assumed" line below on site.

| Fact | 6.7 | 7.0 | 8.0 | 9.0 | Source |
|---|---|---|---|---|---|
| SOAP endpoint `/sdk`, `RetrieveServiceContent` without a session | yes | yes | yes | yes (assumed: unchanged) | vSphere API reference; govmomi |
| Session cookie `vmware_soap_session`, idle timeout 30 min (vpxd default) | yes | yes | yes | assumed | vSphere docs (`config.vmacore.soap.sessionTimeout`); SANset calls every 5 min, so it never idles out |
| `ContainerView` + `PropertyCollector.WaitForUpdatesEx` with `maxObjectUpdates` paging and `truncated` | yes (since 6.5 for `maxObjectUpdates`) | yes | yes | assumed | API reference `WaitOptions` |
| `RetrievePropertiesEx` / `ContinueRetrievePropertiesEx` | yes | yes | yes | yes | API reference |
| `config.storageDevice.multipathInfo` (`HostMultipathInfoFibreChannelTargetTransport` `portWorldWideName`, `nodeWorldWideName`) | yes | yes | yes | assumed | API reference |
| Path state strings `active`, `standby`, `disabled`, `dead`, `unknown`; `pathState` also on newer hosts | yes | yes | yes | assumed | API reference (`HostMultipathInfoPath`) |
| `vpxd.stats.maxQueryMetrics` (advanced setting `config.vpxd.stats.maxQueryMetrics`), default 256, -1 = no limit | yes (introduced 6.0) | yes | yes | assumed | VMware KB 2107096; unreadable answers `InvalidName` (not set): SANset uses 256 |
| A QueryPerf over the limit answers a fault naming `querySpec.size` | yes | yes | yes | assumed | KB 2107096; SANset splits the batch and drops to the limit it read (then halves) on any `InvalidArgument` naming `querySpec` |
| `vpxd.stats.maxQueryMetrics` limits database (historical) queries, not real-time (interval 20) ones | assumed | assumed | assumed | assumed | KB 2107096 (now 301449) speaks of "a single database query"; telegraf's vSphere input skips the limit for real-time queries (absolute cap 50,000 metrics). Unconfirmed on site: the fallback above covers a vCenter that does apply it (one refused call per process) |
| One QueryPerf may mix VirtualMachine and HostSystem specs | yes | yes | yes | assumed | API reference (`querySpec[]`, one entity each) |
| SOAP answers gzip-compressed when the request says `Accept-Encoding: gzip` | assumed | assumed | assumed | assumed | pyVmomi asks for it by default; SANset decodes gzip when the answer says `Content-Encoding: gzip` and reads it plain otherwise, so either way works |
| `WaitForUpdatesEx` with the empty version on a collector that has a version returns everything again | yes | yes | yes | assumed | API reference (`version`: the initial data version is the empty string); the daily full read |
| Real-time interval 20 s (`intervalId 20`), about 1 hour kept on the host | yes | yes | yes | assumed | vSphere performance docs |
| Real-time samples of the last minute may be missing (host pushes every 20 s, vCenter asks on demand) | yes | yes | yes | assumed | SANset only uses complete 5-minute buckets |
| `virtualDisk.*` instances `scsiN:U`, `nvmeN:U`, `sataN:U`, `ideN:U` | yes | yes | yes | assumed | perf counter docs; SANset keeps the instance as `disk` |
| `virtualDisk.readOIO/writeOIO.latest` | yes | yes | yes | assumed | counter list; missing counters are listed by the probe and their series stay empty |
| `disk.deviceLatency/kernelLatency/queueLatency.average` per device (`naa.*`) | yes | yes | yes | assumed | counter list (esxtop DAVG/KAVG/QAVG) |
| `storagePath.*` per path (`vmhbaX:CY:TZ:LW` style or runtime name instance) | yes | yes | yes | assumed | counter list; off by default |
| `cpu.ready.summation` in ms per 20-s sample (ready % = value / (20,000 × vCPUs) × 100) | yes | yes | yes | yes | VMware KB 2002181 |
| `cpu.usage.average` in hundredths of a percent; `mem.*` in KB | yes | yes | yes | yes | counter docs |
| `VirtualCenter.FQDN` option | yes | yes | yes | assumed | used only when the URL is an IP |
| Read-only role can read `config.storageDevice` and performance | yes | yes | yes | assumed | probe warns when no host shows an FC HBA |

## Not used, on purpose

- vSphere Automation REST (`/api`, `/rest`): no storage paths, no real-time stats.
- Historical intervals (300 s and up): vCenter's database; real-time is cheaper and finer.
- `QueryAvailablePerfMetric`: one call per entity; SANset asks `*` instances instead.
- Events, tasks, alarms: not needed for paths and latency.

## Stays unconfirmed (needs a site capture)

- 9.0: anything beyond "same SOAP API"; the probe's API version line shows it.
- Whether a site changed `vpxd.stats.maxQueryMetrics` (the probe prints the value it read), and whether its vCenter
  applies it to real-time queries (a refusal shows as one `QueryPerf` fault and a log line; the batch size then drops).
- Whether vCenter gzips SOAP answers (the meter's bytes on site show it).
- Real-time completeness on very busy vCenters (how many VMs come back without samples): the cycle re-asks missing
  VMs once and reports the rest.
