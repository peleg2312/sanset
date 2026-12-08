package probe

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/sched"
)

// MetricCoverage is what VictoriaMetrics holds for one Harvest metric SANset reads.
type MetricCoverage struct {
	Name    string   `json:"name"`
	Series  int      `json:"series"`
	Present []string `json:"labels_present,omitempty"`
	Missing []string `json:"labels_missing,omitempty"`
	Doc     string   `json:"doc"`
	Err     string   `json:"error,omitempty"`
}

// HarvestMetric is one metric and the labels SANset's queries group or match by.
type HarvestMetric struct {
	Name   string
	Labels []string
	Doc    string
}

var (
	lunL = []string{"cluster", "svm", "volume", "lun", "path"}
	volL = []string{"cluster", "svm", "volume"}
	nsL  = []string{"cluster", "svm", "path"}
)

// HarvestMetrics are the Harvest (NetApp ONTAP) metric names the API queries.
var HarvestMetrics = []HarvestMetric{
	{"lun_labels", []string{"cluster", "svm", "volume", "lun", "path", "node", "serial", "serial_hex"}, "docs/inactive.md, internal/api/estate.go"},
	{"lun_size", lunL, "internal/api/ontapsize.go"},
	{"fc_lif_labels", []string{"cluster", "svm", "lif", "wwpn", "home_node", "home_port", "state"}, "docs/sources.md (SANset's fc_lif template)"},
	{"lun_size_used", lunL, "internal/api/ontapsize.go"},
	{"lun_avg_read_latency", lunL, "docs/diagnosis.md"},
	{"lun_avg_write_latency", lunL, "docs/diagnosis.md"},
	{"lun_total_ops", lunL, "docs/inactive.md"},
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
	{"namespace_total_ops", nsL, "docs/openshift.md"},
	{"namespace_size", nsL, "docs/openshift.md"},
	{"namespace_size_used", nsL, "docs/openshift.md"},
	{"qos_detail_volume_resource_latency", []string{"cluster", "svm", "volume", "resource"}, "docs/diagnosis.md"},
	{"qos_detail_resource_latency", []string{"cluster", "svm", "volume", "resource"}, "docs/diagnosis.md"},
	{"fcp_util_percent", []string{"cluster", "node", "port"}, "docs/diagnosis.md"},
	{"headroom_aggr_current_utilization", []string{"cluster", "aggr"}, "docs/diagnosis.md"},
	{"headroom_aggr_optimal_point_utilization", []string{"cluster", "aggr"}, "docs/diagnosis.md"},
	{"headroom_cpu_current_utilization", []string{"cluster", "node"}, "docs/diagnosis.md"},
	{"snapmirror_labels", []string{"cluster", "relationship_id", "healthy", "source_volume", "destination_volume"}, "docs/replication.md"},
	{"snapmirror_lag_time", []string{"cluster", "relationship_id"}, "docs/replication.md"},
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

// ProbeHarvest asks VictoriaMetrics, read-only (GET), how many series each
// Harvest metric has and which label names they carry. samples > 0 also
// reads that many series per metric so a capture shows label values.
func ProbeHarvest(ctx context.Context, base string, mr config.MetricsRead, samples int, now time.Time) *Report {
	opt := httpx.Options{
		BaseURL: strings.TrimRight(base, "/"), CAFile: mr.CAFile, InsecureSkipVerify: mr.InsecureSkipVerify,
		Budget: sched.NewBudget(2, 10), Retries: 1,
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
			q := url.Values{"query": {"count(last_over_time(" + m.Name + "[2h]))"}, "time": {strconv.FormatInt(now.Unix(), 10)}}
			if err := h.GetJSON(ctx, "/api/v1/query?"+q.Encode(), &out); err != nil {
				cov[i].Err = err.Error()
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if out.Status != "success" {
				cov[i].Err = out.Error
				continue
			}
			if len(out.Data.Result) > 0 && len(out.Data.Result[0].Value) == 2 {
				s, _ := out.Data.Result[0].Value[1].(string)
				f, _ := strconv.ParseFloat(s, 64)
				cov[i].Series = int(f)
				total += int(f)
			}
		}
		return total, firstErr
	})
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
			q := url.Values{"match[]": {m.Name}, "start": {start}}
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
				q := url.Values{"match[]": {m.Name}, "start": {start}, "limit": {strconv.Itoa(samples)}}
				if err := h.GetJSON(ctx, "/api/v1/series?"+q.Encode(), nil); err == nil {
					n++
				}
			}
			return n, nil
		})
	}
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
