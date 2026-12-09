package grafana

import (
	"fmt"
	"strings"

	"github.com/peleg2312/sanset/internal/config"
)

// The dashboards use a data source variable, so they work with any
// Prometheus-type data source pointing at SANset's vmauth (or the site's own
// VictoriaMetrics). Queries use MetricsQL's topk_max/topk_avg where a plain
// topk would draw a different set of lines at every step.

type panel struct {
	Type        string         `json:"type"`
	Title       string         `json:"title"`
	Description string         `json:"description,omitempty"`
	GridPos     grid           `json:"gridPos"`
	Datasource  map[string]any `json:"datasource,omitempty"`
	Targets     []target       `json:"targets,omitempty"`
	FieldConfig map[string]any `json:"fieldConfig,omitempty"`
	Options     map[string]any `json:"options,omitempty"`
	Transforms  []any          `json:"transformations,omitempty"`
	ID          int            `json:"id"`
	Collapsed   *bool          `json:"collapsed,omitempty"`
	Panels      []any          `json:"panels,omitempty"`
}

type grid struct{ H, W, X, Y int }

func (g grid) MarshalJSON() ([]byte, error) {
	return fmt.Appendf(nil, `{"h":%d,"w":%d,"x":%d,"y":%d}`, g.H, g.W, g.X, g.Y), nil
}

type target struct {
	Expr    string `json:"expr"`
	Legend  string `json:"legendFormat,omitempty"`
	RefID   string `json:"refId"`
	Instant bool   `json:"instant,omitempty"`
	Range   bool   `json:"range,omitempty"`
	Format  string `json:"format,omitempty"`
}

var ds = map[string]any{"type": "prometheus", "uid": "${datasource}"}

// harvestDS is where the NetApp panels read Harvest's lun_* series. A site
// Harvest usually writes to its own database (harvest.external.url), which
// is not SANset's: there the panels need that database, not ${datasource}.
// Where Harvest writes into SANset's VictoriaMetrics, pick the same source.
var harvestDS = map[string]any{"type": "prometheus", "uid": "${harvest}"}

// layout places panels left to right in rows of 24 columns.
type layout struct {
	panels []panel
	x, y   int
	rowH   int
}

func (l *layout) row(title string) {
	l.newline()
	f := false
	l.panels = append(l.panels, panel{Type: "row", Title: title, GridPos: grid{1, 24, 0, l.y}, Collapsed: &f, Panels: []any{}})
	l.y++
}

func (l *layout) newline() {
	if l.x > 0 {
		l.y += l.rowH
		l.x, l.rowH = 0, 0
	}
}

func (l *layout) add(w, h int, p panel) {
	if l.x+w > 24 {
		l.newline()
	}
	p.GridPos = grid{h, w, l.x, l.y}
	p.Datasource = ds
	for i := range p.Targets {
		p.Targets[i].RefID = string(rune('A' + i))
	}
	l.x += w
	l.rowH = max(l.rowH, h)
	l.panels = append(l.panels, p)
}

// addHarvest adds a panel that reads Harvest's own series (harvestDS).
func (l *layout) addHarvest(w, h int, p panel) {
	l.add(w, h, p)
	l.panels[len(l.panels)-1].Datasource = harvestDS
}

func (l *layout) done() []panel {
	for i := range l.panels {
		l.panels[i].ID = i + 1
	}
	return l.panels
}

// field config helpers
func unit(u string, extra ...func(map[string]any)) map[string]any {
	d := map[string]any{"unit": u}
	for _, f := range extra {
		f(d)
	}
	return map[string]any{"defaults": d, "overrides": []any{}}
}

func steps(warn, bad float64) func(map[string]any) {
	return func(d map[string]any) {
		d["thresholds"] = map[string]any{"mode": "absolute", "steps": []any{
			map[string]any{"color": "green", "value": nil},
			map[string]any{"color": "#8a5a00", "value": warn},
			map[string]any{"color": "#cf3f1c", "value": bad},
		}}
		d["custom"] = map[string]any{"thresholdsStyle": map[string]any{"mode": "dashed"}}
	}
}

