package unisphere

import (
	"context"
	"math"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/otlp"
	"github.com/peleg2312/sanset/internal/sched"
	"github.com/peleg2312/sanset/internal/sim"
)

func pt(metric, unit string, attrs map[string]string) otlp.Point {
	return otlp.Point{Metric: metric, Unit: unit, Kind: otlp.Gauge, Attrs: attrs, Resource: map[string]string{"symmetrix_id": "000197900123"}}
}

// Several spellings of one number land on the REST category, id and field.
func TestMapPoint(t *testing.T) {
	sg := map[string]string{"storage_group.id": "SG_A"}
	for _, tc := range []struct {
		p               otlp.Point
		cat, id, field  string
		ok              bool
		value, wantConv float64
	}{
		{pt("powermax.storage_group.response_time", "ms", sg), "StorageGroup", "SG_A", "ResponseTime", true, 2, 2},
		{pt("powermax.storage_group.response_time", "s", sg), "StorageGroup", "SG_A", "ResponseTime", true, 0.002, 2},
		{pt("dell_powermax_storage_group_read_latency_milliseconds", "", map[string]string{"sg": "SG_A"}), "StorageGroup", "SG_A", "ReadResponseTime", true, 1, 1},
		{pt("pmax_storage_group_host_ios", "", map[string]string{"storage_group_id": "SG_A"}), "StorageGroup", "SG_A", "HostIOs", true, 5, 5},
		{pt("powermax_storage_group_write_iops_per_second", "", map[string]string{"storagegroup": "SG_A"}), "StorageGroup", "SG_A", "HostWrites", true, 5, 5},
		{pt("powermax.storage_group.read_bw", "By/s", sg), "StorageGroup", "SG_A", "MBRead", true, 2 << 20, 2},
		{pt("powermax.fe_port.percent_busy", "%", map[string]string{"director.id": "FA-1D", "port.id": "4"}), "FEPort", "FA-1D:4", "PercentBusy", true, 30, 30},
		{pt("powermax.fe_port.ios", "", map[string]string{"port": "FA-2D:7"}), "FEPort", "FA-2D:7", "IOs", true, 1, 1},
		{pt("powermax.fe_director.utilization", "1", map[string]string{"director": "FA-1D"}), "FEDirector", "FA-1D", "PercentBusy", true, 0.5, 50},
		{pt("powermax.srp.host_mbs", "", map[string]string{"srp.id": "SRP_1"}), "SRP", "SRP_1", "HostMBs", true, 9, 9},
		{pt("powermax.array.percent_cache_wp", "", nil), "Array", "-", "PercentCacheWP", true, 3, 3},
		{pt("powermax.storage_group.avg_qos_delay_per_io", "", sg), "StorageGroup", "SG_A", "AvgQOSDelayPerIO", true, 1, 1},
		// The category as an attribute, not in the name.
		{pt("io.response_time", "", map[string]string{"category": "StorageGroup", "id": "SG_B"}), "StorageGroup", "SG_B", "ResponseTime", true, 1, 1},
		// Devices stay with the REST device read; unknown fields and categories are dropped.
		{pt("powermax.volume.response_time", "", map[string]string{"volume": "00123"}), "", "", "", false, 0, 0},
		{pt("powermax.storage_group.colour", "", sg), "", "", "", false, 0, 0},
		{pt("cpu.usage", "", nil), "", "", "", false, 0, 0},
		{pt("powermax.storage_group.response_time", "", nil), "", "", "", false, 0, 0}, // no group named
	} {
		cat, id, field, ok := mapPoint(tc.p)
		if cat != tc.cat || id != tc.id || field != tc.field || ok != tc.ok {
			t.Errorf("%s %v: got %q %q %q %v, want %q %q %q %v", tc.p.Metric, tc.p.Attrs, cat, id, field, ok, tc.cat, tc.id, tc.field, tc.ok)
			continue
		}
		if ok {
			if v := convertUnit(field, tc.p, tc.value); math.Abs(v-tc.wantConv) > 1e-9 {
				t.Errorf("%s %s: %v -> %v, want %v", tc.p.Metric, tc.p.Unit, tc.value, v, tc.wantConv)
			}
		}
	}
}

func TestBelow105(t *testing.T) {
	for _, tc := range []struct {
		u            string
		below, known bool
	}{
		{"5978.711.711", true, true}, {"5978", true, true}, {"6079.225.0", false, false}, {"10.5.0.1", false, true},
		{"10.4.0", true, true}, {"10.1", true, true}, {"11.0", false, true}, {"", false, false}, {"x", false, false},
	} {
		b, k := below105(tc.u)
		if b != tc.below || k != tc.known {
			t.Errorf("%q: %v %v", tc.u, b, k)
		}
	}
}

