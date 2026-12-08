# Grafana pack

SANset ships ready dashboards and alert rules for the site's existing Grafana
in `deploy/grafana/` (also in the air-gap bundle under `grafana/`). Nothing in
the pack calls out: it only queries SANset's VictoriaMetrics.

| File | What it is |
| --- | --- |
| `dashboards/sanset-collectors.json` | Is SANset reading every source, on time, without holes: per-source table (last success, lag, pull time, failures, gap coverage), pull load on each source. |
| `dashboards/sanset-storage.json` | Latency: PowerMax storage groups (top 10, slower-than-normal ratio, host I/O limit), front-end ports and directors, PowerFlex volumes, pools and rebuilds, NetApp LUNs (Harvest), top VMs (Aria). |
| `dashboards/sanset-fabric.json` | Cisco MDS: utilization, TxWait, credit loss, timeout discards, zero Tx credits, CRC and link errors, weakest optics (Rx dBm), ports down, UCS FC uplinks, logins. Filter by fabric and switch. |
| `dashboards/sanset-capacity.json` | Pools by runway (days left, used, growth per day), SRP and PowerFlex fill, OpenShift volumes. |
| `alerts/grafana-alert-rules.yaml` | 24 alert rules in Grafana's provisioning format (folder "SANset"). |
| `alerts/sanset-rules.yaml` | The same rules as a Prometheus rule file, for vmalert or Grafana's data-source-managed rules. |
| `provisioning/datasource.yaml`, `provisioning/dashboards.yaml` | Examples to drop into `/etc/grafana/provisioning/`. |

## Install

1. Data source: copy `provisioning/datasource.yaml` to `/etc/grafana/provisioning/datasources/`, set `url`
   to `http://<k3s-node>:30427` (SANset's vmauth), or your own VictoriaMetrics when SANset writes there
   (`victoriametrics.external`, docs/deploy.md). Or add it in the UI: type Prometheus, uid `sanset-vm`.
   Set its scrape interval (`timeInterval`) to `5m`: SANset writes one sample per 5 minutes, and the
   counter panels use `$__rate_interval`, which is at least 4 scrape intervals. With the default 15 s or
   1 m, TxWait, CRC and traffic panels come out empty or broken.
   The NetApp panels (Storage dashboard) read Harvest's `lun_*` series through a second picker,
   "Harvest data source". If your Harvest writes to its own database (the usual case,
   `harvest.external.url`), add that database as a Prometheus data source and pick it there; if Harvest
   writes into SANset's VictoriaMetrics (pollers in the chart, or `harvest.external.scrapeTargets`), pick
   the SANset data source. SANset never reads Harvest's database for its own series.
2. Dashboards: copy `dashboards/*.json` to `/var/lib/grafana/dashboards/sanset/` and
   `provisioning/dashboards.yaml` to `/etc/grafana/provisioning/dashboards/`. Or import each JSON in the UI
   (Dashboards > New > Import) and pick the data source; every dashboard has a "Data source" picker.
3. Alerts: copy `alerts/grafana-alert-rules.yaml` to `/etc/grafana/provisioning/alerting/`. If your data
   source has another uid, replace it first: `sed -i 's/sanset-vm/<your uid>/' grafana-alert-rules.yaml`.
   Every rule carries `team: san` and `severity: warning|critical` for your notification policies.
4. Restart Grafana (provisioned files are read at start).

The queries use MetricsQL (`topk_max`), so the data source must be VictoriaMetrics (vmauth or your own),
not a plain Prometheus.

## Alert rules

Limits are SANset's built-in thresholds (Settings > Thresholds, docs/settings.md), so Grafana and the
SANset pages agree on what is busy or slow. A threshold changed in Settings does not change the rules;
edit the rule in Grafana.

| Rule | Fires when | For | Severity |
| --- | --- | --- | --- |
| SansetSourceStale | no successful pull for 3 of its intervals (at least 15 min; kuparashit is hourly) | 5m | warning |
| SansetSourceFailing | 3+ failed pulls in 30 min | - | warning |
| SansetMetricGaps | gap coverage under 95% | 15m | warning |
| SansetNoCollectorLeader | no collector holds the Lease | 5m | critical |
| SansetPortCreditLoss | any credit loss recovery in 10 min | - | critical |
| SansetPortTxWait | TxWait over 10% of the time (15 min average) | 15m | warning |
| SansetPortBusy | port over 90% of line rate (15 min average) | 15m | warning |
| SansetPortCRC | over 5 CRC errors in 15 min | - | warning |
| SansetOpticRxWeak | SFP Rx power below the optic's own low warning level | - | warning |
| SansetSwitchHealthFail | an MDS switch health check failed (docs/switch-health.md) | - | warning |
| SansetOpticRxDropping | SFP Rx power 1.5 dB or more below its 7-day median | 2h | warning |
| SansetPortTimeoutDiscards | over 50 timeout discards in 15 min | - | warning |
| SansetPortWentDown | port up earlier today, down now | 10m | warning |
| SansetUCSUplinkDown | fewer FC uplinks up on an FI than earlier today | 10m | warning |
| SansetStorageGroupSlow | SG writes over 5 ms and 2x its 4-week normal | 15m | warning |
| SansetHostIOLimit | SG over its host I/O limit 25% of the time | 15m | warning |
| SansetFEPortBusy | PowerMax FE port over 70% busy | 15m | warning |
| SansetFEDirectorBusy | FE director over 80% busy | 15m | warning |
| SansetFEDirectorQueue | FE director queue over 80% used | 15m | warning |
| SansetPowerFlexVolumeSlow | volume writes over 5 ms and 2x normal | 15m | warning |
| SansetPowerFlexDegraded | pool has data with one copy only | 10m | critical |
| SansetPoolFullSoon | pool full within 30 days | 1h | critical |
| SansetPoolFilling | pool full within 90 days | 1h | warning |
| SansetPoolAlmostFull | pool over 90% used | 1h | warning |

The MDS rules follow Cisco port-monitor counters (credit-loss-reco, tx-wait, invalid-crc, timeout-discards,
tx-datarate), measured over SANset's 5-minute samples instead of the switch's 1-second polls, so short
bursts are smoothed out. The "slower than normal" rules need the collector's baselines
(`sanset_baseline_write_latency_ms`, every 6 hours) and stay quiet until the first run.
"No data" is treated as OK; SansetSourceStale covers a source that stops sending.

## Changing the pack

The files are generated from `internal/grafana` (`rules.go`, `dashboards.go`). Edit there, then run

    go test ./internal/grafana -update

CI fails when the files differ from the code, when a query names a series SANset does not write, or
when the JSON/YAML does not parse.

Tested against the full-scale simulator (docs/simulation.md) with a real VictoriaMetrics: every
dashboard query and rule query returns data except the ones that need a condition the simulator does not
produce (see the PR for the list).