func lowSteps(bad, warn float64) func(map[string]any) {
	return func(d map[string]any) {
		d["thresholds"] = map[string]any{"mode": "absolute", "steps": []any{
			map[string]any{"color": "#cf3f1c", "value": nil},
			map[string]any{"color": "#8a5a00", "value": bad},
			map[string]any{"color": "green", "value": warn},
		}}
	}
}

func minMax(lo, hi float64) func(map[string]any) {
	return func(d map[string]any) { d["min"], d["max"] = lo, hi }
}

func ts(title, desc, u string, t ...target) panel {
	return panel{Type: "timeseries", Title: title, Description: desc, Targets: t, FieldConfig: unit(u),
		Options: map[string]any{"legend": map[string]any{"displayMode": "table", "placement": "right", "calcs": []string{"max", "mean"}, "sortBy": "Max", "sortDesc": true},
			"tooltip": map[string]any{"mode": "multi", "sort": "desc"}}}
}

func stat(title, desc, u string, t target, fc ...func(map[string]any)) panel {
	return panel{Type: "stat", Title: title, Description: desc, Targets: []target{t}, FieldConfig: unit(u, fc...),
		Options: map[string]any{"colorMode": "background", "graphMode": "none", "reduceOptions": map[string]any{"calcs": []string{"lastNotNull"}}}}
}

func q(expr, legend string) target { return target{Expr: expr, Legend: legend} }

// table joins instant queries that share labels into one row per series.
func table(title, desc string, by []string, cols ...col) panel {
	p := panel{Type: "table", Title: title, Description: desc,
		Options: map[string]any{"showHeader": true, "cellHeight": "sm"}}
	rename := map[string]any{}
	over := []any{}
	for i, c := range cols {
		ref := string(rune('A' + i))
		p.Targets = append(p.Targets, target{Expr: c.Expr, Instant: true, Format: "table"})
		rename["Value #"+ref] = c.Name
		props := []any{map[string]any{"id": "unit", "value": c.Unit}}
		if c.Warn != 0 || c.Bad != 0 {
			props = append(props,
				map[string]any{"id": "custom.cellOptions", "value": map[string]any{"type": "color-text"}},
				map[string]any{"id": "thresholds", "value": map[string]any{"mode": "absolute", "steps": c.thresholds()}})
		}
		over = append(over, map[string]any{"matcher": map[string]any{"id": "byName", "options": c.Name}, "properties": props})
	}
	keep := map[string]any{}
	for _, b := range by {
		keep[b] = false
	}
	p.FieldConfig = map[string]any{"defaults": map[string]any{}, "overrides": over}
	p.Transforms = []any{
		map[string]any{"id": "merge", "options": map[string]any{}},
		map[string]any{"id": "organize", "options": map[string]any{"excludeByName": map[string]any{"Time": true}, "renameByName": rename, "indexByName": keep}},
	}
	if len(cols) > 0 {
		p.Options["sortBy"] = []any{map[string]any{"displayName": cols[0].Name, "desc": !cols[0].Asc}}
	}
	return p
}

type col struct {
	Name, Expr, Unit string
	Warn, Bad        float64 // colour; Bad < Warn means low is bad
	Asc              bool    // sort the table by this column ascending
}

func (c col) thresholds() []any {
	if c.Bad < c.Warn {
		return []any{map[string]any{"color": "#cf3f1c", "value": nil}, map[string]any{"color": "#8a5a00", "value": c.Bad}, map[string]any{"color": "text", "value": c.Warn}}
	}
	return []any{map[string]any{"color": "text", "value": nil}, map[string]any{"color": "#8a5a00", "value": c.Warn}, map[string]any{"color": "#cf3f1c", "value": c.Bad}}
}

type variable struct {
	Name, Label, Query string
	All                bool
}

type dashboard struct {
	File, UID, Title, Desc string
	Vars                   []variable
	Panels                 []panel
}

// usesHarvest reports whether any panel reads Harvest's data source.
func (d dashboard) usesHarvest() bool {
	for _, p := range d.Panels {
		if p.Datasource["uid"] == harvestDS["uid"] {
			return true
		}
	}
	return false
}

