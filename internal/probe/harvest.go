package probe

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sched"
	"github.com/peleg2312/sanset/internal/sources/ontap"
)

// MetricCoverage is what VictoriaMetrics holds for one Harvest metric SANset reads.
type MetricCoverage struct {
	Name    string   `json:"name"`
	Series  int      `json:"series"`
	Present []string `json:"labels_present,omitempty"`
	Missing []string `json:"labels_missing,omitempty"`
	Doc     string   `json:"doc"`
	Err     string   `json:"error,omitempty"`
	// Found is the alternative name that holds the series when Name has none
	// (older Harvest names); SANset reads it too (internal/api latAlt, naOps).
	Found string `json:"found_as,omitempty"`
}

// HarvestMetric is one metric and the labels SANset's queries group or match by.
type HarvestMetric struct {
	Name   string
	Labels []string
	Doc    string
}

// Harvest's lun_* metrics carry cluster, svm, volume, lun (and node, qtree)
// but never path or serial: the Rest collector exports serial_hex on
// lun_labels only, and the ZAPI collector exports no serial at all.
var (
	lunL = []string{"cluster", "svm", "volume", "lun"}
	volL = []string{"cluster", "svm", "volume"}
	nsL  = []string{"cluster", "svm", "path"}
)

// harvestAlt is the older Harvest name of a metric that SANset also reads
// (internal/api latAlt and naOps): the probe counts a metric present when
// either name has series, and says which one it found.
var harvestAlt = map[string]string{
	"lun_avg_read_latency":  "lun_average_read_latency",
	"lun_avg_write_latency": "lun_average_write_latency",
	"lun_total_ops":         "lun_read_ops",
}

