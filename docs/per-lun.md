# Per-LUN numbers

Every LUN shows its own write and read latency, IOPS and 24-hour line, not only its
volume's or storage group's.

| Platform | Where the LUN's own numbers come from | Labels (key) |
|---|---|---|
| NetApp ONTAP | Harvest `lun_avg_write_latency`, `lun_avg_read_latency` (µs), `lun_total_ops` | cluster, svm, volume, lun |
| PowerFlex | `sanset_powerflex_volume_*` (a volume is the LUN) | system, volume |
| PowerMax | `sanset_powermax_device_*` when `unisphere.device_metrics` is on; else its storage group | array, device, naa |

Names repeat across clusters, systems and arrays, so every key carries its cluster, system or array.

## Where it shows

- LUN list: Write, Read, Last 24 h and IOPS are the LUN's own. A PowerMax device without its own
  numbers shows its storage group's, marked `group`. Sorting by latency or IOPS uses the LUN's own
  number, else its group's (`/api/luns?sort=-lat`, `lunMetric` in internal/api/lunlist.go).
- `/api/lunstats?l=<naa>` (up to 200): the list cells. `Scope` is `lun` or `group`.
- LUN page: the latency chart is the LUN itself (NetApp LUN, PowerMax device), not its volume or
  group; the latency-by-layer table has a "PowerMax device" row.
- VM page: disks on PowerMax devices show the device's own latency ("per device") and no longer fold
  into one row per storage group.

## IOPS and throughput (read and write)

Not only latency: every LUN shows its load where the source has it.

| Platform | IOPS | Throughput | Read / write split |
|---|---|---|---|
| NetApp LUN | `lun_read_ops`, `lun_write_ops` (`lun_total_ops` from Harvest 25.11) | `lun_read_data`, `lun_write_data` (bytes/s) | yes |
| PowerFlex volume | `sanset_powerflex_volume_{read,write}_iops` | `..._{read,write}_bytes_per_second` | yes |
| PowerMax device (per-device pull) | `..._device_io_rate` | `..._device_host_mbs` | no, totals only |
| PowerMax storage group (no device numbers) | `..._storage_group_host_ios`, `_host_reads`, `_host_writes` | `_host_mbs` | IOPS yes, MB/s total only |

- LUN list: IOPS cell tooltip says read and write; "MB/s" column (decimal, `rateBytes`), sort `?sort=-mbps`
  (same minute cache as latency and IOPS). A group's number is marked `group`.
- `/api/lunstats`: `ReadIOPS`, `WriteIOPS`, `Bps`, `ReadBps`, `WriteBps` (bytes per second); left out when not reported.
- LUN page, Load block: `/api/luns/{naa}/load?range=` gives each number now and its 4-week normal, with the
  source named, plus IOPS and MB/s lines. For a datastore or RDM it sets the array's LUN total next to the sum of
  its VMs (Aria `sanset_vm_*_iops`, `*_kbps`, first 200 VMs, `DeviceHealth.VMsLoad`). The VM table has read and write IOPS and MB/s per VM.
- Host page: each datastore row has its LUN's IOPS and MB/s (all hosts together), sortable.

## PowerMax per-device pull (`unisphere.device_metrics`)

Off by default; turn it on per Unisphere in Settings > Sources ("Per-device numbers") or in YAML:

```yaml
sources:
  - name: unis01
    type: unisphere
    unisphere:
      device_metrics: true
      device_range: 1000   # devices per call (default)
```

Every 5 minutes, per array, the collector asks
`POST /univmax/restapi/performance/Volume/metrics` (read only, the same call as the one-click
device read) for a range of device ids: one call per `device_range` devices in a storage group
(Unisphere has numbers only for those). Each chunk keeps its own window, so a failed chunk is asked
again on its own; samples carry Unisphere's interval time. Stored fields: WriteResponseTime,
ReadResponseTime, IoRate, HostMBs (about 4 series per device: ~230k at full scale).

Load: ~2,400 devices per array is 3 calls per array per cycle. At full scale (24 arrays on 5
Unisphere servers) that is about 3 more calls a minute per Unisphere (measured with `sansim -meter`,
docs/source-load.md). The calls go through the source's budget, 429/503 slow-down and busy-skip.

Assumption to check on site: a ranged answer names each row's device (`volumeId` or a similar field;
the Dell KB shows a single device). `sanset probe` makes one ranged call over 50 devices and says
OK or "keep device_metrics off". If an answer does not name its devices, the collector skips that
array's per-device pull for an hour and Settings > Sources shows the problem; storage group numbers
are read as before.

## NetApp LUNs without a serial

Harvest's `lun_labels` normally carries the LUN serial, which gives the NAA hosts see. A LUN with no
serial (a template without it), or with `lun_size` but no `lun_labels` at all, still gets a row in the
LUN list: id `ontap.<cluster>:<svm>:<volume>:<lun>`, "Used by" = not known (kind `no_naa`, filter
"NetApp, no serial"), its own numbers from Harvest, and a "Check first" remove verdict. Once Harvest
reports the serial, the LUN gets its NAA and is matched to its hosts at the next topology build.

## Load on the VM page (IOPS and MB/s)

`GET /api/lunload?l=<naa>` (lunload.go) gives the Disks tab each LUN's IOPS and throughput from the array: NetApp
`lun_read_ops/write_ops/read_data/write_data`, PowerFlex volume read/write IOPS and bytes per second, PowerMax device
`io_rate` and `host_mbs` (totals only), else the storage group's reads, writes and MBs (`Scope: "group"`). These are the
LUN's totals (a datastore LUN includes other VMs), not per-VM-disk numbers, which Aria does not collect. Per-VM load is
`/api/vmstats` (ReadIOPS, WriteIOPS, ReadBps, WriteBps, Bps) and the `-mbps` sort of `/api/vms`.
