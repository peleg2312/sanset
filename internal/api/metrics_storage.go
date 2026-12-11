package api

// Metric storage: disk used and free per VictoriaMetrics copy, how fast it
// grows and how many days are left before the copy stops taking writes
// (docs/metrics-storage.md). Read from VictoriaMetrics' own metrics, which
// vmagent scrapes into SANset's metrics database (an external
// VictoriaMetrics needs -selfScrapeInterval for the same). No new source read.

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/logx"
	"github.com/peleg2312/sanset/internal/metrics"
)

// Limits for the warning and critical states (and the Grafana rules).
const (
	storeWarnDays  = 30
	storeCritDays  = 7
	storeFloorMult = 2 // free under 2x the floor: warning
	// storeFitMargin: the steady state "fits" only with 10% of room to spare.
	storeFitMargin = 0.9
	// storeTrendMinDays: a shorter size history is too noisy (merges): use the ingest rate.
	storeTrendMinDays = 1.0
	storeGB           = 1e9
	// vmDefaultFloor and vmDefaultRetention: VictoriaMetrics' own defaults,
	// used when neither the running flags nor config.yaml say.
	vmDefaultFloor     = 10e6
	vmDefaultRetention = "1"
)

// storeIn is what VictoriaMetrics reports for one copy. nil: not reported.
type storeIn struct {
	Name          string
	Used, Free    *float64 // vm_data_size_bytes (all types), vm_free_disk_space_bytes
	DataBytes     *float64 // vm_data_size_bytes{type=~"storage/.*"}
	IndexBytes    *float64 // vm_data_size_bytes{type=~"indexdb/.*"}
	Rows          *float64 // vm_rows{type=~"storage/.*"}
	IngestPerS    *float64 // rate(vm_rows_added_to_storage_total)
	DedupPerS     *float64 // rate(vm_deduplicated_samples_total{type="merge"})
	TrendPerDay   *float64 // deriv of vm_data_size_bytes over 7 days, bytes/day
	TrendDays     float64  // days of size history behind the trend
	Retention     string   // -retentionPeriod as set
	Floor         float64  // -storage.minFreeDiskSpaceBytes, bytes
	FloorFrom     string
	RetentionFrom string
}

// StoreCopy is one VictoriaMetrics copy's disk, for the System page.
type StoreCopy struct {
	Name           string   `json:"name"`
	UsedBytes      *float64 `json:"used_bytes"`
	FreeBytes      *float64 `json:"free_bytes"`
	FloorBytes     float64  `json:"floor_bytes"` // VictoriaMetrics stops taking writes below this free space
	FloorFrom      string   `json:"floor_from"`  // running flag | config.yaml | VictoriaMetrics default
	Retention      string   `json:"retention"`   // as set, e.g. 1y
	RetentionDays  float64  `json:"retention_days"`
	RetentionFrom  string   `json:"retention_from"`
	IngestPerS     *float64 `json:"ingest_per_s"` // samples written per second (both vmagents, before dedup)
	StoredPerS     *float64 `json:"stored_per_s"` // after dedup
	BytesPerSample *float64 `json:"bytes_per_sample"`
	GBPerDay       *float64 `json:"gb_per_day"`  // growth used for days left
	GrowthFrom     string   `json:"growth_from"` // "7-day trend", "2-day trend", "ingest rate"
	DaysLeft       *float64 `json:"days_left"`   // until free reaches the floor; nil: not growing or unknown
	SteadyGB       *float64 `json:"steady_gb"`   // size once retention deletes as fast as data comes in
	RoomGB         *float64 `json:"room_gb"`     // used + free - floor: the most this copy can hold
	Fits           *bool    `json:"fits"`        // steady state fits in the room (with 10% spare)
	State          string   `json:"state"`       // ok | warning | critical | unknown
	Why            string   `json:"why"`
}

// MetricsStorage is GET /api/system/metrics-storage.
type MetricsStorage struct {
	Mode   string      `json:"mode"` // builtin | external
	Copies []StoreCopy `json:"copies"`
	Note   string      `json:"note,omitempty"`
	Error  string      `json:"error,omitempty"`
	Sample bool        `json:"sample,omitempty"` // demo figures
	At     time.Time   `json:"at"`
}