func (d dashboard) json() map[string]any {
	vars := []any{map[string]any{
		"name": "datasource", "label": "Data source", "type": "datasource", "query": "prometheus",
		"current": map[string]any{}, "hide": 0, "refresh": 1, "regex": "", "options": []any{}}}
	if d.usesHarvest() {
		vars = append(vars, map[string]any{
			"name": "harvest", "label": "Harvest data source", "type": "datasource", "query": "prometheus",
			"description": "Where your Harvest writes (its own database, or SANset's when Harvest writes there).",
			"current":     map[string]any{}, "hide": 0, "refresh": 1, "regex": "", "options": []any{}})
	}
	for _, v := range d.Vars {
		vars = append(vars, map[string]any{
			"name": v.Name, "label": v.Label, "type": "query", "datasource": ds,
			"query":      v.Query,
			"definition": v.Query, "refresh": 2, "sort": 1, "multi": true, "includeAll": true, "allValue": ".*",
			"current": map[string]any{"selected": true, "text": []string{"All"}, "value": []string{"$__all"}}, "options": []any{}, "hide": 0,
		})
	}
	links := []any{map[string]any{"title": "SANset", "type": "dashboards", "tags": []string{"sanset"}, "asDropdown": true, "includeVars": false, "keepTime": true}}
	return map[string]any{
		"uid": d.UID, "title": d.Title, "description": d.Desc, "tags": []string{"sanset"},
		"editable": true, "graphTooltip": 1, "schemaVersion": 39, "version": 1,
		"time": map[string]any{"from": "now-24h", "to": "now"}, "refresh": "5m", "timezone": "browser",
		"templating": map[string]any{"list": vars}, "annotations": map[string]any{"list": []any{}},
		"links": links, "panels": d.Panels,
	}
}

func sel(pairs ...string) string {
	var b []string
	for i := 0; i+1 < len(pairs); i += 2 {
		b = append(b, pairs[i]+`=~"$`+pairs[i+1]+`"`)
	}
	return "{" + strings.Join(b, ",") + "}"
}

// Dashboards returns the four SANset dashboards.
func Dashboards() []dashboard {
	return []dashboard{collectors(), storage(), fabric(), capacity()}
}

