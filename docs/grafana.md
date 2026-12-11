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
| `dashboards-victoriametrics/*.json` | The same 4 dashboards for a data source of the VictoriaMetrics plugin type (`victoriametrics-metrics-datasource`) instead of Prometheus. Own uids (`…-vmds`) and titles, so both sets can be imported side by side. |
| `alerts/grafana-alert-rules.yaml` | 26 alert rules in Grafana's provisioning format (folder "SANset"). |
| `alerts/sanset-rules.yaml` | The same rules as a Prometheus rule file, for vmalert or Grafana's data-source-managed rules. |
| `provisioning/datasource.yaml` (Prometheus type), `provisioning/datasource-victoriametrics.yaml` (VictoriaMetrics plugin type), `provisioning/dashboards.yaml` | Examples to drop into `/etc/grafana/provisioning/`. |

## Install

**Pick the data source type first.** SANset's store is VictoriaMetrics, so either type works:

- **VictoriaMetrics plugin** (`victoriametrics-metrics-datasource`, recommended when the plugin is installed):
  use `provisioning/datasource-victoriametrics.yaml` and `dashboards-victoriametrics/*.json`.
  With plugin releases before 0.13 the type is `victoriametrics-datasource`: run
  `sed -i 's/victoriametrics-metrics-datasource/victoriametrics-datasource/g' dashboards-victoriametrics/*.json`
  first. The Harvest picker on the Storage dashboard then lists VictoriaMetrics-plugin data sources too;
  add your Harvest database with the same plugin (it answers PromQL).
- **Prometheus** (built in, no plugin): use `provisioning/datasource.yaml` and `dashboards/*.json`.

The alert rules point at the data source by uid (`sanset-vm`) only, so the same rule file works with either type.