// storeCopy turns one copy's raw numbers into used, free, growth and days
// left. Pure, for tests.
func storeCopy(in storeIn) StoreCopy {
	c := StoreCopy{Name: in.Name, UsedBytes: in.Used, FreeBytes: in.Free, FloorBytes: in.Floor, FloorFrom: in.FloorFrom,
		Retention: in.Retention, RetentionFrom: in.RetentionFrom, IngestPerS: in.IngestPerS}
	if d, err := parseVMRetention(in.Retention); err == nil {
		c.RetentionDays = d
	}
	if in.DataBytes != nil && in.Rows != nil && *in.Rows > 0 {
		c.BytesPerSample = storeF(*in.DataBytes / *in.Rows)
	}
	if in.IngestPerS != nil {
		v := *in.IngestPerS
		if in.DedupPerS != nil {
			v -= *in.DedupPerS
		}
		c.StoredPerS = storeF(math.Max(0, v))
	}
	var rateDay *float64 // bytes/day from what is written now
	if c.StoredPerS != nil && c.BytesPerSample != nil {
		rateDay = storeF(*c.StoredPerS * 86400 * *c.BytesPerSample)
	}
	var growth *float64 // bytes/day
	switch {
	case in.TrendPerDay != nil && in.TrendDays >= storeTrendMinDays:
		growth = in.TrendPerDay
		c.GrowthFrom = fmt.Sprintf("%d-day trend", int(math.Min(7, math.Round(in.TrendDays))))
	case rateDay != nil:
		growth = rateDay
		c.GrowthFrom = "ingest rate"
	}
	if growth != nil {
		c.GBPerDay = storeF(*growth / storeGB)
	}
	if in.Used != nil && in.Free != nil {
		c.RoomGB = storeF((*in.Used + *in.Free - in.Floor) / storeGB)
	}
	if rateDay != nil && c.RetentionDays > 0 {
		idx := 0.0
		if in.IndexBytes != nil {
			idx = *in.IndexBytes
		}
		c.SteadyGB = storeF((*rateDay*c.RetentionDays + idx) / storeGB)
		if c.RoomGB != nil {
			c.Fits = new(bool)
			*c.Fits = *c.SteadyGB <= *c.RoomGB*storeFitMargin
		}
	}
	if in.Free != nil && growth != nil && *growth > 0 {
		c.DaysLeft = storeF(math.Max(0, *in.Free-in.Floor) / *growth)
	}
	c.State, c.Why = storeState(c)
	return c
}

// storeState is the copy's verdict in plain words.
func storeState(c StoreCopy) (string, string) {
	if c.FreeBytes == nil || c.UsedBytes == nil {
		return "unknown", "VictoriaMetrics' own disk numbers are not in the metrics database."
	}
	free := *c.FreeBytes
	switch {
	case free <= c.FloorBytes:
		return "critical", fmt.Sprintf("Free space %s is at the %s floor: this copy stopped taking writes (vmagent queues them).", gbs(free), gbs(c.FloorBytes))
	case c.DaysLeft != nil && *c.DaysLeft < storeCritDays && (c.Fits == nil || !*c.Fits):
		return "critical", fmt.Sprintf("Fills to the floor in %.0f days at %.2f GB/day.", *c.DaysLeft, *c.GBPerDay)
	case free < storeFloorMult*c.FloorBytes:
		return "warning", fmt.Sprintf("Free space %s is under twice the %s floor.", gbs(free), gbs(c.FloorBytes))
	case c.DaysLeft != nil && *c.DaysLeft < storeWarnDays && (c.Fits == nil || !*c.Fits):
		return "warning", fmt.Sprintf("Fills to the floor in %.0f days at %.2f GB/day.", *c.DaysLeft, *c.GBPerDay)
	case c.Fits != nil && !*c.Fits:
		return "warning", fmt.Sprintf("At this rate %s of retention needs %.0f GB; this copy has room for %.0f GB. Shorten retention or add disk.", c.Retention, *c.SteadyGB, *c.RoomGB)
	}
	return "ok", ""
}

