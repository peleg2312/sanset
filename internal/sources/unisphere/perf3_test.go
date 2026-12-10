package unisphere

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sched"
	"github.com/peleg2312/sanset/internal/sim"
)

// Dell's own clients (gopowermax v2.15.0 types/v100 VolumeResult,
// csm-metrics-powermax v1.12.0) read Volume/metrics nested: one result per
// device, its intervals under volumeResult. SANset read only flat rows: every
// nested answer gave no device numbers and no error (LUN page empty).
func TestVolumeMetricsNested(t *testing.T) {
	ts := float64(1765087500000)
	nested := `[{"volumeId":"002C8","storageGroups":"SG_A,","volumeResult":[{"timestamp":%v,"WriteResponseTime":2.5,"IoRate":40},{"timestamp":%v,"WriteResponseTime":3.5,"IoRate":"41"}]},
	 {"volumeId":"002C9","volumeResult":{"timestamp":%v,"WriteResponseTime":1.0}},
	 {"volumeId":"002CA","volumeResult":[]}]`
	var rows []map[string]any
	if err := json.Unmarshal([]byte(fmt.Sprintf(nested, ts, ts+300000, ts)), &rows); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		start, end string
		want       int
	}{
		{"ranged", "002C0", "002CF", 3},
		{"one device", "002C8", "002C8", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseDeviceRows(rows, tc.start, tc.end)
			if err != nil || len(got) != tc.want {
				t.Fatalf("%d rows %+v %v, want %d", len(got), got, err, tc.want)
			}
			if got[0].Device != "002C8" || got[0].Values["WriteResponseTime"] != 2.5 || got[1].Values["IoRate"] != 41 || got[2].Device != "002C9" {
				t.Fatalf("rows %+v", got)
			}
		})
	}
	// Flat rows (the shape SANset assumed) still read.
	flat := []map[string]any{{"timestamp": ts, "volumeId": "002C8", "IoRate": 1.0}}
	if got, err := parseDeviceRows(flat, "002C0", "002CF"); err != nil || len(got) != 1 {
		t.Fatalf("flat: %+v %v", got, err)
	}
}