// Cumulative sums become per-second rates; a reset gives no rate; deltas
// are divided by their own span.
func TestTelemetryCounters(t *testing.T) {
	h := NewTelemetry("")
	at := func(min int) int64 { return time.Date(2026, 12, 11, 10, min, 0, 0, time.UTC).UnixNano() }
	cum := func(min int, v float64, start int64) otlp.Resource {
		return otlp.Resource{Attrs: map[string]string{"array_id": "000197900123"}, Metrics: []otlp.Metric{{
			Name: "powermax.fe_port.ios_total", Kind: otlp.Sum, Cumulative: true, Monotonic: true,
			Points: []otlp.DataPoint{{Attrs: map[string]string{"port_id": "FA-1D:4"}, Start: start, Time: at(min), Value: v}}}}}
	}
	recv := time.Now()
	for _, r := range []otlp.Resource{cum(0, 1000, 1), cum(5, 1000+300*10, 1), cum(10, 50, 2), cum(15, 50+300*4, 2)} {
		if _, err := h.Ingest(otlp.EncodeProto([]otlp.Resource{r}), "application/x-protobuf", recv); err != nil {
			t.Fatal(err)
		}
	}
	d := otlp.Resource{Attrs: map[string]string{"array_id": "197900123"}, Metrics: []otlp.Metric{{
		Name: "powermax.fe_director.host_ios", Kind: otlp.Sum, Points: []otlp.DataPoint{{Attrs: map[string]string{"director": "FA-1D"}, Start: at(15), Time: at(20), Value: 600}}}}}
	if _, err := h.Ingest(otlp.EncodeJSON([]otlp.Resource{d}), "application/json", recv); err != nil {
		t.Fatal(err)
	}
	got := h.take("000197900123", func(string) time.Time { return time.Time{} })
	fe := got["FEPort"]
	if len(fe.MetricInstances) != 1 || len(fe.MetricInstances[0].Metrics) != 2 {
		t.Fatalf("FEPort rows %+v", fe)
	}
	for i, want := range []float64{10, 4} {
		row := fe.MetricInstances[0].Metrics[i]
		if v, _, _ := perfValue(row["IOs"]); v != want {
			t.Errorf("rate %d: %v, want %v (%s)", i, v, want, row["IOs"])
		}
	}
	if dir := got["FEDirector"]; len(dir.MetricInstances) != 1 {
		t.Fatalf("delta rows %+v", dir)
	} else if v, _, _ := perfValue(dir.MetricInstances[0].Metrics[0]["HostIOs"]); v != 2 {
		t.Errorf("delta rate %v, want 2", v)
	}
	st, ok := h.Status("197900123")
	if !ok || st.Step != 5*time.Minute || len(st.Cats) != 2 {
		t.Errorf("status %+v", st)
	}
	// Taken rows are forgotten once stored.
	again := h.take("197900123", func(string) time.Time { return time.Unix(0, at(20)) })
	if n := again["FEPort"].Instances(); n != 0 {
		t.Errorf("rows kept after take: %d", n)
	}
	if _, ok := again["FEPort"]; !ok {
		t.Error("a category the stream carries must stay present (empty) so REST is not asked")
	}
}