func collectors() dashboard {
	var l layout
	s := sel("source", "source")
	l.add(5, 4, stat("Sources not pulling", "Sources with no successful pull for 3 of their intervals (at least 15 minutes).", "none",
		q(`count(`+StaleRatio+` > 1) or vector(0)`, ""), steps(1, 1)))
	l.add(5, 4, stat("Worst gap coverage", "Lowest share of expected samples stored, newest settled bucket.", "percentunit",
		q(`min(sanset_gap_coverage_ratio)`, ""), lowSteps(0.9, 0.95), minMax(0, 1)))
	l.add(5, 4, stat("Active collector", "1 when a collector pod holds the Lease.", "none",
		q(`max(sanset_collector_leader) or vector(0)`, ""), lowSteps(0.5, 1)))
	l.add(5, 4, stat("Topology objects", "Objects in the newest topology build.", "short",
		q(`sum(max by (kind) (last_over_time(sanset_topology_objects[1h])))`, "")))
	l.add(4, 4, stat("Re-emitted series", "Last known values re-sent every 5 minutes so no series has a hole.", "short",
		q(`max(sanset_reemit_series)`, "")))
	l.newline()
	l.add(24, 9, table("Sources", "One row per source. Red: not pulling or missing samples.", []string{"source", "instance"},
		col{Name: "Last success", Expr: `time() - max by (source, instance) (sanset_source_last_success_timestamp` + s + `)`, Unit: "s", Warn: 600, Bad: 900},
		col{Name: "Lag", Expr: `max by (source, instance) (sanset_pull_lag_seconds` + s + `)`, Unit: "s"},
		col{Name: "Pull time", Expr: `max by (source, instance) (sanset_pull_duration_seconds` + s + `)`, Unit: "s"},
		col{Name: "Objects", Expr: `max by (source, instance) (sanset_pull_objects` + s + `)`, Unit: "short"},
		col{Name: "Calls", Expr: `max by (source, instance) (sanset_pull_calls` + s + `)`, Unit: "short"},
		col{Name: "Failures 1h", Expr: `max by (source, instance) (increase(sanset_pull_failures_total` + s + `[1h]))`, Unit: "short", Warn: 1, Bad: 3},
		col{Name: "Coverage", Expr: `min by (source, instance) (sanset_gap_coverage_ratio` + s + `)`, Unit: "percentunit", Warn: 0.99, Bad: 0.95},
		col{Name: "Gap buckets", Expr: `max by (source, instance) (sanset_gap_buckets` + s + `)`, Unit: "short", Warn: 1, Bad: 3},
	))
	l.row("Pulls")
	l.add(12, 8, ts("Pull time", "Seconds per cycle. The deadline is 60% of the interval.", "s",
		q(`max by (source, instance) (sanset_pull_duration_seconds`+s+`)`, "{{source}} {{instance}}")))
	l.add(12, 8, ts("Lag", "How far the newest stored sample is behind now.", "s",
		q(`max by (source, instance) (sanset_pull_lag_seconds`+s+`)`, "{{source}} {{instance}}")))
	l.add(12, 8, ts("Calls per second to each source", "Load SANset puts on the source.", "reqps",
		q(`max by (source, instance) (rate(sanset_pull_calls_total`+s+`[$__rate_interval]))`, "{{source}} {{instance}}")))
	l.add(12, 8, ts("Bytes read from each source", "", "Bps",
		q(`max by (source, instance) (rate(sanset_pull_bytes_total`+s+`[$__rate_interval]))`, "{{source}} {{instance}}")))
	l.add(12, 8, ts("Failed pulls", "", "short",
		q(`max by (source, instance) (increase(sanset_pull_failures_total`+s+`[$__rate_interval]))`, "{{source}} {{instance}}")))
	l.add(12, 8, ts("Gap coverage", "Share of expected samples stored.", "percentunit",
		q(`min by (source, instance) (sanset_gap_coverage_ratio`+s+`)`, "{{source}} {{instance}}")))
	return dashboard{File: "sanset-collectors.json", UID: "sanset-collectors", Title: "SANset / Collectors",
		Desc:   "Is SANset reading every source, on time, without holes?",
		Vars:   []variable{{"source", "Source", `label_values(sanset_source_last_success_timestamp, source)`, true}},
		Panels: l.done()}
}