// The on-demand device read (LUN page) read only flat rows with a float64
// timestamp: the vendor's nested answer showed an empty chart.
func TestDeviceLatencyNested(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"id":"q","count":1,"maxPageSize":1000,"resultList":{"from":1,"to":1,"result":[{"volumeId":"002C8","storageGroups":"SG_A",
		 "volumeResult":[{"timestamp":1765087500000,"ResponseTime":1.5,"WriteResponseTime":2.0},{"timestamp":"1765087800000","ResponseTime":"NaN","IoRate":7}]}]}}`)
	}))
	defer srv.Close()
	c, err := New(testSource(srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	pts, err := c.DeviceLatency(context.Background(), "000120000001", "002C8", time.UnixMilli(1765087900000), time.Hour)
	if err != nil || len(pts) != 2 {
		t.Fatalf("%+v %v, want 2 points", pts, err)
	}
	if pts[0].Values["ResponseTime"] != 1.5 || pts[1].Values["IoRate"] != 7 || len(pts[1].Values) != 1 {
		t.Fatalf("points %+v", pts)
	}
}

// PyU4V 10.2 performance_category_map: FEPort sends IOs and MBs (it has no
// HostIOs/HostMBs). Traffic is stored as host_ios/host_mbs, ResponseTime too (per-port latency).
func TestFEPortRealMetricNames(t *testing.T) {
	body := `{"id":"FEPort","metric_instances":[{"id":"FA-1D:4","metrics":[{"Timestamp":1765087500000,"PercentBusy":12.5,"IOs":900,"MBs":"35.5","ResponseTime":0.4}]}]}`
	m := CategoryMetrics{keep: keepDecode("FEPort")}
	if err := m.DecodeStream(strings.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	samples, _ := toSamples("u1", "000120000001", "FEPort", m, time.Time{})
	for _, s := range samples {
		got[s.Name] = s.Value
	}
	want := map[string]float64{"sanset_powermax_fe_port_percent_busy": 12.5, "sanset_powermax_fe_port_host_ios": 900, "sanset_powermax_fe_port_host_mbs": 35.5, "sanset_powermax_fe_port_response_time": 0.4}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v (all: %v)", k, got[k], v, got)
		}
	}
}

// An instance id sent as a number (an RDF group 10) failed the whole answer.
func TestNumericInstanceID(t *testing.T) {
	body := `{"id":"RDFS","metric_instances":[{"id":10,"metrics":[{"Timestamp":1765087500000,"ResponseTime":0.6}]},{"id":"11","metrics":[]}]}`
	for _, cat := range []string{"RDFS", "StorageGroup"} { // plain decode, field-filtered decode
		m := CategoryMetrics{keep: keepDecode(cat)}
		if err := m.DecodeStream(strings.NewReader(body)); err != nil || m.Instances() != 2 || m.MetricInstances[0].ID != "10" || m.MetricInstances[1].ID != "11" {
			t.Fatalf("%s: %+v %v", cat, m.MetricInstances, err)
		}
	}
}

// Site bug 2026-12-09, the stuck case: on a large array even the newest
// interval with metric_type=All (134 StorageGroup metrics) timed out, every
// cycle, forever. Now that key asks the KPI metrics only (26, all SANset
// needs but allocated capacity) and the cycle is clean again.
func TestSlowAllFallsBackToKPI(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	shrinkTimeouts(t)
	inner := fakeUnisphere(t, "version.json")
	defer inner.Close()
	u, _ := url.Parse(inner.URL)
	proxy := httputil.NewSingleHostReverseProxy(u)
	var mu sync.Mutex
	var asked []string
	var srcNow time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/performance-categories/StorageGroup") {
			proxy.ServeHTTP(w, r)
			return
		}
		all := r.URL.Query().Get("metric_type") == "All"
		mu.Lock()
		asked = append(asked, fmt.Sprintf("all=%v %s", all, r.URL.Query().Get("filter")))
		now := srcNow
		mu.Unlock()
		if all {
			select { // every metric of every group: never in time
			case <-time.After(5 * time.Second):
			case <-r.Context().Done():
				return
			}
		}
		ts := now.Add(-time.Minute).Truncate(5 * time.Minute).UnixMilli()
		fmt.Fprintf(w, `{"id":"StorageGroup","metric_instances":[{"id":"SG_APP01","metrics":[{"Timestamp":%d,"HostIOs":5,"ResponseTime":0.5}]},{"id":"SG_DB01","metrics":[{"Timestamp":%d,"HostIOs":6}]}]}`, ts, ts)
	}))
	defer srv.Close()
	src := testSource(srv.URL)
	src.Budget.Retries = new(int)
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	now := time.UnixMilli(1765087560000)
	var errs []error
	for i := range 3 {
		at := now.Add(time.Duration(i) * 5 * time.Minute)
		mu.Lock()
		srcNow, asked = at, nil
		mu.Unlock()
		r, err, took := cycle(col, at, 3*time.Second)
		r.Commit()
		mu.Lock()
		t.Logf("cycle %d: asked %q took %v err %v", i+1, asked, took.Round(10*time.Millisecond), err)
		mu.Unlock()
		errs = append(errs, err)
		if i == 0 && (err == nil || !strings.Contains(err.Error(), "KPI metrics only")) {
			t.Errorf("cycle 1: err %v, want the timed-out read to say the next asks KPI metrics only", err)
		}
		if i > 0 {
			n := 0
			for _, s := range r.Samples {
				if s.Name == "sanset_powermax_storage_group_host_ios" {
					n++
				}
			}
			if err != nil || n == 0 {
				t.Errorf("cycle %d: err %v, %d storage group samples; want clean with numbers", i+1, err, n)
			}
		}
	}
}

func TestPerfRegistration(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	for _, tc := range []struct {
		name, details, reg string
		want, known        bool
	}{
		{"details registered", `{"registrationDetailsInfo":[{"symmetrixId":"000120000001","realtime":false,"diagnostic":true}]}`, "", true, true},
		{"details not registered", `{"registrationDetailsInfo":[{"symmetrixId":"000120000001","diagnostic":"false"}]}`, "", false, true},
		{"only registration", "", `{"isRegistered": false}`, false, true},
		{"nothing", "", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var b string
				switch {
				case strings.HasPrefix(r.URL.Path, "/univmax/restapi/performance/Array/registrationdetails/"):
					b = tc.details
				case strings.HasPrefix(r.URL.Path, "/univmax/restapi/performance/Array/registration/"):
					b = tc.reg
				}
				if b == "" {
					http.NotFound(w, r)
					return
				}
				w.Write([]byte(b))
			}))
			defer srv.Close()
			src := testSource(srv.URL)
			src.Budget.Retries = new(int)
			c, _ := New(src, nil)
			reg, known, _ := c.PerfRegistration(context.Background(), "000120000001")
			if reg != tc.want || known != tc.known {
				t.Fatalf("reg %v known %v, want %v %v", reg, known, tc.want, tc.known)
			}
			if tc.known && !tc.want {
				col := NewCollector(c)
				col.checkRegistration(context.Background(), "000120000001", time.Now())
				ctr := metrics.Self.GetOrCreateCounter(fmt.Sprintf(`sanset_source_problems_total{source=%q,instance=%q,kind="array_not_registered"}`, config.TypeUnisphere, src.Name))
				before := ctr.Get()
				col.checkRegistration(context.Background(), "000120000001", time.Now().Add(time.Minute)) // within the hour: not asked again
				if before == 0 || ctr.Get() != before {
					t.Errorf("no plain problem line for the unregistered array")
				}
			}
		})
	}
}

// End to end against sansim's third-pass modes: the real collector cycle
// stores the numbers the LUN, port and array pages read.
func TestCycleSimPerf3(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	count := func(r Result, name string) int {
		n := 0
		for _, s := range r.Samples {
			if s.Name == name {
				n++
			}
		}
		return n
	}
	for _, tc := range []struct {
		mode  string
		check func(t *testing.T, e *sim.Estate, r Result, err error)
	}{
		{sim.FaultUniVolumeNested, func(t *testing.T, e *sim.Estate, r Result, err error) {
			if n := count(r, "sanset_powermax_device_write_response_time"); n == 0 {
				t.Errorf("no device latency from the nested Volume answer (err %v)", err)
			}
		}},
		{sim.FaultUniFEPortNames, func(t *testing.T, e *sim.Estate, r Result, err error) {
			if count(r, "sanset_powermax_fe_port_host_ios") == 0 || count(r, "sanset_powermax_fe_port_host_mbs") == 0 {
				t.Errorf("no FE port traffic from IOs/MBs")
			}
		}},
		{sim.FaultUniNumericIDs, func(t *testing.T, e *sim.Estate, r Result, err error) {
			if count(r, "sanset_powermax_rdfs_response_time") == 0 {
				t.Errorf("no RDFS numbers with numeric group ids (err %v)", err)
			}
		}},
		{sim.FaultUniNotRegistered, func(t *testing.T, e *sim.Estate, r Result, err error) {
			if err == nil || !sched.IsPartial(err) || !strings.Contains(err.Error(), "not registered for performance") {
				t.Errorf("err %v, want partial saying the array is not registered", err)
			}
		}},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			e := sim.New(sim.Small, 1)
			if err := e.SetFaults(tc.mode); err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(e.Unisphere(0))
			defer srv.Close()
			src := testSource(srv.URL)
			src.Budget.Retries = new(int)
			src.Unisphere.Categories = []string{"StorageGroup", "FEPort", "RDFS"}
			src.Unisphere.DeviceMetrics = true
			c, err := New(src, nil)
			if err != nil {
				t.Fatal(err)
			}
			col := NewCollector(c)
			r, err := col.Cycle(context.Background(), time.Now())
			if err != nil && !sched.IsPartial(err) {
				t.Fatalf("cycle: %v", err)
			}
			if count(r, "sanset_powermax_storage_group_host_ios") == 0 {
				t.Fatal("no storage group samples at all")
			}
			tc.check(t, e, r, err)
		})
	}
}

// sansim unisphere-slow-all through the collector: the first cycle times
// out on metric_type=All, the next ones read the KPI answer, clean.
func TestCycleSimSlowAll(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	shrinkTimeouts(t)
	defer func(d time.Duration) { sim.UniSlowAll = d }(sim.UniSlowAll)
	sim.UniSlowAll = 10 * time.Second
	e := sim.New(sim.Small, 1)
	if err := e.SetFaults(sim.FaultUniSlowAll); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(e.Unisphere(0))
	defer srv.Close()
	src := testSource(srv.URL)
	src.Budget.Retries = new(int)
	src.Unisphere.Categories = []string{"StorageGroup"}
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	var errs []error
	for i := range 3 {
		r, err, took := cycle(col, time.Now(), 3*time.Second)
		r.Commit()
		t.Logf("cycle %d: %v err %v", i+1, took.Round(10*time.Millisecond), err)
		errs = append(errs, err)
	}
	if errs[1] != nil || errs[2] != nil {
		t.Errorf("cycles 2 and 3 not clean: %v", errs)
	}
}

// sanset probe against an array that is not registered says so plainly.
func TestProbeSimNotRegistered(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	e := sim.New(sim.Small, 1)
	if err := e.SetFaults(sim.FaultUniNotRegistered); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(e.Unisphere(0))
	defer srv.Close()
	src := testSource(srv.URL)
	src.Unisphere.Categories = []string{"StorageGroup"}
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	rep := c.Probe(context.Background(), time.Now())
	n := 0
	for _, ch := range rep.Checks {
		if strings.Contains(ch.Detail, "not registered for performance") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d probe lines say an array is not registered, want 1: %+v", n, rep.Checks)
	}
}