// The setting: poll, telemetry, auto, per-array overrides, arrays below
// 10.5, a stream that stopped (fallback), a refill, and a stream that does
// not reach back to the last stored interval.
func TestTelemetryPlan(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	hub := NewTelemetry("")
	push := func(arr string, ts time.Time, recv time.Time) {
		r := otlp.Resource{Attrs: map[string]string{"powermax.array.id": arr}, Metrics: []otlp.Metric{{Name: "powermax.storage_group.response_time",
			Points: []otlp.DataPoint{{Attrs: map[string]string{"storage_group.id": "SG"}, Time: ts.UnixNano(), Value: 1}}}}}
		if _, err := hub.Ingest(otlp.EncodeProto([]otlp.Resource{r}), "", recv); err != nil {
			t.Fatal(err)
		}
	}
	for _, a := range []string{"000197900001", "000197900002", "000197900003"} {
		push(a, now.Add(-20*time.Minute), now.Add(-19*time.Minute))
		push(a, now.Add(-15*time.Minute), now.Add(-14*time.Minute))
	}
	for _, a := range []string{"000197900001", "000197900003"} {
		push(a, now.Add(-10*time.Minute), now.Add(-9*time.Minute))
		push(a, now.Add(-5*time.Minute), now.Add(-4*time.Minute))
	}
	// 002 stopped 14 minutes ago (step 5 min: over 2 intervals).

	mk := func(mode string, over map[string]string, ucode string, last time.Time) *Collector {
		src := testSource("http://127.0.0.1:1")
		src.Unisphere.PerfSource, src.Unisphere.PerfSourceArrays = mode, over
		c, err := New(src, nil)
		if err != nil {
			t.Fatal(err)
		}
		col := NewCollector(c)
		col.Tel = hub
		for _, a := range []string{"000197900001", "000197900002", "000197900003", "000197900009"} {
			col.info[a] = ArrayInfo{Ucode: ucode}
			col.lastEnd[a+"/StorageGroup"] = last
		}
		return col
	}
	stored := now.Add(-10 * time.Minute)
	for _, tc := range []struct {
		name    string
		col     *Collector
		array   string
		refill  bool
		via     int
		problem string
	}{
		{"poll is the default", mk("", nil, "6079.1", stored), "000197900001", false, ViaPoll, ""},
		{"telemetry, streaming", mk("telemetry", nil, "6079.1", stored), "000197900001", false, ViaTelemetry, ""},
		{"auto, streaming", mk("auto", nil, "6079.1", stored), "000197900001", false, ViaTelemetry, ""},
		{"override to poll", mk("telemetry", map[string]string{"197900001": "poll"}, "6079.1", stored), "000197900001", false, ViaPoll, ""},
		{"override to telemetry", mk("poll", map[string]string{"000197900001": "telemetry"}, "6079.1", stored), "000197900001", false, ViaTelemetry, ""},
		{"below 10.5 always polls", mk("telemetry", nil, "5978.711.711", stored), "000197900001", false, ViaPoll, ""},
		{"stream stopped: fallback", mk("telemetry", nil, "6079.1", stored), "000197900002", false, ViaFallback, "over 2 intervals"},
		{"auto, stream stopped: fallback", mk("auto", nil, "6079.1", stored), "000197900002", false, ViaFallback, ""},
		{"telemetry, never seen", mk("telemetry", nil, "6079.1", stored), "000197900009", false, ViaWaiting, "no telemetry received"},
		{"auto, never seen: plain poll", mk("auto", nil, "6079.1", stored), "000197900009", false, ViaPoll, ""},
		{"refill polls", mk("telemetry", nil, "6079.1", stored), "000197900003", true, ViaPoll, ""},
		{"stream starts after the last stored interval", mk("telemetry", nil, "6079.1", now.Add(-time.Hour)), "000197900003", false, ViaWaiting, "close the gap"},
		{"nothing stored yet", mk("telemetry", nil, "6079.1", time.Time{}), "000197900003", false, ViaWaiting, ""},
	} {
		p := tc.col.telemetryPlan(tc.array, now, tc.refill)
		if p.via != tc.via || !strings.Contains(p.why, tc.problem) {
			t.Errorf("%s: via %d (%s), want %d with %q", tc.name, p.via, p.why, tc.via, tc.problem)
		}
		if p.via == ViaTelemetry && p.pre["StorageGroup"].Instances() != 1 {
			t.Errorf("%s: stream rows %+v", tc.name, p.pre)
		}
	}
	// No receiver at all: telemetry asked for, polled, and said so.
	col := mk("telemetry", nil, "6079.1", stored)
	col.Tel = nil
	if p := col.telemetryPlan("000197900001", now, false); p.via != ViaWaiting || !strings.Contains(p.why, "receiver") {
		t.Errorf("no receiver: %+v", p)
	}
}