func gbs(b float64) string {
	if b < storeGB {
		return fmt.Sprintf("%.0f MB", b/1e6)
	}
	return fmt.Sprintf("%.0f GB", b/storeGB)
}

// parseVMRetention reads -retentionPeriod in days: a bare number is months
// (31 days), else h, d, w, M (months) or y.
func parseVMRetention(s string) (float64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty")
	}
	mult := 31.0
	switch s[len(s)-1] {
	case 'h':
		mult = 1.0 / 24
	case 'd':
		mult = 1
	case 'w':
		mult = 7
	case 'y':
		mult = 365
	case 'M', 'm':
		mult = 31
	}
	if s[len(s)-1] < '0' || s[len(s)-1] > '9' {
		s = s[:len(s)-1]
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f <= 0 {
		return 0, fmt.Errorf("retention %q: not a number", s)
	}
	return f * mult, nil
}

// parseVMSize reads 120GB, 60GiB, 10000000 (bytes).
func parseVMSize(s string) (float64, error) {
	s = strings.TrimSpace(s)
	mult := 1.0
	for _, u := range []struct {
		suf string
		m   float64
	}{{"KiB", 1 << 10}, {"MiB", 1 << 20}, {"GiB", 1 << 30}, {"TiB", 1 << 40}, {"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}, {"Ti", 1 << 40},
		{"KB", 1e3}, {"MB", 1e6}, {"GB", 1e9}, {"TB", 1e12}, {"B", 1}} {
		if strings.HasSuffix(s, u.suf) {
			s, mult = strings.TrimSuffix(s, u.suf), u.m
			break
		}
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f < 0 {
		return 0, fmt.Errorf("size %q: not a number", s)
	}
	return f * mult, nil
}

// storeQueries read VictoriaMetrics' own metrics, per copy (pod or instance).
// "and on" keeps only processes that store samples (not vmagent or vmauth).
const storeOnly = ` and on (pod, instance) max by (pod, instance) (last_over_time(vm_rows{type=~"storage/.*"}[10m]))`

var storeQueries = map[string]string{
	"used":   `sum by (pod, instance) (last_over_time(vm_data_size_bytes[10m]))` + storeOnly,
	"free":   `max by (pod, instance) (last_over_time(vm_free_disk_space_bytes[10m]))` + storeOnly,
	"data":   `sum by (pod, instance) (last_over_time(vm_data_size_bytes{type=~"storage/.*"}[10m]))`,
	"index":  `sum by (pod, instance) (last_over_time(vm_data_size_bytes{type=~"indexdb/.*"}[10m]))`,
	"rows":   `sum by (pod, instance) (last_over_time(vm_rows{type=~"storage/.*"}[10m]))`,
	"ingest": `sum by (pod, instance) (rate(vm_rows_added_to_storage_total[1h]))`,
	"dedup":  `sum by (pod, instance) (rate(vm_deduplicated_samples_total{type="merge"}[1h]))`,
	"trend":  `sum by (pod, instance) (deriv(vm_data_size_bytes[7d])) * 86400`,
	"first":  `min by (pod, instance) (tfirst_over_time(vm_data_size_bytes{type=~"storage/.*"}[7d]))`,
	// vm_free_disk_space_limit_bytes: the floor in bytes, in newer releases.
	"limit": `max by (pod, instance) (last_over_time(vm_free_disk_space_limit_bytes[10m]))`,
	"flags": `max by (pod, instance, name, value) (last_over_time(flag{name=~"retentionPeriod|storage.minFreeDiskSpaceBytes"}[1h]))`,
}

func storeKey(l map[string]string) string {
	return firstNonEmpty(l["pod"], l["instance"], "victoriametrics")
}

// loadMetricsStorage asks VictoriaMetrics about its own disk. db is the
// metrics database as deployed (config.yaml api.metrics_db): retention and
// floor when the running flags are not stored.
func loadMetricsStorage(ctx context.Context, vc *VMClient, db config.MetricsDB, now time.Time) MetricsStorage {
	out := MetricsStorage{Mode: firstNonEmpty(db.Mode, config.MetricsBuiltin), Copies: []StoreCopy{}, At: now.UTC()}
	s := &Server{Metrics: vc}
	res := map[string]map[string]float64{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	var firstErr error
	for k, q := range storeQueries {
		key := storeKey
		if k == "flags" {
			key = func(l map[string]string) string { return storeKey(l) + "\x00" + l["name"] + "\x00" + l["value"] }
		}
		wg.Add(1)
		go func() {
			defer logx.Recover("metrics_storage")
			defer wg.Done()
			m, err := s.instant(ctx, q, key)
			mu.Lock()
			defer mu.Unlock()
			if err != nil && firstErr == nil {
				firstErr = err
			}
			res[k] = m
		}()
	}
	wg.Wait()
	flags := map[string]map[string]string{} // copy -> flag -> value
	for k := range res["flags"] {
		p := strings.SplitN(k, "\x00", 3)
		if len(p) == 3 {
			if flags[p[0]] == nil {
				flags[p[0]] = map[string]string{}
			}
			flags[p[0]][p[1]] = p[2]
		}
	}
	names := map[string]bool{}
	for _, k := range []string{"used", "free"} {
		for n := range res[k] {
			names[n] = true
		}
	}
	pick := func(k, n string) *float64 {
		if v, ok := res[k][n]; ok && !math.IsNaN(v) && !math.IsInf(v, 0) {
			return &v
		}
		return nil
	}
	for _, n := range slices.Sorted(func(yield func(string) bool) {
		for k := range names {
			if !yield(k) {
				return
			}
		}
	}) {
		in := storeIn{Name: n, Used: pick("used", n), Free: pick("free", n), DataBytes: pick("data", n), IndexBytes: pick("index", n),
			Rows: pick("rows", n), IngestPerS: pick("ingest", n), DedupPerS: pick("dedup", n), TrendPerDay: pick("trend", n)}
		if f := pick("first", n); f != nil {
			in.TrendDays = now.Sub(time.Unix(int64(*f), 0)).Hours() / 24
		}
		in.Retention, in.RetentionFrom, in.Floor, in.FloorFrom = storeSettings(flags[n], db)
		if l := pick("limit", n); l != nil && *l > 0 {
			in.Floor, in.FloorFrom = *l, "running flag"
		}
		out.Copies = append(out.Copies, storeCopy(in))
	}
	if len(out.Copies) == 0 {
		if firstErr != nil {
			out.Error = firstErr.Error()
		}
		if out.Mode == config.MetricsExternal {
			out.Note = "The external VictoriaMetrics does not store its own metrics. Start it with -selfScrapeInterval=1m (or scrape its /metrics into it) to see its disk here."
		} else {
			out.Note = "No VictoriaMetrics disk numbers yet: vmagent scrapes them every minute."
		}
	}
	return out
}

// storeSettings picks retention and floor: the running flags first, then
// config.yaml (Helm values), then VictoriaMetrics' defaults.
func storeSettings(flags map[string]string, db config.MetricsDB) (ret, retFrom string, floor float64, floorFrom string) {
	ret, retFrom = vmDefaultRetention, "VictoriaMetrics default"
	if v := flags["retentionPeriod"]; v != "" {
		ret, retFrom = v, "running flag"
	} else if db.Retention != "" {
		ret, retFrom = db.Retention, "config.yaml"
	}
	floor, floorFrom = vmDefaultFloor, "VictoriaMetrics default"
	if v, err := parseVMSize(flags["storage.minFreeDiskSpaceBytes"]); err == nil && flags["storage.minFreeDiskSpaceBytes"] != "" {
		floor, floorFrom = v, "running flag"
	} else if v, err := parseVMSize(db.MinFreeDisk); err == nil && db.MinFreeDisk != "" {
		floor, floorFrom = v, "config.yaml"
	}
	return
}

// demoMetricsStorage: sample figures for the demos, through the same math.
func demoMetricsStorage(now time.Time) MetricsStorage {
	out := MetricsStorage{Mode: config.MetricsBuiltin, Sample: true, At: now.UTC()}
	for i, free := range []float64{298e9, 301e9} {
		out.Copies = append(out.Copies, storeCopy(storeIn{
			Name: fmt.Sprintf("victoriametrics-%d", i), Used: storeF(148e9 - float64(i)*1e9), Free: storeF(free),
			DataBytes: storeF(121e9), IndexBytes: storeF(26e9), Rows: storeF(176e9),
			IngestPerS: storeF(18300), DedupPerS: storeF(9150), TrendPerDay: storeF(0.61e9), TrendDays: 7,
			Retention: "1y", RetentionFrom: "running flag", Floor: 120e9, FloorFrom: "running flag",
		}))
	}
	return out
}

func (s *Server) metricsDBConf() config.MetricsDB {
	if s.Settings != nil && s.Settings.Base != nil {
		if b, err := s.Settings.Base(); err == nil && b != nil {
			return b.API.MetricsDB
		}
	}
	return config.MetricsDB{}
}

// metricsStorage answers from a 1-minute cache (Home's problems ask every minute).
func (s *Server) metricsStorage(ctx context.Context) (MetricsStorage, error) {
	if s.Settings != nil && s.Settings.Demo {
		return demoMetricsStorage(time.Now()), nil
	}
	if s.Metrics == nil {
		return MetricsStorage{}, errMetricsOff
	}
	return s.storeCache.getTTL("", time.Minute, func() (MetricsStorage, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer cancel()
		return loadMetricsStorage(ctx, s.Metrics, s.metricsDBConf(), time.Now()), nil
	})
}

// getMetricsStorage is GET /api/system/metrics-storage.
func (s *Server) getMetricsStorage(w http.ResponseWriter, r *http.Request) {
	out, err := s.metricsStorage(r.Context())
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	writeJSON(w, out)
}

// metricsStorageProblems: a Home problem for each copy filling up or near its floor.
func (s *Server) metricsStorageProblems(ctx context.Context) []Problem {
	if s.Metrics == nil && (s.Settings == nil || !s.Settings.Demo) {
		return nil
	}
	ms, err := s.metricsStorage(ctx)
	if err != nil {
		return nil
	}
	return storeProblems(ms)
}

// storeProblems groups the copies that are warning or critical. Pure.
func storeProblems(ms MetricsStorage) []Problem {
	var p *Problem
	for _, c := range ms.Copies {
		if c.State != "warning" && c.State != "critical" {
			continue
		}
		if p == nil {
			p = &Problem{Rule: "metrics_storage", Category: catCap, Link: "/settings?tab=system", Detail: c.Name + ": " + c.Why}
		}
		p.Count++
		p.Objects = append(p.Objects, c.Name)
	}
	if p == nil {
		return nil
	}
	p.Title = "SANset's metrics database is filling up"
	if p.Count > 1 {
		p.Title = fmt.Sprintf("SANset's metrics database is filling up on %d copies", p.Count)
	}
	return []Problem{*p}
}

// MetricsStorageSamples are the series the Grafana rules read
// (SansetMetricsDisk*): days left, only for a copy whose steady state does
// not fit (retention would never let the others fill), and free over floor.
func MetricsStorageSamples(ctx context.Context, vc *VMClient, db config.MetricsDB, now time.Time) []metrics.Sample {
	ms := loadMetricsStorage(ctx, vc, db, now)
	var out []metrics.Sample
	for _, c := range ms.Copies {
		l := metrics.L("copy", c.Name)
		if c.DaysLeft != nil && (c.Fits == nil || !*c.Fits) {
			out = append(out, metrics.NewSample("sanset_metrics_storage_days_left", *c.DaysLeft, now, l))
		}
		if c.FreeBytes != nil && c.FloorBytes > 0 {
			out = append(out, metrics.NewSample("sanset_metrics_storage_free_floor_ratio", *c.FreeBytes/c.FloorBytes, now, l))
		}
		if c.GBPerDay != nil {
			out = append(out, metrics.NewSample("sanset_metrics_storage_growth_bytes_per_day", *c.GBPerDay*storeGB, now, l))
		}
	}
	return out
}

func storeF(v float64) *float64 { return &v }
