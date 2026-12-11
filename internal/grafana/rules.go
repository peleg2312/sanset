// Package grafana generates the Grafana pack in deploy/grafana: dashboards
// and alert rules over the series SANset writes to VictoriaMetrics.
// The files are written by `go test ./internal/grafana -update`; CI checks
// they match this code (docs/grafana.md).
package grafana

import (
	"fmt"
	"strings"

	"github.com/peleg2312/sanset/internal/config"
)

// Rule is one alert. Query has no comparison, so the same rule can be
// written as a Prometheus/vmalert rule ("Query Op Value") and as a Grafana
// rule (query, reduce last, threshold).
type Rule struct {
	Group    string
	Name     string
	Query    string
	Op       string // ">" or "<"
	Value    float64
	For      string // "0m" fires on the first evaluation
	Severity string // warning | critical
	Summary  string // may use {{ $labels.x }}
	Why      string
}

// Expr is the Prometheus form of the rule.
// "and"/"or" bind looser than a comparison, so such queries get brackets.
func (r Rule) Expr() string {
	q := r.Query
	if strings.Contains(q, " and ") || strings.Contains(q, " or ") || strings.Contains(q, " unless ") {
		q = "(" + q + ")"
	}
	return fmt.Sprintf("%s %s %s", q, r.Op, num(r.Value))
}

func num(v float64) string {
	return strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%.6f", v), "0"), ".")
}

// Samples arrive every 5 minutes (state series re-emitted every 5), a
// little over the 5-minute lookback of an instant query, so bare gauges are
// read with last_over_time.

// StaleRatio is a source's time since its last good pull over the time it
// may take: 3 of its pull intervals (sanset_pull_interval_seconds), at least
// 15 minutes; 15 minutes for a collector that does not export the interval.
// Above 1 = stale, the Sources page's "failing" rule. A fixed 15 minutes
// fired all the time for kuparashit (hourly) and the export files.
const StaleRatio = `(time() - max by (source, instance) (sanset_source_last_success_timestamp)) / ` +
	`(max by (source, instance) (clamp_min(3 * sanset_pull_interval_seconds, 900)) or ` +
	`max by (source, instance) (sanset_source_last_success_timestamp) * 0 + 900)`