// One collector polls, one takes the arrays' stream: the same series, the
// same source times, the same values, and no performance-category calls on
// the streaming cycle. Then the stream stops: the next cycle polls again.
func TestTelemetryEqualsPoll(t *testing.T) {
	if testing.Short() {
		t.Skip("two collectors against sansim")
	}
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	poll := sim.New(sim.Small, 1)
	poll.UniVersion = "10.5"
	_, cPoll, rPoll := simCollector(t, poll, nil)

	e := sim.New(sim.Small, 1)
	e.UniVersion = "10.5"
	col, cnt, rTel, cycle := simTelCollector(t, e)
	now := time.Now()
	if p := col.c.PerfPath(col.arrays[0]); p != "telemetry (10.5 stream)" {
		t.Errorf("path %q", p)
	}
	perfCat := 0
	for k, n := range cnt.n {
		if strings.Contains(k, "performance-categories/") { // per category; the bare path is the devices' bulk read
			perfCat += n
		}
	}
	if perfCat != 0 {
		t.Errorf("streaming cycle still asked %d performance-category calls: %v", perfCat, cnt.n)
	}
	t.Logf("steady cycle performance calls: poll (bulk) %d, telemetry %d (devices and FPIN stay on REST); all calls %d vs %d",
		cPoll.total(isPerf), cnt.total(isPerf), cPoll.total(nil), cnt.total(nil))
	if cnt.total(isPerf) >= cPoll.total(isPerf) {
		t.Errorf("telemetry made %d performance calls, poll %d", cnt.total(isPerf), cPoll.total(isPerf))
	}
	a, b := samplesOf(rPoll), samplesOf(rTel)
	common, diff := 0, 0
	for k, ts := range a {
		bt, ok := b[k]
		if !ok {
			t.Errorf("only polling wrote %s", k)
			continue
		}
		for tm, v := range ts {
			w, ok := bt[tm]
			if !ok {
				continue
			}
			common++
			if math.Abs(v-w) > 1e-9*math.Max(1, math.Abs(v)) {
				if diff++; diff < 5 {
					t.Errorf("%s at %d: poll %v, telemetry %v", k, tm, v, w)
				}
			}
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			t.Errorf("only telemetry wrote %s", k)
		}
	}
	if common < len(a) {
		t.Errorf("only %d common samples over %d series", common, len(a))
	}

	// The stream stops: 11 minutes later nothing came; the cycle polls.
	cnt.reset()
	r := cycle(now.Add(11 * time.Minute))
	if cnt.total(func(k string) bool { return strings.Contains(k, "performance-categories") }) == 0 {
		t.Errorf("stream stopped but no REST performance read: %v", cnt.n)
	}
	fell := false
	for _, s := range r.State {
		if s.Name == PerfSourceMetric && s.Value == ViaFallback {
			fell = true
		}
	}
	if !fell {
		t.Error("no fallback state written")
	}
}

// simTelCollector runs two cycles (inventory, then a steady one) of a
// collector set to telemetry against sansim's Unisphere 0, its arrays'
// pushes fed to the hub before each (an hour of history first, so the
// stream reaches back to what the first cycle stores). cycle runs one more.
func simTelCollector(t *testing.T, e *sim.Estate) (*Collector, *counting, []Result, func(time.Time) Result) {
	t.Helper()
	cnt := &counting{h: e.Unisphere(0)}
	srv := httptest.NewServer(cnt)
	t.Cleanup(srv.Close)
	src := testSource(srv.URL)
	src.Name = "u4p-105"
	src.Unisphere.Categories = []string{"StorageGroup", "FEPort", "SRP", "FEDirector"}
	src.Unisphere.DeviceMetrics = true
	src.Unisphere.DeviceRange = 200
	src.Unisphere.PerfSource = config.PerfTelemetry
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	col.Tel = NewTelemetry("")
	feed := func(hours int, recv time.Time) {
		for _, a := range e.TelemetryArrays() {
			if a%e.Scale.Unispheres != 0 {
				continue
			}
			rs, err := e.OTLPArray(context.Background(), a, hours)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := col.Tel.Ingest(otlp.EncodeProto(rs), "application/x-protobuf", recv); err != nil {
				t.Fatal(err)
			}
		}
	}
	cycle := func(now time.Time) Result {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		r, err := col.Cycle(ctx, now)
		if err != nil && !sched.IsPartial(err) {
			t.Fatal(err)
		}
		r.Commit()
		return r
	}
	now := time.Now()
	feed(1, now)
	out := []Result{cycle(now)}
	cnt.reset()
	feed(0, now)
	out = append(out, cycle(now))
	return col, cnt, out, cycle
}

// TestMeterTelemetry: calls of one steady cycle at full scale (5 arrays on
// Unisphere 0): per category (10.1), bulk (10.5) and telemetry (10.5
// stream). The numbers in docs/powermax-telemetry.md and source-load.md.
func TestMeterTelemetry(t *testing.T) {
	if os.Getenv("SANSET_METERTEL") == "" {
		t.Skip("SANSET_METERTEL=1: full-scale estate, one Unisphere")
	}
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	for _, v := range []string{"", "10.5"} {
		e := sim.New(sim.Full, 1)
		e.UniVersion = v
		_, cnt, rs := simCollector(t, e, nil)
		t.Logf("poll, version %q: steady cycle %d calls (%d performance), %d samples", v, cnt.total(nil), cnt.total(isPerf), len(rs[1].Samples))
	}
	e := sim.New(sim.Full, 1)
	e.UniVersion = "10.5"
	_, cnt, rs, _ := simTelCollector(t, e)
	t.Logf("telemetry: steady cycle %d calls (%d performance), %d samples", cnt.total(nil), cnt.total(isPerf), len(rs[1].Samples))
	cnt.mu.Lock()
	for k, n := range cnt.n {
		t.Logf("  %4d %s", n, k)
	}
	cnt.mu.Unlock()
}