1. Data source: copy `provisioning/datasource.yaml` to `/etc/grafana/provisioning/datasources/`, set `url`
   to `http://<k3s-node>:30427` (SANset's vmauth) and its password ([Sign in to SANset's vmauth](#sign-in-to-sansets-vmauth)),
   or your own VictoriaMetrics when SANset writes there
   (`victoriametrics.external`, docs/deploy.md). Or add it in the UI: type VictoriaMetrics (plugin) or Prometheus, uid `sanset-vm`.
   Set its scrape interval (`timeInterval`) to `5m`: SANset writes one sample per 5 minutes, and the
   counter panels use `$__rate_interval`, which is at least 4 scrape intervals. With the default 15 s or
   1 m, TxWait, CRC and traffic panels come out empty or broken.
   The NetApp panels (Storage dashboard) read Harvest's `lun_*` series through a second picker,
   "Harvest data source". If your Harvest writes to its own database (the usual case,
   `harvest.external.url`), add that database as a Prometheus data source and pick it there; if Harvest
   writes into SANset's VictoriaMetrics (pollers in the chart, or `harvest.external.scrapeTargets`), pick
   the SANset data source. SANset never reads Harvest's database for its own series.
2. Dashboards: copy `dashboards/*.json` (or `dashboards-victoriametrics/*.json` for the plugin type) to `/var/lib/grafana/dashboards/sanset/` and
   `provisioning/dashboards.yaml` to `/etc/grafana/provisioning/dashboards/`. Or import each JSON in the UI
   (Dashboards > New > Import) and pick the data source; every dashboard has a "Data source" picker.
3. Alerts: copy `alerts/grafana-alert-rules.yaml` to `/etc/grafana/provisioning/alerting/`. If your data
   source has another uid, replace it first: `sed -i 's/sanset-vm/<your uid>/' grafana-alert-rules.yaml`.
   Every rule carries `team: san` and `severity: warning|critical` for your notification policies.
4. Restart Grafana (provisioned files are read at start).

The queries use MetricsQL (`topk_max`), so the data source must be VictoriaMetrics (vmauth or your own),
not a plain Prometheus.

## Sign in to SANset's vmauth

vmauth (NodePort 30427) answers anyone who reaches a node, and the metrics carry VM, host and array names. So
every read signs in, and only read paths are open: query, query_range, query_exemplars, series, labels, label
values, metadata and status/buildinfo. No export, import, write, delete or other status page.

- Grafana: basic auth, user `grafana` (`vmauth.auth.grafanaUser`).
- SANset's api and collector: a bearer token (Secret key `sanset-token`), set up by the chart. Nothing to do.

Both live in the Secret `<release>-vmauth-auth` (`sanset-vmauth-auth` with the bundle), made at the first
install and kept on every upgrade. Get the Grafana password on a node:

```sh
kubectl -n sanset get secret sanset-vmauth-auth -o jsonpath='{.data.grafana-password}' | base64 -d; echo
```

Put it in Grafana:

- In the UI: Connections > Data sources > SANset > Authentication: Basic authentication, User `grafana`,
  Password as above > Save & test. It must say the data source is working.
- Provisioned: `provisioning/datasource.yaml` has `basicAuth: true`, `basicAuthUser: grafana` and
  `basicAuthPassword: $SANSET_VM_PASSWORD` under `secureJsonData`. Set `SANSET_VM_PASSWORD` in Grafana's
  environment (for example `/etc/sysconfig/grafana-server`, mode 600), or paste the password in its place.
  Restart Grafana.

**After the upgrade that brings this, Grafana's SANset panels and alerts answer 401 until the password is in
the data source.** Do it in the same change window; the alert rules show "Error" meanwhile.

New password: `kubectl -n sanset delete secret sanset-vmauth-auth`, run the same `helm upgrade` again (the
vmauth pods restart with the new one; SANset picks its new token up within a minute), then put the new
password into Grafana.

Your own values instead: make a Secret with the keys `grafana-password` and `sanset-token` (letters and
digits, no quotes), set `vmauth.auth.existingSecret: <name>` and upgrade. After changing that Secret:
`kubectl -n sanset rollout restart deployment sanset-vmauth`. Needed with `helm template` (GitOps), where
the chart cannot see the Secret already there and would make new values on every render.

`vmauth.auth.enabled: false` takes the sign-in away (a lab only); the read-only paths stay.

## Alert rules

Limits are SANset's built-in thresholds (Settings > Thresholds, docs/settings.md), so Grafana and the
SANset pages agree on what is busy or slow. A threshold changed in Settings does not change the rules;
edit the rule in Grafana.

| Rule | Fires when | For | Severity |
| --- | --- | --- | --- |
| SansetSourceStale | no successful pull for 3 of its intervals (at least 15 min; kuparashit is hourly) | 5m | warning |
| SansetSourceFailing | 3+ failed pulls in 30 min | - | warning |
| SansetSourceNeverWorked | pulls fail and the source has no successful pull since the collector started (SansetSourceStale cannot see it) | 15m | warning |
| SansetSourceCannotStart | the collector cannot build the source (password or token file missing, bad CA) | 10m | warning |
| SansetMetricGaps | gap coverage under 95% | 15m | warning |
| SansetTopologyBuildFailing | topology builds fail (full disk, unreadable inventory); pages keep the last good one | 15m | warning |
| SansetNoCollectorLeader | no collector holds the Lease | 5m | critical |
| SansetTwoCollectorLeaders | both collector pods report `sanset_collector_leader` 1 (split brain) | 10m | critical |
| SansetMetricsDiskFilling | a VictoriaMetrics copy reaches its free-space floor within 30 days and retention will not stop it (docs/metrics-storage.md) | 1h | warning |
| SansetMetricsDiskFull | the same within 7 days | 1h | critical |
| SansetMetricsDiskLow | a VictoriaMetrics copy has under 2x its free-space floor left | 30m | warning |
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
| SansetOffHourOfWeekNormal | latency score over 3 against the same hour of the week (docs/anomaly.md) | 15m | warning |
| SansetPowerFlexDegraded | pool has data with one copy only | 10m | critical |
| SansetPoolFullSoon | pool full within 30 days | 1h | critical |
| SansetPoolFilling | pool full within 90 days | 1h | warning |
| SansetPoolAlmostFull | pool over 90% used | 1h | warning |
| SansetPoolSurge | pool grew suddenly in 3 hours (docs/capacity-surge.md) | 0m | warning |
| SansetPVCAlmostFull | OpenShift claim's filesystem over 90% full | 30m | warning |
| SansetIncidentCritical | a critical SANset incident is open (docs/incidents.md) | - | critical |
| SansetIncident | any other SANset incident is open | 10m | warning |

The MDS rules follow Cisco port-monitor counters (credit-loss-reco, tx-wait, invalid-crc, timeout-discards,
tx-datarate), measured over SANset's 5-minute samples instead of the switch's 1-second polls, so short
bursts are smoothed out. The "slower than normal" rules need the collector's baselines
(`sanset_baseline_write_latency_ms`, every 6 hours) and stay quiet until the first run.
"No data" is treated as OK; SansetSourceStale covers a source that stops sending.

## Incidents: send alerts to SANset, mute what an incident covers

SANset groups problems into incidents (docs/incidents.md) and can take your Grafana alerts as signals.

1. Contact point: Alerting > Contact points > New, type **Webhook**, URL
   `https://<sanset>/api/alerts/grafana`, HTTP method POST, and under Optional settings
   **Authorization header**: scheme `Bearer`, credentials = the token (Helm: `api.incidents.webhookTokenKey`
   in `credentials.existingSecret`; outside Helm: `api.incidents.webhook_token_file`). Basic auth with the
   token as password works too.
2. Notification policy: route the alerts you want grouped (VM, host, array, switch rules; matcher e.g.
   `team=san`) to that contact point as well, with "Continue matching" on so your normal receivers still
   get them. Keep the repeat interval at 4 h or less: a firing alert not sent again for 6 h counts as ended.
   SANset ignores its own `SansetIncident*` alerts if they come back.
3. Labels SANset maps to its objects: `vm` (+ `vc`), `host`/`esxi_host` (+ `vc`), `naa`/`device`,
   `array` (+ `sg` or `director`), `switch` or `instance` (+ `port`), `system` (+ `pool`/`volume`),
   `cluster` + `svm` + `volume` or `aggr` (NetApp), `pv` + `ocp_cluster`, `datastore` + `vc`, `fabric`, `vc`.

Muting: Grafana-managed alerting has no inhibition rules, so mute in the query. The api serves
`sanset_incident_open{incident,kind,element,severity,...}` with the element split into the labels SANset's
series use (`array`, `sg`, `switch`, `port`, `vc`, `host`, `system`, `pool`, `cluster`, `aggr`), and the
blast radius as `sanset_incident_vm{incident,vc,vm}` and `sanset_incident_host{incident,vc,host}` (up to
5,000 VMs per incident). Append to a per-object rule's query, for example:

    # per-VM rule: quiet while the VM is inside an open incident
    <your VM query> unless on (vc, vm) group by (vc, vm) (last_over_time(sanset_incident_vm[10m]))
    # per-group rule: quiet while its array has an open incident
    <storage group query> unless on (array) group by (array) (last_over_time(sanset_incident_open[10m]))

These names are served only when sign-in is off: `/metrics` is open (vmagent scrapes it without signing in),
so with sign-in on it carries `sanset_incident_open{incident,kind,severity}` and the counts
`sanset_incident_vms{incident}` / `sanset_incident_hosts{incident}` only, and per-object rules cannot be muted
by element; the alert links to the incident, whose page names them.

Then only `SansetIncidentCritical` / `SansetIncident` notify, once per incident. Every api replica serves
the same series (add `max by` or `group by` as above).

## Changing the pack

The files are generated from `internal/grafana` (`rules.go`, `dashboards.go`). Edit there, then run

    go test ./internal/grafana -update

CI fails when the files differ from the code, when a query names a series SANset does not write, or
when the JSON/YAML does not parse.

Tested against the full-scale simulator (docs/simulation.md) with a real VictoriaMetrics: every
dashboard query and rule query returns data except the ones that need a condition the simulator does not
produce (see the PR for the list).