func storage() dashboard {
	t := lim()
	var l layout
	a := sel("array", "array")
	l.row("PowerMax storage groups")
	l.add(12, 9, ts("Write response time, top 10", "Storage groups with the slowest writes in the window.", "ms",
		q(`topk_max(10, sanset_powermax_storage_group_write_response_time`+a+`)`, "{{array}} {{id}}")))
	l.add(12, 9, ts("Read response time, top 10", "", "ms",
		q(`topk_max(10, sanset_powermax_storage_group_read_response_time`+a+`)`, "{{array}} {{id}}")))
	l.add(12, 9, ts("Slower than normal, top 10", "Write response time divided by its 4-week normal (baseline every 6 h). 1 = normal.", "x",
		q(`topk_max(10, max by (array, id) (sanset_powermax_storage_group_write_response_time`+a+`) / on (array, id) max by (array, id) (label_replace(last_over_time(sanset_baseline_write_latency_ms{kind="sg"}[30m]), "array", "$1", "system", "(.*)")))`, "{{array}} {{id}}")))
	l.add(12, 9, ts("Host I/O limit exceeded", "% of time each storage group was held at its host I/O limit.", "percent",
		q(`topk_max(10, sanset_powermax_storage_group_host_io_limit_percent_time_exceeded`+a+` > 0)`, "{{array}} {{id}}")))
	l.add(12, 9, ts("Host IOPS, top 10", "", "iops",
		q(`topk_max(10, sanset_powermax_storage_group_host_ios`+a+`)`, "{{array}} {{id}}")))
	l.row("PowerMax front end")
	l.add(8, 8, withSteps(ts("FE port % busy, top 10", "", "percent",
		q(`topk_max(10, sanset_powermax_fe_port_percent_busy`+a+`)`, "{{array}} {{id}}")), t.FEBusyWarn, t.FEBusyBad))
	l.add(8, 8, withSteps(ts("FE director % busy", "", "percent",
		q(`sanset_powermax_fe_director_percent_busy`+a, "{{array}} {{id}}")), t.DirBusyWarn, t.DirBusyBad))
	l.add(8, 8, withSteps(ts("FE director queue depth use", "", "percent",
		q(`sanset_powermax_fe_director_queue_depth_utilization`+a, "{{array}} {{id}}")), t.QueueWarn, t.QueueBad))
	l.add(12, 8, ts("SRP response time", "Storage resource pool, whole array.", "ms",
		q(`sanset_powermax_srp_response_time`+a, "{{array}} {{id}}")))
	l.row("PowerFlex")
	l.add(12, 8, ts("Volume write latency, top 10", "", "ms",
		q(`topk_max(10, sanset_powerflex_volume_write_latency_ms)`, "{{system}} {{volume}}")))
	l.add(12, 8, ts("Volume read latency, top 10", "", "ms",
		q(`topk_max(10, sanset_powerflex_volume_read_latency_ms)`, "{{system}} {{volume}}")))
	l.add(12, 8, ts("Rebuild and rebalance", "Background copy traffic; volumes in the pool slow down while it runs.", "Bps",
		q(`sanset_powerflex_pool_rebuild_bytes_per_second > 0`, "rebuild {{system}} {{pool}}"),
		q(`sanset_powerflex_pool_rebalance_bytes_per_second > 0`, "rebalance {{system}} {{pool}}")))
	l.add(12, 8, ts("Degraded data", "Bytes with one copy only. Anything above zero needs a look.", "bytes",
		q(`sanset_powerflex_pool_degraded_bytes`, "{{system}} {{pool}}")))
	l.add(12, 8, ts("SDS disk write latency, top 10", "", "ms",
		q(`topk_max(10, sanset_powerflex_sds_disk_write_latency_ms)`, "{{system}} {{sds}} {{pool}}")))
	l.add(12, 8, ts("Pool IOPS", "", "iops",
		q(`sum by (system, pool) (sanset_powerflex_pool_read_iops + sanset_powerflex_pool_write_iops)`, "{{system}} {{pool}}")))
	l.row("NetApp (Harvest)")
	l.addHarvest(12, 8, ts("LUN write latency, top 10", "From Harvest's lun_avg_write_latency (microseconds, shown in ms). Reads the Harvest data source.", "ms",
		q(`topk_max(10, (lun_avg_write_latency or lun_average_write_latency) / 1000)`, "{{cluster}} {{svm}} {{volume}} {{lun}}")))
	l.addHarvest(12, 8, ts("LUN read latency, top 10", "", "ms",
		q(`topk_max(10, (lun_avg_read_latency or lun_average_read_latency) / 1000)`, "{{cluster}} {{svm}} {{volume}} {{lun}}")))
	l.row("VMs (Aria)")
	l.add(12, 9, ts("VM write latency, top 15", "Guest-visible disk latency per VM, from Aria.", "ms",
		q(`topk_max(15, sanset_vm_write_latency_ms)`, "{{vm}} ({{vc}})")))
	l.add(12, 9, ts("VM read latency, top 15", "", "ms",
		q(`topk_max(15, sanset_vm_read_latency_ms)`, "{{vm}} ({{vc}})")))
	l.add(12, 8, ts("VM outstanding I/O, top 15", "I/O queued in the guest. High with low latency means the guest is pushing hard.", "short",
		q(`topk_max(15, sanset_vm_outstanding_io)`, "{{vm}} ({{vc}})")))
	l.add(12, 8, ts("VM IOPS, top 15", "", "iops",
		q(`topk_max(15, sanset_vm_read_iops + sanset_vm_write_iops)`, "{{vm}} ({{vc}})")))
	return dashboard{File: "sanset-storage.json", UID: "sanset-storage", Title: "SANset / Storage latency",
		Desc:   "Where latency is: storage groups, array front end, PowerFlex, NetApp and the VMs that feel it.",
		Vars:   []variable{{"array", "PowerMax array", `label_values(sanset_powermax_storage_group_write_response_time, array)`, true}},
		Panels: l.done()}
}

