# NetApp end to end: what Harvest really exports, and how SANset shows it

Sources read (vendor code, not run): `github.com/netapp/harvest/v2@v2.0.0-20261209144714-5d5ebbfe2f21`
(`conf/rest/*/lun.yaml`, `conf/rest/9.14.0/volume.yaml`, `conf/restperf/9.12.0/lun.yaml`,
`conf/zapi/cdot/9.8.0/lun.yaml`), `github.com/netapp/trident@v19.10.1+incompatible` (LUN serial to NAA).

## Inventory (Harvest Rest/ZAPI collectors, hourly)

| Object | Harvest source | Labels SANset uses | Notes |
|---|---|---|---|
| `lun_labels` (Rest, ONTAP 9.12+) | `api/private/cli/lun` (`conf/rest/9.12.0/lun.yaml`) | keys `lun, node, qtree, svm, volume`; labels `serial_hex, state` | `serial_hex` is ONTAP's CLI `serial-hex` (24 hex digits, lower case). NAA = `naa.600a0980` + serial_hex (Trident builds it the same way from the 12-char serial). |
| `lun_*` (ZAPI) | `lun-get-iter` (`conf/zapi/cdot/9.8.0/lun.yaml`) | `path` split by LabelAgent into `volume,lun`; `vserver => svm` | **No serial at all** in Harvest's ZAPI Lun template. A site still on ZAPI gets LUNs with no NAA: SANset lists them (`no_naa`) and now says per cluster "N LUNs without a serial" on its Sources row. |
| `lun_size`, `lun_size_used` | same objects | as above | bytes |
| `volume_labels` (Rest) | `api/private/cli/volume` (`conf/rest/9.14.0/volume.yaml`) | keys `aggr, node, style, svm, volume`; label `type` | `aggr` is `aggr_list` (a FlexGroup gives "a1,a2": `SplitAggrs`), `node` is `nodes`. Because `aggr` and `node` are keys, a `vol move` makes a new series: SANset's 2 h re-read picks the current one. |
| `volume_size` | same | | bytes |
| `fc_lif_labels` | SANset's own `sanset_fc_lif.yaml` (`/api/network/fc/interfaces`) | `wwpn, svm, lif, home_node, home_port, state` | Harvest has no FC LIF WWPN template of its own; default `fcp_lif` RestPerf names LIFs only. |

## Performance (RestPerf, every minute in Harvest's default; 5 min on this site)

`conf/restperf/9.12.0/lun.yaml`: counter table `lun`, instance `id` = `/vol/<vol>/[<qtree>/]<lun>:<uuid>`,
split into `volume, lun` (**no qtree label**: two same-named LUNs in different qtrees of one volume share
one perf series in Harvest itself). Keys: `lun, svm, volume`. `avg_read_latency`, `avg_write_latency` are
**microseconds** (SANset divides by 1000 everywhere: lunstats, diagnose, alerts, insights); `total_ops`
= `read_ops + write_ops` (MetricAgent), per second; `*_data` bytes/s.

## What a half-working Harvest looked like on SANset (before round 3)

Harvest is not a SANset source, so Settings > Sources had no NetApp row unless SANset scraped the
exporters itself, and even then one row per exporter URL, healthy whenever the URL answered.

| Real-site case | Before | Now |
|---|---|---|
| Harvest poller for one cluster down (or cluster unreachable from Harvest) | Labels read with a 6 h window: cluster looked current for 6 h, then kept "stale" up to 7 days with only a log line. LUN list showed it as normal. | Per-cluster `harvest` row: failing after 2 h ("Harvest has sent nothing new for NetApp cluster X for over 2 hours ..."), then "Harvest reports nothing ... last read <time>: LUNs kept as last read, up to 7 days". Same lines in source problems and `sanset probe`. Grafana's stale-source alert fires after 3 h (interval 1 h). |
| RestPerf stopped (perf poller dead, Lun/Volume perf template missing) but Rest still runs | LUN list numbers blank, no reason; **Reclaim judged the cluster's LUNs and volumes on the old 30-day peak: a cluster whose perf stopped looked idle** | Row late: "Harvest sends ... LUN list but no LUN performance (no lun_total_ops in 15 min)". Reclaim needs numbers from the cluster in the last 2 h, else the LUN/volume counts as "no data". |
| ZAPI collector (no serial) | `no_naa` rows; only a probe count | Row late with "N LUNs without a serial ...". |

## Load

One extra instant query per hourly inventory read (`count by (cluster) (last_over_time(lun_total_ops[15m]))`)
and two per Reclaim page build (`count by (cluster)` of `lun_total_ops` / `volume_total_ops` over 2 h). All go
to VictoriaMetrics or Harvest's own database, never to ONTAP.

## Checked and fine

- NAA rule `naa.600a0980` + hex(serial) matches Trident; serial_hex lower-cased; 12-char raw serial hexed.
- Latency units µs -> ms on every NetApp read (`/ 1000` or `* 0.001`), sizes in bytes.
- Volume `aggr` list for FlexGroups split; SnapMirror destination volumes (`type=dp`) not reclaim candidates.
- NetApp LUNs are never "safe to remove" on the LUN page (igroups are not read): always check first.

## Questions for Gilad

- Does the site's Harvest run the Rest Lun template (serial_hex) on every cluster, or ZAPI on some?
- Is RestPerf on for Lun and Volume on all 18 clusters (some sites trim it to Volume only)?