// HarvestMetrics are the Harvest (NetApp ONTAP) metric names the API queries.
var HarvestMetrics = []HarvestMetric{
	{"lun_labels", []string{"cluster", "svm", "volume", "lun", "node", "serial_hex"}, "docs/inactive.md, internal/api/estate.go"},
	{"lun_size", lunL, "internal/api/ontapsize.go"},
	{"lun_serial_labels", []string{"cluster", "svm", "volume", "lun", "serial_number"}, "SANset's sanset_lun_serial.yaml, only needed with Harvest before 26.02 (no serial_hex on lun_labels)"},
	{"fc_lif_labels", []string{"cluster", "svm", "lif", "wwpn", "home_node", "home_port", "state"}, "docs/sources.md (SANset's fc_lif template)"},
	{"lun_size_used", lunL, "internal/api/ontapsize.go"},
	{"lun_avg_read_latency", lunL, "docs/diagnosis.md"},
	{"lun_avg_write_latency", lunL, "docs/diagnosis.md"},
	{"lun_total_ops", lunL, "docs/inactive.md (Harvest 25.11 and later only; before, SANset adds lun_read_ops and lun_write_ops)"},
	{"lun_queue_full", lunL, "docs/diagnosis.md"},
	{"lun_read_ops", lunL, "docs/diagnosis.md (I/O size)"},
	{"lun_write_ops", lunL, "docs/diagnosis.md (I/O size)"},
	{"lun_read_data", lunL, "docs/diagnosis.md (I/O size)"},
	{"lun_write_data", lunL, "docs/diagnosis.md (I/O size)"},
	{"volume_labels", []string{"cluster", "svm", "volume", "aggr", "node", "type", "autosize_mode", "snapshot_policy"}, "docs/inactive.md, internal/api/ontapsize.go"},
	{"volume_size", volL, "internal/api/ontapsize.go"},
	{"volume_size_used", volL, "internal/api/ontapsize.go"},
	{"volume_total_ops", volL, "docs/heatmap.md"},
	{"volume_write_latency", volL, "docs/heatmap.md"},
	{"volume_snapshot_count", volL, "docs/replication.md (delete check)"},
	{"aggr_labels", []string{"cluster", "aggr", "node"}, "capacity"},
	{"aggr_space_used", []string{"cluster", "aggr", "node"}, "docs/capacity.md"},
	{"aggr_space_total", []string{"cluster", "aggr", "node"}, "docs/capacity.md"},
	{"namespace_labels", []string{"cluster", "svm", "path", "volume", "subsystem"}, "docs/openshift.md"},
	{"namespace_avg_read_latency", nsL, "docs/openshift.md"},
	{"namespace_avg_write_latency", nsL, "docs/openshift.md"},
	{"namespace_read_ops", nsL, "docs/openshift.md"}, // Harvest has no namespace_total_ops
	{"namespace_write_ops", nsL, "docs/openshift.md"},
	{"namespace_size", nsL, "docs/openshift.md"},
	{"namespace_size_used", nsL, "docs/openshift.md"},
	{"qos_detail_volume_resource_latency", []string{"cluster", "svm", "volume", "resource"}, "docs/diagnosis.md"},
	{"qos_detail_resource_latency", []string{"cluster", "svm", "volume", "resource"}, "docs/diagnosis.md"},
	{"fcp_util_percent", []string{"cluster", "node", "port"}, "docs/diagnosis.md"},
	{"headroom_aggr_current_utilization", []string{"cluster", "aggr"}, "docs/diagnosis.md"},
	{"headroom_aggr_optimal_point_utilization", []string{"cluster", "aggr"}, "docs/diagnosis.md"},
	{"headroom_cpu_current_utilization", []string{"cluster", "node"}, "docs/diagnosis.md"},
	{"snapmirror_labels", []string{"cluster", "relationship_id", "healthy", "source_cluster", "source_volume", "destination_volume"}, "docs/replication.md"},
	{"snapmirror_lag_time", []string{"cluster", "relationship_id"}, "docs/replication.md"},
	// Inside the ONTAP node (internal/api/diagnose_ontap_deep.go); Harvest default templates.
	{"node_cpu_busy", []string{"cluster", "node"}, "docs/diagnosis.md (inside the node)"},
	{"node_cpu_domain_busy", []string{"cluster", "node", "metric"}, "docs/diagnosis.md (inside the node)"},
	{"wafl_cp_count", []string{"cluster", "node", "metric"}, "docs/diagnosis.md (inside the node)"},
	{"wafl_total_cp_util", []string{"cluster", "node"}, "docs/diagnosis.md (inside the node)"},
	{"wafl_cp_phase_times", []string{"cluster", "node", "metric"}, "docs/diagnosis.md (inside the node)"},
	{"aggr_disk_busy", []string{"cluster", "aggr"}, "docs/diagnosis.md (inside the node)"},
	{"aggr_disk_max_busy", []string{"cluster", "aggr"}, "docs/diagnosis.md (inside the node)"},
	{"fcp_invalid_crc", []string{"cluster", "node", "port"}, "docs/diagnosis.md (inside the node)"},
	{"fcp_link_failure", []string{"cluster", "node", "port"}, "docs/diagnosis.md (inside the node)"},
}

// HarvestURL picks where to read: flag, then Harvest's own database (metrics.harvest.url), then api.vmauth_url, then
// collector.vmauth_url, then the external metrics read_url.
func HarvestURL(cfg *config.Config, flag string) (string, config.MetricsRead) {
	switch {
	case flag != "":
		return flag, cfg.API.Metrics
	case cfg.Metrics.Harvest.URL != "":
		return cfg.Metrics.Harvest.URL, cfg.Metrics.Harvest.Read(cfg.API.Settings.SecretsDir)
	case cfg.API.VMAuthURL != "":
		return cfg.API.VMAuthURL, cfg.API.Metrics
	case cfg.Collector.VMAuthURL != "":
		return cfg.Collector.VMAuthURL, cfg.Collector.Metrics
	case cfg.API.MetricsDB.ReadURL != "":
		return cfg.API.MetricsDB.ReadURL, cfg.API.Metrics
	}
	return "", config.MetricsRead{}
}

// harvestHeaderTimeout is how long one query may wait for its answer (zero:
// httpx's default). A variable so a test can shorten it.
var harvestHeaderTimeout time.Duration

