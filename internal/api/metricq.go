package api

// Ad-hoc metric queries for Ask ("write latency of SG_X last 7 days") and
// for alert drafts. A model may draft the MetricsQL, so every query is
// checked against a whitelist first: only the metric names and labels in
// metricCatalogue, only the functions in queryFuncs. It then runs through
// the same read path as every page (vmauth, read-only), with limits: at
// most 30 days, at most metricMaxSeries series, about 300 points per series,
// two such queries at a time. Every number shown comes from the query.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strings"
	"time"
)

// MetricInfo is one metric a drafted query may use.
type MetricInfo struct {
	Name    string
	Unit    string // ms, us, iops, MB/s, %, ratio, bytes, days, dBm, count, seconds, ...
	Labels  []string
	Help    string
	Counter bool // a running total: read it with rate() or increase()
}

var (
	vmLabels    = []string{"vc", "vm", "instance"}
	sgLabels    = []string{"array", "id", "instance"}
	pfVolLabels = []string{"system", "volume", "instance"}
	portLabels  = []string{"instance", "fabric", "port"}
	poolLabels  = []string{"platform", "array", "pool"}
	srcLabels   = []string{"source", "instance"}
	lunLabels   = []string{"cluster", "svm", "volume", "lun", "node", "datacenter", "vserver", "qtree", "path"}
	volLabels   = []string{"cluster", "svm", "volume", "node", "datacenter", "vserver"}
)