func withSteps(p panel, warn, bad float64) panel {
	steps(warn, bad)(p.FieldConfig["defaults"].(map[string]any))
	return p
}

func fabric() dashboard {
	t := lim()
	var l layout
	s := sel("fabric", "fabric", "instance", "switch")
	l.add(6, 4, stat("Ports down that were up today", "", "none",
		q(`count(max_over_time(sanset_mds_port_up`+s+`[1d]) - last_over_time(sanset_mds_port_up`+s+`[10m]) > 0) or vector(0)`, ""), steps(1, 1)))
	l.add(6, 4, stat("Credit loss, 24 h", "Ports reset after a full second without buffer credits.", "none",
		q(`sum(increase(sanset_mds_port_credit_loss_total`+s+`[1d])) or vector(0)`, ""), steps(1, 1)))
	l.add(6, 4, stat("Ports with CRC errors, 24 h", "", "none",
		q(`count(increase(sanset_mds_port_crc_errors_total`+s+`[1d]) > 0) or vector(0)`, ""), steps(1, 5)))
	l.add(6, 4, stat("Ports over "+num(t.PortWarn)+"%, now", "", "none",
		q(`count(last_over_time(sanset_mds_port_utilization_ratio`+s+`[10m]) * 100 > `+num(t.PortWarn)+`) or vector(0)`, ""), steps(1, 5)))
	l.row("Congestion")
	l.add(12, 9, withSteps(ts("Port utilization, top 15", "Higher of Rx and Tx, % of line rate.", "percent",
		q(`topk_max(15, sanset_mds_port_utilization_ratio`+s+` * 100)`, "{{instance}} {{port}}")), t.PortWarn, t.PortBad))
	l.add(12, 9, withSteps(ts("TxWait, top 15", "% of time frames waited for credits (2.5 us ticks). F port: the device is slow to take frames. ISL: the next switch is congested.", "percent",
		q(`topk_max(15, rate(sanset_mds_port_txwait_total`+s+`[$__rate_interval]) * 2.5e-4)`, "{{instance}} {{port}}")), t.TxWaitWarn, t.TxWaitBad))
	l.add(12, 8, withSteps(ts("RxWait, top 15", "% of time the switch held credits back from the device (NX-OS 8.5+). On a device port: a victim of congestion elsewhere.", "percent",
		q(`topk_max(15, rate(sanset_mds_port_rxwait_total`+s+`[$__rate_interval]) * 2.5e-4)`, "{{instance}} {{port}}")), t.TxWaitWarn, t.TxWaitBad))
	l.add(12, 8, ts("Timeout discards", "Frames dropped after waiting too long.", "short",
		q(`increase(sanset_mds_port_timeout_discards_total`+s+`[$__rate_interval]) > 0`, "{{instance}} {{port}}")))
	l.add(12, 8, ts("Credit loss recoveries", "", "short",
		q(`increase(sanset_mds_port_credit_loss_total`+s+`[$__rate_interval]) > 0`, "{{instance}} {{port}}")))
	l.add(12, 8, ts("Zero Tx credits", "Times a port hit zero transmit credits.", "short",
		q(`topk_max(10, increase(sanset_mds_port_tx_credit_zero_total`+s+`[$__rate_interval]))`, "{{instance}} {{port}}")))
	l.row("Errors and links")
	l.add(12, 8, ts("CRC errors", "Dirty or failing optics and cables.", "short",
		q(`increase(sanset_mds_port_crc_errors_total`+s+`[$__rate_interval]) > 0`, "{{instance}} {{port}}")))
	l.add(12, 8, ts("Optic Rx power, weakest 15", "SFP light arriving, dBm, read hourly. Each optic has its own warning level (often -11 dBm on 32G short wave).", "dBm",
		q(`bottomk_min(15, last_over_time(sanset_mds_sfp_rx_power_dbm`+s+`[2h]))`, "{{instance}} {{port}}")))
	l.add(12, 8, ts("Rx and Tx errors", "", "short",
		q(`increase(sanset_mds_port_rx_errors_total`+s+`[$__rate_interval]) > 0`, "rx {{instance}} {{port}}"),
		q(`increase(sanset_mds_port_tx_errors_total`+s+`[$__rate_interval]) > 0`, "tx {{instance}} {{port}}")))
	l.add(12, 8, ts("Ports up per switch", "", "short",
		q(`sum by (instance) (sanset_mds_port_up`+s+`)`, "{{instance}}")))
	l.add(12, 8, ts("UCS FC uplinks up", "Per fabric interconnect.", "short",
		q(`sanset_ucs_fc_uplinks_up`, "{{instance}} {{fi}}")))
	l.row("Throughput")
	l.add(12, 8, ts("Traffic per switch", "Sum of Rx over all ports.", "Bps",
		q(`sum by (instance) (rate(sanset_mds_port_rx_bytes_total`+s+`[$__rate_interval]))`, "{{instance}}")))
	l.add(12, 8, ts("Fabric logins per switch", "", "short",
		q(`max by (instance) (sanset_mds_logins`+sel("instance", "switch")+`)`, "{{instance}}")))
	return dashboard{File: "sanset-fabric.json", UID: "sanset-fabric", Title: "SANset / Fabric",
		Desc: "Cisco MDS congestion, errors and links. Thresholds follow SANset's Settings defaults.",
		Vars: []variable{
			{"fabric", "Fabric", `label_values(sanset_mds_port_up, fabric)`, true},
			{"switch", "Switch", `label_values(sanset_mds_port_up{fabric=~"$fabric"}, instance)`, true},
		},
		Panels: l.done()}
}