// ProbeHarvest asks VictoriaMetrics, read-only (GET), how many series each
// Harvest metric has and which label names they carry. samples > 0 also
// reads that many series per metric so a capture shows label values.
func ProbeHarvest(ctx context.Context, base string, mr config.MetricsRead, samples int, now time.Time) *Report {
	opt := httpx.Options{
		BaseURL: strings.TrimRight(base, "/"), CAFile: mr.CAFile, InsecureSkipVerify: mr.InsecureSkipVerify,
		Budget: sched.NewBudget(2, 10), Retries: 1,
		// A server that does not answer in time is not asked again: one wait
		// tells the story (a dead VictoriaMetrics took the whole 5 minutes).
		NoTimeoutRetry: true, ResponseHeaderTimeout: harvestHeaderTimeout,
	}
	switch {
	case mr.BearerTokenFile != "":
		opt.Auth = func(r *http.Request) {
			tok, _ := os.ReadFile(mr.BearerTokenFile)
			r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
		}
	case mr.Username != "" || mr.PasswordFile != "":
		opt.Auth = func(r *http.Request) {
			pw, _ := os.ReadFile(mr.PasswordFile)
			r.SetBasicAuth(mr.Username, strings.TrimRight(string(pw), "\r\n"))
		}
	}
	h, err := httpx.New(opt)
	rec := NewRecorder("harvest", "victoriametrics", 5*time.Minute, func() (int64, int64) {
		if h == nil {
			return 0, 0
		}
		s := h.Stats()
		return s.Calls, s.Bytes
	})
	if err != nil {
		return rec.Finish(err)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	start := strconv.FormatInt(now.Add(-2*time.Hour).Unix(), 10)

	cov := make([]MetricCoverage, len(HarvestMetrics))
	var firstErr error
	down := false // the server does not answer at all: the other steps would only wait too
	_ = rec.Step(fmt.Sprintf("series counts (%d metrics)", len(HarvestMetrics)), func() (int, error) {
		total := 0
		for i, m := range HarvestMetrics {
			cov[i] = MetricCoverage{Name: m.Name, Doc: m.Doc}
			var out struct {
				Status string `json:"status"`
				Error  string `json:"error"`
				Data   struct {
					Result []struct {
						Value []any `json:"value"`
					} `json:"result"`
				} `json:"data"`
			}
			for _, name := range []string{m.Name, harvestAlt[m.Name]} {
				if name == "" {
					continue
				}
				if name != m.Name && cov[i].Series > 0 {
					break
				}
				q := url.Values{"query": {"count(last_over_time(" + name + "[2h]))"}, "time": {strconv.FormatInt(now.Unix(), 10)}}
				if err := h.GetJSON(ctx, "/api/v1/query?"+q.Encode(), &out); err != nil {
					cov[i].Err = err.Error()
					if firstErr == nil {
						firstErr = err
					}
					var se *httpx.StatusError
					if !errors.As(err, &se) { // refused, unreachable, timed out, bad TLS: no answer
						down = true
						return total, firstErr
					}
					break
				}
				if out.Status != "success" {
					cov[i].Err = out.Error
					break
				}
				if len(out.Data.Result) > 0 && len(out.Data.Result[0].Value) == 2 {
					s, _ := out.Data.Result[0].Value[1].(string)
					f, _ := strconv.ParseFloat(s, 64)
					if int(f) > 0 {
						cov[i].Series = int(f)
						total += int(f)
						if name != m.Name {
							cov[i].Found = name
						}
					}
				}
			}
		}
		return total, firstErr
	})
	if down {
		rec.R.Note("not asked", "label names, per-cluster checks, flags and the ONTAP inventory read: VictoriaMetrics did not answer the first query")
		return rec.Finish(fmt.Errorf("VictoriaMetrics at %s does not answer: %w", base, firstErr))
	}
	_ = rec.Step("label names", func() (int, error) {
		n := 0
		for i, m := range HarvestMetrics {
			if cov[i].Series == 0 {
				cov[i].Missing = append([]string(nil), m.Labels...)
				continue
			}
			var out struct {
				Data []string `json:"data"`
			}
			name := m.Name
			if cov[i].Found != "" {
				name = cov[i].Found
			}
			q := url.Values{"match[]": {name}, "start": {start}}
			if err := h.GetJSON(ctx, "/api/v1/labels?"+q.Encode(), &out); err != nil {
				cov[i].Err = err.Error()
				continue
			}
			have := set(out.Data...)
			for _, l := range m.Labels {
				if have[l] {
					cov[i].Present = append(cov[i].Present, l)
				} else {
					cov[i].Missing = append(cov[i].Missing, l)
				}
			}
			n++
		}
		return n, nil
	})
	if samples > 0 {
		_ = rec.Step(fmt.Sprintf("sample series (%d per metric, for the capture)", samples), func() (int, error) {
			n := 0
			for i, m := range HarvestMetrics {
				if cov[i].Series == 0 {
					continue
				}
				name := m.Name
				if cov[i].Found != "" {
					name = cov[i].Found
				}
				q := url.Values{"match[]": {name}, "start": {start}, "limit": {strconv.Itoa(samples)}}
				if err := h.GetJSON(ctx, "/api/v1/series?"+q.Encode(), nil); err == nil {
					n++
				}
			}
			return n, nil
		})
	}
	_ = rec.Step("per-cluster checks", func() (int, error) {
		q := func(expr string) (map[string]int, error) { return groupCount(ctx, h, expr, "cluster", now) }
		per := map[string]map[string]int{}
		var err error
		for _, m := range clusterMetrics {
			sel := m
			switch m {
			case "lun_labels_serial":
				sel = `(lun_labels{serial_hex!=""} or lun_labels{serial!=""} or lun_labels{serial_number!=""} or lun_serial_labels{serial_number!=""})`
			case "qos_detail_volume_resource_latency":
				// Harvest names it qos_detail_resource_latency (object qos_detail).
				sel = `{__name__=~"qos_detail_resource_latency|qos_detail_volume_resource_latency"}`
			}
			if per[m], err = q("count by (cluster) (last_over_time(" + sel + "[2h]))"); err != nil {
				return 0, err
			}
		}
		for _, c := range HarvestClusterChecks(per) {
			rec.R.Check(c.Level, c.Name, c.Detail)
		}
		if len(per["volume_labels"])+len(per["lun_labels"]) == 0 {
			// Harvest's Prometheus exporter global_prefix (netapp_lun_labels):
			// SANset reads Harvest's own metric names only.
			pre, _ := groupCount(ctx, h, `count by (__name__) (last_over_time({__name__=~".+_(lun|volume)_labels"}[2h]))`, "__name__", now)
			if c, ok := PrefixCheck(pre); ok {
				rec.R.Check(c.Level, c.Name, c.Detail)
			}
		}
		// Which labels lun_labels has on this site (serial_hex, serial,
		// serial_number, lun or only path): the NetApp LUN to NAA mapping
		// needs one of the serial labels.
		var ser struct {
			Data []map[string]string `json:"data"`
		}
		sq := url.Values{"match[]": {"lun_labels"}, "start": {strconv.FormatInt(now.Add(-2*time.Hour).Unix(), 10)}, "limit": {"1"}}
		if h.GetJSON(ctx, "/api/v1/series?"+sq.Encode(), &ser) == nil && len(ser.Data) > 0 {
			ks := make([]string, 0, len(ser.Data[0]))
			for k := range ser.Data[0] {
				ks = append(ks, k)
			}
			sort.Strings(ks)
			rec.R.Check(Info, "lun_labels label names", strings.Join(ks, " "))
		}
		if len(ser.Data) > 0 {
			if c, ok := LUNNameCheck(ser.Data[0]); ok {
				rec.R.Check(c.Level, c.Name, c.Detail)
			}
		}
		// Two Harvest pollers for one cluster: each LUN exported twice.
		dup, _ := groupCount(ctx, h, `count by (cluster) (count by (cluster, svm, vserver, volume, qtree, lun, path) (last_over_time(lun_labels[2h])) > 1)`, "cluster", now)
		dc := DuplicateLUNCheck(dup)
		rec.R.Check(dc.Level, dc.Name, dc.Detail)
		// How the perf template (RestPerf/ZapiPerf lun) names a LUN: it may differ from lun_labels.
		var perf struct {
			Data []map[string]string `json:"data"`
		}
		pq := url.Values{"match[]": {"lun_read_ops"}, "start": {strconv.FormatInt(now.Add(-2*time.Hour).Unix(), 10)}, "limit": {"1"}}
		if h.GetJSON(ctx, "/api/v1/series?"+pq.Encode(), &perf) == nil && len(perf.Data) > 0 {
			if c, ok := LUNNameCheck(perf.Data[0]); ok {
				c.Name = "NetApp LUN names (lun_read_ops)"
				rec.R.Check(c.Level, c.Name, c.Detail)
			}
		}
		vers, _ := groupCount(ctx, h, `count by (version) (last_over_time({__name__=~"poller_status|metadata_component_status|metadata_exporter_count",version!=""}[2h]))`, "version", now)
		rec.R.Check(Info, "harvest version", harvestVersion(vers))
		ontap, _ := groupCount(ctx, h, `count by (cluster, version) (last_over_time(node_labels{version!=""}[2h]))`, "version", now)
		if len(ontap) > 0 {
			rec.R.Check(Info, "ONTAP versions (node_labels)", strings.Join(sortedKeys(ontap), "; "))
		}
		return len(per["volume_labels"]), nil
	})
	_ = rec.Step("VictoriaMetrics flags", func() (int, error) {
		var raw []byte
		err := h.GetJSON(ctx, "/flags", &raw)
		if err != nil {
			rec.R.Check(Warn, "victoriametrics flags", "GET /flags failed ("+err.Error()+"): run again with -vm pointing at VictoriaMetrics itself, not vmauth")
			return 0, nil
		}
		for _, c := range VMFlagChecks(ParseVMFlags(string(raw))) {
			rec.R.Check(c.Level, c.Name, c.Detail)
		}
		return 1, nil
	})
	// The collector's own inventory read (the same 8 queries it runs hourly):
	// what it leaves out, as plain lines.
	_ = rec.Step("ONTAP inventory read (as the collector)", func() (int, error) {
		vc, err := metrics.NewVMClient(base, mr)
		if err != nil {
			return 0, nil
		}
		inv, err := ontap.FromHarvest(ctx, vc, now)
		if err != nil {
			rec.R.Check(Warn, "ONTAP inventory read", err.Error())
			return 0, nil
		}
		for _, c := range ONTAPReadChecks(inv) {
			rec.R.Check(c.Level, c.Name, c.Detail)
		}
		return len(inv.LUNs), nil
	})
	rec.R.Harvest = cov
	found := 0
	for _, c := range cov {
		if c.Series > 0 {
			found++
		}
	}
	rec.R.Objects = found
	rec.R.Note("metrics with series", fmt.Sprintf("%d of %d", found, len(cov)))
	return rec.Finish(firstErr)
}

// clusterMetrics are counted per cluster. lun_labels_serial is lun_labels
// with a serial_hex.
var clusterMetrics = []string{"volume_labels", "lun_labels", "lun_labels_serial",
	"qos_detail_volume_resource_latency", "fcp_util_percent", "headroom_aggr_current_utilization"}

// groupCount runs an instant query and returns label value -> value.
func groupCount(ctx context.Context, h *httpx.Client, expr, label string, now time.Time) (map[string]int, error) {
	var out struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
				Value  []any             `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	q := url.Values{"query": {expr}, "time": {strconv.FormatInt(now.Unix(), 10)}}
	if err := h.GetJSON(ctx, "/api/v1/query?"+q.Encode(), &out); err != nil {
		return nil, err
	}
	if out.Status != "success" {
		return nil, fmt.Errorf("%s", out.Error)
	}
	m := map[string]int{}
	for _, r := range out.Data.Result {
		k := r.Metric[label]
		if c := r.Metric["cluster"]; label != "cluster" && c != "" {
			k = c + " " + k
		}
		if len(r.Value) == 2 {
			s, _ := r.Value[1].(string)
			f, _ := strconv.ParseFloat(s, 64)
			m[k] += int(f)
		}
	}
	return m, nil
}

// HarvestClusterChecks turns per-metric, per-cluster series counts into site
// checks: clusters whose LUNs have no serial_hex (no NetApp LUN to ESXi
// device mapping), and clusters without the latency breakdown, FC port
// utilization or headroom metrics.
func HarvestClusterChecks(per map[string]map[string]int) []Check {
	all := map[string]bool{}
	for _, m := range []string{"volume_labels", "lun_labels"} {
		for c := range per[m] {
			all[c] = true
		}
	}
	if len(all) == 0 {
		return []Check{{"ONTAP clusters", Warn, "no cluster in volume_labels or lun_labels: is Harvest writing to this VictoriaMetrics?"}}
	}
	out := []Check{{"ONTAP clusters", Info, fmt.Sprintf("%d: %s", len(all), strings.Join(sortedKeys(all), " "))}}
	var noSerial []string
	for _, c := range sortedKeys(per["lun_labels"]) {
		if per["lun_labels_serial"][c] == 0 {
			noSerial = append(noSerial, c)
		}
	}
	if len(noSerial) > 0 {
		out = append(out, Check{"ONTAP clusters with no serial_hex on lun_labels", Warn,
			strings.Join(noSerial, " ") + ": their LUNs cannot be mapped to ESXi devices (no serial_hex, serial or serial_number label on lun_labels). Harvest's own lun templates export serial_hex only from Harvest 26.02 (Rest collector, ONTAP 9.12.1+); every older Harvest, and ZAPI always, exports no LUN serial: upgrade Harvest or add SANset's sanset_lun_serial.yaml (docs/vendor/harvest.md); see \"harvest version\" and \"lun_labels label names\""})
	} else if len(per["lun_labels"]) > 0 {
		out = append(out, Check{"ONTAP clusters with no serial_hex on lun_labels", OK, "none"})
	}
	for _, m := range []struct{ metric, what string }{
		{"qos_detail_volume_resource_latency", "latency breakdown (Harvest 25.02 and later ship no workload_detail_volume template: add SANset's, docs/diagnosis.md)"},
		{"fcp_util_percent", "FC port utilization (Harvest fcp template)"},
		{"headroom_aggr_current_utilization", "headroom (Harvest headroom template)"},
	} {
		var miss []string
		for _, c := range sortedKeys(all) {
			if per[m.metric][c] == 0 {
				miss = append(miss, c)
			}
		}
		if len(miss) > 0 {
			out = append(out, Check{m.metric, Warn, "missing on " + strings.Join(miss, " ") + ": no " + m.what})
		} else {
			out = append(out, Check{m.metric, OK, fmt.Sprintf("on all %d clusters", len(all))})
		}
	}
	return out
}

// PrefixCheck: Harvest's metrics are there, but under a prefix (the
// Prometheus exporter's global_prefix, e.g. netapp_lun_labels), so SANset
// finds none of them. names: metric name -> series.
func PrefixCheck(names map[string]int) (Check, bool) {
	var pre []string
	seen := map[string]bool{}
	for n := range names {
		for _, base := range []string{"lun_labels", "volume_labels"} {
			if p, ok := strings.CutSuffix(n, base); ok && p != "" && !seen[p] {
				seen[p] = true
				pre = append(pre, p)
			}
		}
	}
	if len(pre) == 0 {
		return Check{}, false
	}
	sort.Strings(pre)
	return Check{"Harvest metric prefix", Warn, "Harvest writes its metrics with a prefix (" + strings.Join(pre, " ") +
		"): SANset reads lun_labels, volume_size... without one. Remove global_prefix from Harvest's Prometheus exporter."}, true
}

func harvestVersion(v map[string]int) string {
	if len(v) == 0 {
		return "no version label found: read it on the Harvest host (bin/harvest version)"
	}
	return strings.Join(sortedKeys(v), " ")
}

// LUNNameCheck says how this site's lun_labels name a LUN, from one sample
// series: lun holding the full path, or no lun label (path only). SANset
// reads both (the name is the last part of the path); the line says so.
func LUNNameCheck(l map[string]string) (Check, bool) {
	switch {
	case l["svm"] == "" && l["vserver"] != "":
		// Only the inventory and sizes read vserver; latency, IOPS, neighbours
		// and alerts select svm and stay empty.
		return Check{"NetApp LUN names", Warn, "SVM label is vserver, not svm (a site template without Harvest's '^vserver => svm' rename): SANset lists these LUNs but their latency, IOPS and neighbour pages stay empty. Add the rename to the template"}, true
	case strings.Contains(l["lun"], "/"):
		return Check{"NetApp LUN names", Info, "lun label holds the full path (" + l["lun"] + "): SANset takes volume, qtree and name from it"}, true
	case l["lun"] == "" && l["path"] != "":
		return Check{"NetApp LUN names", Info, "no lun label, only path (" + l["path"] + "): SANset takes volume, qtree and name from the path"}, true
	case l["lun"] == "" && l["path"] == "":
		return Check{"NetApp LUN names", Warn, "lun_labels has neither lun nor path: SANset cannot name these LUNs"}, true
	}
	return Check{}, false
}

// ONTAPReadChecks are the plain lines of one inventory read: counts, and
// what it left out. Pure, for tests.
func ONTAPReadChecks(inv *ontap.Inventory) []Check {
	sized := 0
	for _, l := range inv.LUNs {
		if l.SizeBytes > 0 {
			sized++
		}
	}
	out := []Check{{"ONTAP inventory read", Info, fmt.Sprintf("%d LUNs (%d with a size), %d volumes, %d FC LIFs on %d clusters",
		len(inv.LUNs), sized, len(inv.Volumes), len(inv.LIFs), len(inv.Clusters()))}}
	if len(inv.LUNs) > 0 && sized < len(inv.LUNs) {
		out = append(out, Check{"NetApp LUNs without a size", Warn, fmt.Sprintf("%d of %d LUNs: lun_size not found for them (labels differ between lun_labels and lun_size?)", len(inv.LUNs)-sized, len(inv.LUNs))})
	}
	for _, line := range inv.Read.Lines() {
		out = append(out, Check{"ONTAP inventory read", Warn, line})
	}
	if l := inv.Read.LIFs; l != "" { // NetApp front-end ports: where from, or why none
		st := Info
		if strings.HasPrefix(l, "0 ") {
			st = Warn
		}
		out = append(out, Check{"NetApp FC LIFs (front-end ports)", st, l})
	}
	if n := len(inv.Namespaces); n > 0 { // NVMe/FC and NVMe/TCP: linked to the ESXi eui.* devices by the topology build
		out = append(out, Check{"NetApp NVMe namespaces", Info, fmt.Sprintf("%d from namespace_labels (uuid%s); the topology links each to an ESXi eui.* device, trying the UUID as hex, byte-swapped and reversed, and any NGUID label", n, map[bool]string{true: ", node and NSID", false: ""}[inv.Namespaces[0].Node != ""])})
	}
	if g := inv.Read.GoneLine(); g != "" {
		out = append(out, Check{"ONTAP inventory read", Info, g})
	}
	return out
}

// DuplicateLUNCheck: clusters where one LUN has more than one lun_labels
// series (two Harvest pollers for one cluster, or one exporter scraped
// twice). SANset reads each LUN once (max per LUN before any sum); the line
// says so, and that Harvest polls the cluster twice. dup: cluster -> LUNs.
func DuplicateLUNCheck(dup map[string]int) Check {
	const name = "NetApp LUNs exported twice"
	if len(dup) == 0 {
		return Check{name, OK, "none"}
	}
	var parts []string
	for _, c := range sortedKeys(dup) {
		parts = append(parts, fmt.Sprintf("%s (%d LUNs)", c, dup[c]))
	}
	return Check{name, Warn, strings.Join(parts, ", ") + ": two Harvest pollers (or two scrapes) for one cluster. SANset counts each LUN once; " +
		"stop the extra poller to halve the load on the cluster and on VictoriaMetrics"}
}