// metricCatalogue is every series a drafted query may read: SANset's own
// (Aria, Unisphere, PowerFlex, MDS, capacity, collectors) and the Harvest
// series SANset already reads. The model is given this list as its ground.
var metricCatalogue = []MetricInfo{
	{"sanset_vm_write_latency_ms", "ms", vmLabels, "VM write latency (Aria, 5-minute average)", false},
	{"sanset_vm_read_latency_ms", "ms", vmLabels, "VM read latency (Aria)", false},
	{"sanset_vm_write_latency_peak_ms", "ms", vmLabels, "VM write latency peak, 20 s (Aria)", false},
	{"sanset_vm_write_iops", "iops", vmLabels, "VM write IOPS (Aria)", false},
	{"sanset_vm_read_iops", "iops", vmLabels, "VM read IOPS (Aria)", false},
	{"sanset_powermax_storage_group_write_response_time", "ms", sgLabels, "PowerMax storage group write response time; id is the storage group", false},
	{"sanset_powermax_storage_group_read_response_time", "ms", sgLabels, "PowerMax storage group read response time", false},
	{"sanset_powermax_storage_group_host_ios", "iops", sgLabels, "PowerMax storage group host IOs per second", false},
	{"sanset_powermax_storage_group_host_mbs", "MB/s", sgLabels, "PowerMax storage group host MB per second", false},
	{"sanset_powermax_storage_group_host_io_limit_percent_time_exceeded", "%", sgLabels, "Time the storage group was over its host I/O limit", false},
	{"sanset_powermax_fe_port_percent_busy", "%", sgLabels, "PowerMax front-end port busy; id is the port", false},
	{"sanset_powermax_fe_director_percent_busy", "%", sgLabels, "PowerMax front-end director busy; id is the director", false},
	{"sanset_powermax_fe_director_queue_depth_utilization", "%", sgLabels, "PowerMax front-end director queue use", false},
	{"sanset_powerflex_volume_write_latency_ms", "ms", pfVolLabels, "PowerFlex volume write latency", false},
	{"sanset_powerflex_volume_read_latency_ms", "ms", pfVolLabels, "PowerFlex volume read latency", false},
	{"sanset_powerflex_volume_write_iops", "iops", pfVolLabels, "PowerFlex volume write IOPS", false},
	{"sanset_powerflex_volume_read_iops", "iops", pfVolLabels, "PowerFlex volume read IOPS", false},
	{"sanset_powerflex_pool_degraded_bytes", "bytes", []string{"system", "pool", "instance"}, "PowerFlex pool data with one copy only", false},
	{"sanset_mds_port_utilization_ratio", "ratio", portLabels, "MDS port throughput as a share of line rate (0 to 1)", false},
	{"sanset_mds_port_txwait_total", "ticks", portLabels, "MDS port TxWait, 2.5 us ticks (counter)", true},
	{"sanset_mds_port_crc_errors_total", "count", portLabels, "MDS port CRC errors (counter)", true},
	{"sanset_mds_port_credit_loss_total", "count", portLabels, "MDS port credit loss recoveries (counter)", true},
	{"sanset_mds_port_timeout_discards_total", "count", portLabels, "MDS port frames dropped after a timeout (counter)", true},
	{"sanset_mds_port_up", "0/1", portLabels, "MDS port up (1) or down (0)", false},
	{"sanset_mds_sfp_rx_power_dbm", "dBm", portLabels, "MDS optic receive power", false},
	{"sanset_capacity_days_left", "days", poolLabels, "Days until the pool is full at its 90-day growth", false},
	{"sanset_capacity_used_ratio", "ratio", poolLabels, "Pool used share (0 to 1)", false},
	{"sanset_source_last_success_timestamp", "unix seconds", srcLabels, "Last successful pull per source", false},
	{"sanset_pull_duration_seconds", "seconds", srcLabels, "Pull duration per source", false},
	{"sanset_pull_failures_total", "count", srcLabels, "Failed pulls per source (counter)", true},
	{"sanset_pull_partial", "0/1", srcLabels, "1: the last pull got only part of the data (half working)", false},
	{"sanset_source_last_error_timestamp", "unix seconds", []string{"source", "instance", "kind", "reason", "detail", "hint"}, "When the source's last cycle failed (kind failed, partial or config), why in words and what to check", false},
	{"sanset_baseline_write_latency_ms", "ms", []string{"kind", "system", "id"}, "Stored 4-week normal write latency (kind sg, pflex, ontap)", false},
	{"lun_avg_write_latency", "us", lunLabels, "NetApp LUN write latency in microseconds (Harvest): divide by 1000 for ms", false},
	{"lun_avg_read_latency", "us", lunLabels, "NetApp LUN read latency in microseconds (Harvest)", false},
	{"lun_average_write_latency", "us", lunLabels, "NetApp LUN write latency in microseconds (Harvest 22.02 to 22.08 name for lun_avg_write_latency)", false},
	{"lun_average_read_latency", "us", lunLabels, "NetApp LUN read latency in microseconds (Harvest 22.02 to 22.08 name for lun_avg_read_latency)", false},
	{"lun_total_ops", "iops", lunLabels, "NetApp LUN operations per second (Harvest)", false},
	{"lun_write_ops", "iops", lunLabels, "NetApp LUN writes per second (Harvest)", false},
	{"lun_read_ops", "iops", lunLabels, "NetApp LUN reads per second (Harvest)", false},
	{"volume_total_ops", "iops", volLabels, "NetApp volume operations per second (Harvest)", false},
	{"volume_size_used", "bytes", volLabels, "NetApp volume used bytes (Harvest)", false},
	{"volume_size", "bytes", volLabels, "NetApp volume size (Harvest)", false},
	{"aggr_space_used", "bytes", []string{"cluster", "aggr", "node"}, "NetApp aggregate used bytes (Harvest)", false},
	{"aggr_space_total", "bytes", []string{"cluster", "aggr", "node"}, "NetApp aggregate size (Harvest)", false},
	{"fcp_util_percent", "%", []string{"cluster", "node", "port"}, "NetApp FC port use (Harvest)", false},
}

var metricByName = func() map[string]MetricInfo {
	m := map[string]MetricInfo{}
	for _, x := range metricCatalogue {
		m[x.Name] = x
	}
	return m
}()

// queryFuncs are the functions and keywords a drafted query may use: reads
// and aggregations only.
var queryFuncs = map[string]bool{}

func init() {
	for _, f := range strings.Fields(`avg_over_time max_over_time min_over_time last_over_time quantile_over_time sum_over_time
		count_over_time rate increase irate delta deriv sum max min avg count topk bottomk quantile abs clamp_min clamp_max
		round time vector scalar label_replace by without on ignoring group_left group_right and or unless offset bool`) {
		queryFuncs[f] = true
	}
}