// Rules returns every alert. Thresholds come from SANset's built-in limits
// (Settings > Thresholds), so Grafana and the UI agree on "busy" and "slow".
func Rules() []Rule {
	t := config.DefaultThresholds
	port := `instance, fabric, port`
	return []Rule{
		// Collectors: is SANset itself seeing everything?
		{"sanset-collectors", "SansetSourceStale",
			StaleRatio, ">", 1, "5m", "warning",
			`{{ $labels.source }} {{ $labels.instance }}: no successful pull for 3 intervals`,
			"The collector cannot read this source. Pages show older numbers for everything behind it. Check the Sources page for the error."},
		{"sanset-collectors", "SansetSourceFailing",
			`max by (source, instance) (increase(sanset_pull_failures_total[30m]))`, ">", 2, "0m", "warning",
			`{{ $labels.source }} {{ $labels.instance }}: pulls are failing`,
			"Three or more failed pulls in 30 minutes. The circuit breaker backs off; missed windows are refilled where the source keeps history."},
		{"sanset-collectors", "SansetSourcePartial",
			`max by (source, instance) (sanset_pull_partial)`, ">", 0, "30m", "warning",
			`{{ $labels.source }} {{ $labels.instance }}: half working, part of its data is missing`,
			"Every cycle for 30 minutes brought only part of the data (one array, category or set of objects fails). Its other numbers are fresh, so SansetSourceStale does not fire. The Sources page says which part and why."},
		// A source that never had a good pull has no last-success series, so
		// SansetSourceStale cannot see it, and the breaker's back-off (up to 30
		// minutes between tries) keeps SansetSourceFailing from holding.
		{"sanset-collectors", "SansetSourceNeverWorked",
			`max by (source, instance) (sanset_pull_failures_total) unless on (source, instance) max by (source, instance) (sanset_source_last_success_timestamp)`, ">", 0, "15m", "warning",
			`{{ $labels.source }} {{ $labels.instance }}: has never been read successfully`,
			"Every pull of this source failed since the collector started (wrong URL, account or certificate). Nothing from it is stored. The Sources page says why."},
		{"sanset-collectors", "SansetSourceCannotStart",
			`max by (source, instance) (last_over_time(sanset_source_last_error_timestamp{kind="config"}[10m]))`, ">", 0, "10m", "warning",
			`{{ $labels.source }} {{ $labels.instance }}: the source cannot start`,
			"The collector could not even build this source (password or token file missing, bad CA file), so it never polls and has no pull metrics. The Sources page says which file."},
		{"sanset-collectors", "SansetMetricGaps",
			`min by (source, instance) (sanset_gap_coverage_ratio)`, "<", 0.95, "15m", "warning",
			`{{ $labels.source }} {{ $labels.instance }}: under 95% of expected samples stored`,
			"The gap checker found missing samples it could not refill (docs/gaps.md)."},
		{"sanset-collectors", "SansetTopologyBuildFailing",
			`max(sanset_topology_build_failing)`, ">", 0, "15m", "warning",
			`SANset topology builds are failing`,
			"The pages keep the last good topology, which grows old: new VMs, LUNs and zoning changes do not show. The collector log says why (often a full data disk or an unreadable saved inventory)."},
		{"sanset-collectors", "SansetMetricsBehind",
			`time() - max(last_over_time(sanset_heartbeat_timestamp_seconds[6h]))`, ">", 600, "5m", "warning",
			`The metrics database Grafana reads is more than 10 minutes behind`,
			"The heartbeat the collector writes every minute is old on the replica this datasource reads: that VictoriaMetrics stopped taking writes (disk below minFreeDiskSpace makes it read-only but healthy) or the collectors stopped. SANset's own pages read the fresher replica; free the disk (docs/deploy.md)."},
		{"sanset-collectors", "SansetNoCollectorLeader",
			`max(sanset_collector_leader) or vector(0)`, "<", 1, "5m", "critical",
			`No active SANset collector`,
			"Neither collector pod holds the Lease, so nothing is polled. Check the collector pods."},
		{"sanset-collectors", "SansetTwoCollectorLeaders",
			`sum(sanset_collector_leader)`, ">", 1, "10m", "critical",
			`Both SANset collectors act as leader`,
			"Both collector pods run the source jobs, so every source gets twice the calls and topology.db is built twice. Usually a collector frozen past its lease or a Kubernetes API that answers one pod and not the other: restart the pod whose log lacks recent lease renewals."},
		{"sanset-collectors", "SansetSourceCertExpiring",
			`min by (source, instance) ((last_over_time(sanset_source_cert_expiry_timestamp[1d]) - time()) / 86400)`, "<", 30, "1h", "warning",
			`{{ $labels.source }} {{ $labels.instance }}: TLS certificate ends in {{ $value | printf "%.0f" }} days`,
			"The source's certificate ends soon; after that SANset (and every other client) cannot connect. Renew it (docs/expiry.md)."},
		{"sanset-collectors", "SansetSourceCertExpiryCritical",
			`min by (source, instance) ((last_over_time(sanset_source_cert_expiry_timestamp[1d]) - time()) / 86400)`, "<", 7, "1h", "critical",
			`{{ $labels.source }} {{ $labels.instance }}: TLS certificate ends in {{ $value | printf "%.0f" }} days`,
			"Under a week left on the source's certificate. Renew it now (docs/expiry.md)."},
		{"sanset-collectors", "SansetOwnCertExpiring",
			`min by (kind, name) ((last_over_time(sanset_cert_expiry_timestamp_seconds[1d]) - time()) / 86400)`, "<", 30, "1h", "warning",
			`SANset's own {{ $labels.kind }} certificate {{ $labels.name }} ends in {{ $value | printf "%.0f" }} days`,
			"A certificate SANset itself runs on ends soon (k3s API server or kubelet, cluster CA, upgrade agent, vmauth, SANset's HTTPS or ingress). k3s renews its 12-month certificates only when it restarts: restart k3s one node at a time, or run k3s certificate rotate (docs/expiry.md). SANset never renews it."},
		{"sanset-collectors", "SansetOwnCertExpiryCritical",
			`min by (kind, name) ((last_over_time(sanset_cert_expiry_timestamp_seconds[1d]) - time()) / 86400)`, "<", 7, "1h", "critical",
			`SANset's own {{ $labels.kind }} certificate {{ $labels.name }} ends in {{ $value | printf "%.0f" }} days`,
			"Under a week left. When the k3s API server certificate ends, the cluster and SANset stop. Rotate it now, one node at a time (docs/expiry.md)."},
		{"sanset-collectors", "SansetSourceFieldDrift",
			`count by (source, instance) (last_over_time(sanset_source_field_drift{used="true", change=~"missing|type"}[2h]))`, ">", 0, "0m", "warning",
			`{{ $labels.source }} {{ $labels.instance }}: a field SANset reads is gone or changed type`,
			"The source's answers changed (often after an upgrade); SANset may show zero or nothing for what that field fed. See Setup checks > Source answer changed (docs/drift.md)."},

		// SANset's own metrics database (docs/metrics-storage.md): days left skips a copy whose retention keeps it from filling.
		{"sanset-collectors", "SansetMetricsDiskFilling",
			`min by (copy) (last_over_time(sanset_metrics_storage_days_left[1h]))`, "<", 30, "1h", "warning",
			`Metrics database {{ $labels.copy }}: reaches its free-space floor in {{ $value | printf "%.0f" }} days`,
			"At its 7-day growth this VictoriaMetrics copy reaches -storage.minFreeDiskSpaceBytes within 30 days and then stops taking writes. Shorten retention or add disk (Settings > System)."},
		{"sanset-collectors", "SansetMetricsDiskFull",
			`min by (copy) (last_over_time(sanset_metrics_storage_days_left[1h]))`, "<", 7, "1h", "critical",
			`Metrics database {{ $labels.copy }}: reaches its free-space floor in {{ $value | printf "%.0f" }} days`,
			"Under a week before this VictoriaMetrics copy stops taking writes (vmagent queues them, then drops). Free disk now (Settings > System, docs/metrics-storage.md)."},
		{"sanset-collectors", "SansetMetricsDiskLow",
			`min by (copy) (last_over_time(sanset_metrics_storage_free_floor_ratio[1h]))`, "<", 2, "30m", "warning",
			`Metrics database {{ $labels.copy }}: free disk under twice its floor`,
			"Free space is under 2x -storage.minFreeDiskSpaceBytes. At the floor the copy goes read-only. Something else on the node disk may be growing too (docs/deploy.md)."},

		// Fabric: Cisco MDS ports.
		{"sanset-fabric", "SansetPortCreditLoss",
			`max by (` + port + `) (increase(sanset_mds_port_credit_loss_total[10m]))`, ">", 0, "0m", "critical",
			`{{ $labels.instance }} {{ $labels.port }}: credit loss recovery`,
			"The port ran out of buffer credits for a full second and was reset (Cisco port-monitor credit-loss-reco). Usually a slow-drain device on this link."},
		{"sanset-fabric", "SansetPortTxWait",
			`max by (` + port + `) (rate(sanset_mds_port_txwait_total[15m])) * 2.5e-4`, ">", t.TxWaitBad, "15m", "warning",
			`{{ $labels.instance }} {{ $labels.port }}: TxWait over ` + num(t.TxWaitBad) + `% of the time`,
			"Frames waited for credits (TxWait ticks are 2.5 us). On an F port the attached device is slow to take frames; on an ISL the far switch is congested."},
		{"sanset-fabric", "SansetPortBusy",
			`max by (` + port + `) (avg_over_time(sanset_mds_port_utilization_ratio[15m])) * 100`, ">", t.PortBad, "15m", "warning",
			`{{ $labels.instance }} {{ $labels.port }}: over ` + num(t.PortBad) + `% of line rate`,
			"Sustained high throughput. Hosts on this port queue behind each other."},
		{"sanset-fabric", "SansetPortCRC",
			`max by (` + port + `) (increase(sanset_mds_port_crc_errors_total[15m]))`, ">", 5, "0m", "warning",
			`{{ $labels.instance }} {{ $labels.port }}: CRC errors`,
			"Bad frames arrive on this port: a dirty or failing optic or cable (Cisco port-monitor invalid-crc)."},
		{"sanset-fabric", "SansetOpticRxWeak",
			`max by (` + port + `) (last_over_time(sanset_mds_sfp_rx_power_dbm[2h]) - last_over_time(sanset_mds_sfp_rx_power_warn_low_dbm[2h]))`, "<", 0, "0m", "warning",
			`{{ $labels.instance }} {{ $labels.port }}: optic Rx power below its warning level`,
			"The light arriving on this port is weaker than the optic's own warning level: bits get lost and CRC errors follow. Clean the fibre, then check the far-end optic."},
		{"sanset-fabric", "SansetSwitchHealthFail",
			`max by (instance, fabric, check) (last_over_time(sanset_mds_health_check[1h]))`, ">", 1.5, "0m", "warning",
			`{{ $labels.instance }}: switch health check {{ $labels.check }} failed`,
			"A Cisco MDS health check failed (core file, zone lock, module software, bootflash, CPU, memory or credit loss). The SANset Switch health page says why."},
		{"sanset-fabric", "SansetOpticRxDropping",
			`max by (` + port + `) (quantile_over_time(0.5, sanset_mds_sfp_rx_power_dbm[7d]) - last_over_time(sanset_mds_sfp_rx_power_dbm[2h]))`, ">", config.OpticDropDB, "2h", "warning",
			`{{ $labels.instance }} {{ $labels.port }}: optic Rx power falling`,
			"Rx power is well below its own 7-day normal, still above the warning level: a fibre or optic is starting to fail."},
		{"sanset-fabric", "SansetPortTimeoutDiscards",
			`max by (` + port + `) (increase(sanset_mds_port_timeout_discards_total[15m]))`, ">", 50, "0m", "warning",
			`{{ $labels.instance }} {{ $labels.port }}: frames dropped after waiting too long`,
			"The switch threw frames away because they could not be sent in time: congestion or slow drain (Cisco port-monitor timeout-discards)."},
		{"sanset-fabric", "SansetPortWentDown",
			`max by (` + port + `) (max_over_time(sanset_mds_port_up[1d]) - last_over_time(sanset_mds_port_up[10m]))`, ">", 0, "10m", "warning",
			`{{ $labels.instance }} {{ $labels.port }}: port was up today and is down now`,
			"A link went down. Ports that were never up are left out. Fires for a day after a planned shutdown; silence it in Grafana."},
		{"sanset-fabric", "SansetUCSUplinkDown",
			`max by (instance, fi) (max_over_time(sanset_ucs_fc_uplinks_up[1d]) - last_over_time(sanset_ucs_fc_uplinks_up[10m]))`, ">", 0, "10m", "warning",
			`UCS {{ $labels.instance }} FI {{ $labels.fi }}: fewer FC uplinks up than earlier today`,
			"A fabric interconnect lost an FC uplink, so every blade behind it has less bandwidth to that fabric."},

		// Storage performance.
		{"sanset-storage", "SansetStorageGroupSlow",
			`(max by (array, id) (avg_over_time(sanset_powermax_storage_group_write_response_time[15m])) / on (array, id) max by (array, id) (label_replace(last_over_time(sanset_baseline_write_latency_ms{kind="sg"}[30m]), "array", "$1", "system", "(.*)"))) and on (array, id) max by (array, id) (avg_over_time(sanset_powermax_storage_group_write_response_time[15m])) > ` + num(t.SlowMs),
			">", t.SlowRatio, "15m", "warning",
			`{{ $labels.array }} {{ $labels.id }}: writes slower than normal`,
			"Write response time is over " + num(t.SlowMs) + " ms and " + num(t.SlowRatio) + "x its 4-week normal. Open the storage group in SANset to see the VMs and the cause."},
		{"sanset-storage", "SansetHostIOLimit",
			`max by (array, id) (avg_over_time(sanset_powermax_storage_group_host_io_limit_percent_time_exceeded[15m]))`, ">", t.IOLimitBad, "15m", "warning",
			`{{ $labels.array }} {{ $labels.id }}: held back by its host I/O limit`,
			"The storage group spends this much of its time over its own host I/O limit. Raise the limit or move the workload."},
		{"sanset-storage", "SansetFEPortBusy",
			`max by (array, id) (avg_over_time(sanset_powermax_fe_port_percent_busy[15m]))`, ">", t.FEBusyBad, "15m", "warning",
			`{{ $labels.array }} FE port {{ $labels.id }}: over ` + num(t.FEBusyBad) + `% busy`,
			"An array front-end port is saturated; every host zoned to it is slower."},
		{"sanset-storage", "SansetFEDirectorBusy",
			`max by (array, id) (avg_over_time(sanset_powermax_fe_director_percent_busy[15m]))`, ">", t.DirBusyBad, "15m", "warning",
			`{{ $labels.array }} director {{ $labels.id }}: over ` + num(t.DirBusyBad) + `% busy`,
			"A front-end director is short of CPU; spread hosts across directors."},
		{"sanset-storage", "SansetFEDirectorQueue",
			`max by (array, id) (avg_over_time(sanset_powermax_fe_director_queue_depth_utilization[15m]))`, ">", t.QueueBad, "15m", "warning",
			`{{ $labels.array }} director {{ $labels.id }}: queue over ` + num(t.QueueBad) + `% full`,
			"I/O waits in the director's queue before it is served."},
		{"sanset-storage", "SansetPowerFlexVolumeSlow",
			`(max by (system, volume) (avg_over_time(sanset_powerflex_volume_write_latency_ms[15m])) / on (system, volume) max by (system, volume) (label_replace(last_over_time(sanset_baseline_write_latency_ms{kind="pflex"}[30m]), "volume", "$1", "id", "(.*)"))) and on (system, volume) max by (system, volume) (avg_over_time(sanset_powerflex_volume_write_latency_ms[15m])) > ` + num(t.SlowMs),
			">", t.SlowRatio, "15m", "warning",
			`PowerFlex {{ $labels.system }} {{ $labels.volume }}: writes slower than normal`,
			"Write latency is over " + num(t.SlowMs) + " ms and " + num(t.SlowRatio) + "x its 4-week normal."},
		{"sanset-storage", "SansetOffHourOfWeekNormal",
			`max by (kind, system, id) (last_over_time(sanset_anomaly_score[10m]))`, ">", t.AnomalyZ, "15m", "warning",
			`{{ $labels.kind }} {{ $labels.system }} {{ $labels.id }}: latency off its normal for this hour of the week`,
			"Write latency is more than " + num(t.AnomalyZ) + " spreads above the same hour over the last 5 weeks (and over " + num(t.SlowMs) + " ms). Backup windows and month-end runs are part of the normal. kind: sg, pflex, ontap or vm."},
		{"sanset-storage", "SansetPowerFlexDegraded",
			`max by (system, pool) (last_over_time(sanset_powerflex_pool_degraded_bytes[10m]))`, ">", 0, "10m", "critical",
			`PowerFlex {{ $labels.system }} pool {{ $labels.pool }}: data without a second copy`,
			"Part of the pool has one copy only (an SDS or disk is gone). A rebuild is running or waiting; a second failure now loses data."},

		// Capacity runway (from the Capacity page's trend, every 15 minutes).
		{"sanset-capacity", "SansetPoolFullSoon",
			`min by (platform, array, pool) (last_over_time(sanset_capacity_days_left[30m]))`, "<", 30, "1h", "critical",
			`{{ $labels.array }} {{ $labels.pool }}: full within 30 days`,
			"At its 90-day growth rate the pool fills in under 30 days."},
		{"sanset-capacity", "SansetPoolFilling",
			`min by (platform, array, pool) (last_over_time(sanset_capacity_days_left[30m]))`, "<", 90, "1h", "warning",
			`{{ $labels.array }} {{ $labels.pool }}: full within 90 days`,
			"At its 90-day growth rate the pool fills in under 90 days. Plan reclaim or more capacity (Reclaim page)."},
		{"sanset-capacity", "SansetPoolSurge",
			`max by (platform, array, pool) (last_over_time(sanset_capacity_surge[2h]))`, ">", 0, "0m", "warning",
			`{{ $labels.array }} {{ $labels.pool }}: grew suddenly in the last 3 hours`,
			"The pool grew at least " + num(t.SurgeTB) + " TB (2^40 bytes) or " + num(t.SurgePct) + "% of its size in 3 hours, 4x its usual growth. SANset's Capacity page shows who grew it."},
		{"sanset-capacity", "SansetPVCAlmostFull",
			`max by (instance, namespace, pvc) (last_over_time(sanset_pvc_used_bytes[1h]) / last_over_time(sanset_pvc_capacity_bytes[1h])) * 100`, ">", t.PVCFullPct, "30m", "warning",
			`OpenShift {{ $labels.instance }} {{ $labels.namespace }}/{{ $labels.pvc }}: filesystem over ` + num(t.PVCFullPct) + `% full`,
			"The filesystem inside the claim is nearly full. The array may show plenty of room: grow the claim or clean up in the application."},
		{"sanset-capacity", "SansetPoolAlmostFull",
			`max by (platform, array, pool) (last_over_time(sanset_capacity_used_ratio[30m])) * 100`, ">", 90, "1h", "warning",
			`{{ $labels.array }} {{ $labels.pool }}: over 90% used`,
			"Little headroom left, whatever the growth rate."},

		// Incidents (docs/incidents.md): one alert per open incident, from the api's /metrics.
		// Per-object rules can add "unless on (array) max by (array) (sanset_incident_open)"
		// (or switch, vc and host, ...) so only the incident notifies. With sign-in
		// on, /metrics names no element (it is open): element is empty then.
		{"sanset-incidents", "SansetIncidentCritical",
			`max by (incident, kind, element) (last_over_time(sanset_incident_open{severity="crit"}[10m]))`, ">", 0, "0m", "critical",
			`Incident {{ $labels.incident }} on {{ $labels.kind }}{{ if $labels.element }} {{ $labels.element }}{{ end }}`,
			"SANset grouped problems that started together on this part of the SAN (Incidents page). Open the incident for its signals and blast radius."},
		{"sanset-incidents", "SansetIncident",
			`max by (incident, kind, element) (last_over_time(sanset_incident_open{severity!="crit"}[10m]))`, ">", 0, "10m", "warning",
			`Incident {{ $labels.incident }} on {{ $labels.kind }}{{ if $labels.element }} {{ $labels.element }}{{ end }}`,
			"SANset grouped problems that started together on this part of the SAN (Incidents page)."},
	}
}