func capacity() dashboard {
	var l layout
	l.add(24, 10, table("Pools by runway", "Days until full at the 90-day growth rate (Capacity page). Pools that are not growing have no runway.", []string{"platform", "array", "pool"},
		col{Name: "Days left", Expr: `min by (platform, array, pool) (last_over_time(sanset_capacity_days_left[30m]))`, Unit: "d", Warn: 90, Bad: 30, Asc: true},
		col{Name: "Used", Expr: `max by (platform, array, pool) (last_over_time(sanset_capacity_used_ratio[30m]))`, Unit: "percentunit", Warn: 0.8, Bad: 0.9},
		col{Name: "Growth per day", Expr: `max by (platform, array, pool) (last_over_time(sanset_capacity_growth_bytes_per_day[30m]))`, Unit: "bytes"},
	))
	l.row("Trends")
	l.add(12, 8, ts("Used, by pool", "", "percentunit",
		q(`topk_max(15, sanset_capacity_used_ratio)`, "{{array}} {{pool}}")))
	l.add(12, 8, ts("Growth per day, top 10", "", "bytes",
		q(`topk_max(10, sanset_capacity_growth_bytes_per_day)`, "{{array}} {{pool}}")))
	l.add(12, 8, ts("PowerMax SRP used", "", "bytes",
		q(`sanset_powermax_srp_used_bytes`, "used {{array}} {{srp}}"),
		q(`sanset_powermax_srp_capacity_bytes`, "capacity {{array}} {{srp}}")))
	l.add(12, 8, ts("PowerMax SRP subscribed", "Thin provisioning: subscribed over usable.", "percentunit",
		q(`sanset_powermax_srp_subscribed_bytes / sanset_powermax_srp_capacity_bytes`, "{{array}} {{srp}}")))
	l.add(12, 8, ts("PowerFlex pools used", "", "percentunit",
		q(`sanset_powerflex_pool_used_bytes / sanset_powerflex_pool_capacity_bytes`, "{{system}} {{pool}}")))
	l.add(12, 8, ts("OpenShift volumes", "Persistent volumes per cluster and backend.", "short",
		q(`sanset_ocp_pvs`, "{{instance}} {{device}}")))
	return dashboard{File: "sanset-capacity.json", UID: "sanset-capacity", Title: "SANset / Capacity",
		Desc: "Pool runway, growth and fill across PowerMax, PowerFlex and NetApp.", Panels: l.done()}
}

func lim() config.Thresholds { return config.DefaultThresholds }