// catalogueText is the catalogue as the model reads it.
func catalogueText() string {
	var b strings.Builder
	for _, m := range metricCatalogue {
		fmt.Fprintf(&b, "- %s (%s) labels: %s. %s\n", m.Name, m.Unit, strings.Join(m.Labels, ", "), m.Help)
	}
	return b.String()
}

const maxQueryLen = 1000

// checkQuery accepts q only if every metric is in the catalogue, every label
// belongs to one of the query's metrics, and every function is a read.
// It returns the metrics the query uses.
func checkQuery(q string) ([]MetricInfo, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return nil, errors.New("empty query")
	}
	if len(q) > maxQueryLen {
		return nil, fmt.Errorf("query is over %d characters", maxQueryLen)
	}
	type ident struct {
		name  string
		label bool // inside {} or a by/on (...) list
		call  bool // followed by "("
	}
	var ids []ident
	depthBrace := 0
	labelList := 0 // >0 inside by(...)/on(...)
	pendingList := false
	parens := 0
	listAt := []int{}
	for i := 0; i < len(q); {
		c := q[i]
		switch {
		case c == '"' || c == '\'' || c == '`':
			j := i + 1
			for j < len(q) && q[j] != c {
				if q[j] == '\\' {
					j++
				}
				j++
			}
			if j >= len(q) {
				return nil, errors.New("unterminated string")
			}
			i = j + 1
		case c == '[':
			j := strings.IndexByte(q[i:], ']')
			if j < 0 {
				return nil, errors.New("unclosed [")
			}
			w := q[i+1 : i+j]
			for _, ch := range w {
				if !strings.ContainsRune("0123456789smhdw:", ch) {
					return nil, fmt.Errorf("bad range [%s]", w)
				}
			}
			i += j + 1
		case c == '{':
			depthBrace++
			i++
		case c == '}':
			depthBrace--
			i++
		case c == '(':
			parens++
			if pendingList {
				listAt = append(listAt, parens)
				labelList++
				pendingList = false
			}
			i++
		case c == ')':
			if n := len(listAt); n > 0 && listAt[n-1] == parens {
				listAt = listAt[:n-1]
				labelList--
			}
			parens--
			i++
		case c == '@' || c == ';':
			return nil, fmt.Errorf("%q is not allowed", string(c))
		case isIdentStart(c):
			j := i
			for j < len(q) && (isIdentStart(q[j]) || (q[j] >= '0' && q[j] <= '9')) {
				j++
			}
			name := q[i:j]
			k := j
			for k < len(q) && q[k] == ' ' {
				k++
			}
			call := k < len(q) && q[k] == '('
			ids = append(ids, ident{name, depthBrace > 0 || labelList > 0, call})
			pendingList = false
			switch name {
			case "by", "without", "on", "ignoring", "group_left", "group_right":
				pendingList = call
			}
			i = j
		case c >= '0' && c <= '9' || c == '.':
			j := i
			for j < len(q) && (q[j] >= '0' && q[j] <= '9' || q[j] == '.' || q[j] == 'e' || q[j] == 'E' ||
				((q[j] == '+' || q[j] == '-') && (q[j-1] == 'e' || q[j-1] == 'E'))) {
				j++
			}
			// A duration after offset (5m) or a unit suffix.
			for j < len(q) && strings.IndexByte("smhdw", q[j]) >= 0 {
				j++
			}
			i = j
		default:
			if !strings.ContainsRune(" \t\n+-*/%^<>=!,~", rune(c)) {
				return nil, fmt.Errorf("character %q is not allowed", string(c))
			}
			i++
		}
	}
	if depthBrace != 0 || parens != 0 {
		return nil, errors.New("unbalanced brackets")
	}
	var used []MetricInfo
	seen := map[string]bool{}
	var labels []string
	for _, id := range ids {
		switch {
		case id.label:
			labels = append(labels, id.name)
		case queryFuncs[id.name]:
		case id.call:
			return nil, fmt.Errorf("function %s is not allowed", id.name)
		default:
			m, ok := metricByName[id.name]
			if !ok {
				return nil, fmt.Errorf("metric %s is not in SANset's catalogue", id.name)
			}
			if !seen[m.Name] {
				seen[m.Name] = true
				used = append(used, m)
			}
		}
	}
	if len(used) == 0 {
		return nil, errors.New("the query reads no metric from the catalogue")
	}
	ok := map[string]bool{"le": true}
	for _, m := range used {
		for _, l := range m.Labels {
			ok[l] = true
		}
	}
	for _, l := range labels {
		if !ok[l] {
			return nil, fmt.Errorf("label %s is not a label of %s", l, used[0].Name)
		}
	}
	return used, nil
}

func isIdentStart(c byte) bool {
	return c == '_' || c == ':' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// Limits of one ad-hoc query.
const (
	metricMaxRange  = 30 * 24 * time.Hour
	metricMaxSeries = 200 // series a chart query may match (only the top ones are drawn)
	metricChartKeep = 8   // series drawn
	metricPoints    = 300 // points per series, about
)

// adhoc bounds the ad-hoc queries running at once (Ask charts, backtests).
var adhoc = make(chan struct{}, 2)

func adhocAcquire(ctx context.Context) error {
	select {
	case adhoc <- struct{}{}:
		return nil
	case <-ctx.Done():
		return errors.New("other metric queries are running; try again shortly")
	}
}

func adhocRelease() { <-adhoc }

// ChartSeries is one drawn series.
type ChartSeries struct {
	Labels map[string]string
	Points [][2]float64
	Max    float64
	Last   float64
}

// AskChart is the answer to a time-series question: the query as run and
// what it returned.
type AskChart struct {
	Title  string
	Query  string
	Unit   string
	Start  int64 // unix seconds
	End    int64
	Step   int // seconds
	Series []ChartSeries
	Total  int // series the query returned; Series holds the highest
}

// runChart validates and runs q over the last rng, with the limits above.
func (s *Server) runChart(ctx context.Context, title, q string, rng time.Duration) (*AskChart, error) {
	used, err := checkQuery(q)
	if err != nil {
		return nil, toolErr{"query refused: " + err.Error()}
	}
	if s.Metrics == nil {
		return nil, toolErr{"metrics store not configured"}
	}
	rng = min(max(rng, time.Hour), metricMaxRange)
	step := max(time.Minute, (rng / metricPoints).Truncate(time.Minute))
	if err := adhocAcquire(ctx); err != nil {
		return nil, toolErr{err.Error()}
	}
	defer adhocRelease()
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	end := time.Now()
	// One point per series first: a query over every VM is cheap at one
	// point and refused before it costs 300.
	probe, err := s.Metrics.QueryRange(ctx, q, end, end, time.Minute)
	if err != nil {
		return nil, err
	}
	if len(probe) > metricMaxSeries {
		return nil, toolErr{fmt.Sprintf("the query matches %d series (at most %d): name the object, or wrap it in max by (...) or topk(5, ...)", len(probe), metricMaxSeries)}
	}
	ser, err := s.Metrics.QueryRange(ctx, q, end.Add(-rng), end, step)
	if err != nil {
		return nil, err
	}
	out := &AskChart{Title: title, Query: q, Unit: used[0].Unit, Start: end.Add(-rng).Unix(), End: end.Unix(), Step: int(step.Seconds()), Total: len(ser), Series: []ChartSeries{}}
	if strings.Contains(q, "/ 1000") && used[0].Unit == "us" {
		out.Unit = "ms"
	}
	for _, x := range ser {
		cs := ChartSeries{Labels: x.Labels, Points: x.Points, Max: math.Inf(-1), Last: math.NaN()}
		for _, p := range x.Points {
			if !math.IsNaN(p[1]) {
				cs.Max = max(cs.Max, p[1])
				cs.Last = p[1]
			}
		}
		if len(x.Points) == 0 || math.IsInf(cs.Max, -1) {
			continue
		}
		delete(cs.Labels, "__name__")
		out.Series = append(out.Series, cs)
	}
	sort.SliceStable(out.Series, func(i, j int) bool { return out.Series[i].Max > out.Series[j].Max })
	out.Series = out.Series[:min(len(out.Series), metricChartKeep)]
	return out, nil
}

// Firing is one stretch a drafted alert would have fired.
type Firing struct {
	Labels map[string]string
	Start  int64 // unix seconds: when it would have fired (condition held for the for-duration)
	End    int64 // last sample it still held
	Peak   float64
	Link   string `json:",omitempty"` // the object's SANset page, when the labels name one
	// DefChange: it started at a step from a new definition at an upgrade
	// (docs/definition-changes.md): listed, not counted.
	DefChange string `json:",omitempty"`
}

// Backtest is how often a rule would have fired.
type Backtest struct {
	Expr     string
	For      string
	Days     int
	Step     string
	Fired    int     // firings in the window
	Series   int     // distinct series that fired
	PerDay   float64 // Fired / Days
	Verdict  string  // never | quiet | ok | noisy
	Firings  []Firing
	Truncate bool `json:",omitempty"` // only the first 100 firings are listed
	// DefChanged: firings that started at a definition change (not counted in Fired).
	DefChanged int `json:",omitempty"`
}

// backtest runs "(q) op value" over the last days and replays the rule:
// a firing starts once the condition held for forDur and ends when it stops.
// The comparison is in the query, so the store sends back only the samples
// where the condition held.
func (s *Server) backtest(ctx context.Context, q, op string, value float64, forDur time.Duration, days int, step time.Duration) (*Backtest, error) {
	used, err := checkQuery(q)
	if err != nil {
		return nil, toolErr{"query refused: " + err.Error()}
	}
	return s.backtestExpr(ctx, q, used[0].Name, op, value, forDur, days, step)
}

// backtestExpr is backtest for a query already trusted (SANset's own pack);
// metric names the series for links ("" for none).
func (s *Server) backtestExpr(ctx context.Context, q, metric, op string, value float64, forDur time.Duration, days int, step time.Duration) (*Backtest, error) {
	if op != ">" && op != "<" {
		return nil, toolErr{"op must be > or <"}
	}
	if s.Metrics == nil {
		return nil, toolErr{"metrics store not configured"}
	}
	days = min(max(days, 1), 30)
	step = min(max(step, time.Minute), 15*time.Minute)
	if err := adhocAcquire(ctx); err != nil {
		return nil, toolErr{err.Error()}
	}
	defer adhocRelease()
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	expr := "(" + q + ") " + op + " " + strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%.6f", value), "0"), ".")
	end := time.Now().Truncate(step)
	ser, err := s.Metrics.QueryRange(ctx, expr, end.Add(-time.Duration(days)*24*time.Hour), end, step)
	if err != nil {
		return nil, err
	}
	out := &Backtest{Expr: expr, For: ruleDur(forDur), Days: days, Step: ruleDur(step), Firings: []Firing{}}
	holds := func(v float64) bool {
		if math.IsNaN(v) {
			return false
		}
		if op == ">" {
			return v > value
		}
		return v < value
	}
	defs, dplat, dfam, dlabel := defForQuery(ctx, s.Metrics, q)
	for _, x := range ser {
		spans := replaySpans(x.Points, op, holds, forDur, step)
		counted := 0
		for _, sp := range spans {
			// A stretch that starts at a definition change on its object is not a real firing (defchange.go).
			var dc string
			if dfam != "" {
				t0 := time.Unix(int64(sp.First), 0)
				if mk := defs.FirstOn(dplat, x.Labels[dlabel], x.Labels["node"], dfam, t0.Add(-30*time.Minute), t0.Add(30*time.Minute)); mk != nil {
					dc = mk.Text
					out.DefChanged++
				}
			}
			if dc == "" {
				out.Fired++
				counted++
			}
			if len(out.Firings) < 100 {
				delete(x.Labels, "__name__")
				out.Firings = append(out.Firings, Firing{Labels: x.Labels, Start: int64(sp.First + forDur.Seconds()), End: int64(sp.Last), Peak: sp.Peak,
					Link: objectLink(metric, x.Labels), DefChange: dc})
			} else {
				out.Truncate = true
			}
		}
		if counted > 0 {
			out.Series++
		}
	}
	sort.SliceStable(out.Firings, func(i, j int) bool { return out.Firings[i].Start > out.Firings[j].Start })
	out.PerDay = float64(out.Fired) / float64(days)
	switch {
	case out.Fired == 0:
		out.Verdict = "never"
	case out.PerDay >= 1:
		out.Verdict = "noisy"
	case out.PerDay < 0.1:
		out.Verdict = "quiet"
	default:
		out.Verdict = "ok"
	}
	return out, nil
}

// replaySpan is one stretch a replayed rule fired: its first and last
// sample (unix seconds) and its worst value.
type replaySpan struct{ First, Last, Peak float64 }

// replaySpans replays a rule over one series: a stretch starts at the first
// sample where holds is true and ends at one where it is not, or after a
// gap of more than 1.5 steps; it fires when it held for forDur. Shared by
// alert drafts, the noise review and the rule tuner (tuner.go).
func replaySpans(points [][2]float64, op string, holds func(float64) bool, forDur, step time.Duration) []replaySpan {
	var out []replaySpan
	gap := float64(step/time.Second) * 1.5
	var first, last, peak float64
	in := false
	flush := func() {
		if in && last-first >= forDur.Seconds() {
			out = append(out, replaySpan{first, last, peak})
		}
		in = false
	}
	for _, p := range points {
		if !holds(p[1]) {
			flush()
			continue
		}
		if in && p[0]-last > gap {
			flush()
		}
		if !in {
			in, first, peak = true, p[0], p[1]
		}
		last = p[0]
		if (op == ">" && p[1] > peak) || (op == "<" && p[1] < peak) {
			peak = p[1]
		}
	}
	flush()
	return out
}

// objectLink is the SANset page of the object a series' labels name.
func objectLink(metric string, l map[string]string) string {
	switch {
	case l["vm"] != "" && l["vc"] != "":
		return "/vms/" + url.PathEscape(l["vc"]) + "/" + url.PathEscape(l["vm"])
	case strings.Contains(metric, "storage_group") && l["array"] != "" && l["id"] != "":
		return objHref("pmax-sg", "array", l["array"], "sg", l["id"])
	case strings.HasPrefix(metric, "sanset_powerflex_volume") && l["system"] != "" && l["volume"] != "":
		return objHref("pflex-volume", "system", l["system"], "volume", l["volume"])
	case strings.HasPrefix(metric, "sanset_mds_") && l["instance"] != "":
		return "/fabric/" + url.PathEscape(l["instance"])
	case strings.HasPrefix(metric, "lun_") && l["cluster"] != "":
		v := url.Values{"array": {l["cluster"]}}
		if l["volume"] != "" {
			v.Set("q", l["volume"])
		}
		return "/luns?" + v.Encode()
	case strings.HasPrefix(metric, "sanset_capacity_"):
		return "/capacity"
	}
	return ""
}

// ruleDur writes 15m, 2h, 1d: the form rule files use.
func ruleDur(d time.Duration) string {
	switch {
	case d <= 0:
		return "0m"
	case d%(24*time.Hour) == 0:
		return fmt.Sprintf("%dd", d/(24*time.Hour))
	case d%time.Hour == 0:
		return fmt.Sprintf("%dh", d/time.Hour)
	case d%time.Minute == 0:
		return fmt.Sprintf("%dm", d/time.Minute)
	}
	return fmt.Sprintf("%ds", d/time.Second)
}

// parseDur reads 15m, 2h, 7d, 1w (time.ParseDuration has no d or w).
func parseDur(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	if n := len(s); n > 1 && (s[n-1] == 'd' || s[n-1] == 'w') {
		var v float64
		if _, err := fmt.Sscanf(s[:n-1], "%g", &v); err != nil || v < 0 {
			return 0, fmt.Errorf("bad duration %q", s)
		}
		unit := 24 * time.Hour
		if s[n-1] == 'w' {
			unit *= 7
		}
		return time.Duration(v * float64(unit)), nil
	}
	return time.ParseDuration(s)
}

// thinChart keeps at most n points per series (every k-th), for answers
// that go to a model rather than a chart.
func thinChart(c *AskChart, n int) *AskChart {
	out := *c
	out.Series = make([]ChartSeries, len(c.Series))
	for i, x := range c.Series {
		k := (len(x.Points) + n - 1) / max(n, 1)
		if k <= 1 {
			out.Series[i] = x
			continue
		}
		y := x
		y.Points = nil
		for j := 0; j < len(x.Points); j += k {
			y.Points = append(y.Points, x.Points[j])
		}
		out.Series[i] = y
	}
	return &out
}
