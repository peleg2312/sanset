package unisphere

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sched"
	"github.com/peleg2312/sanset/internal/sim"
)

func TestParseAlertIDs(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		want      int
		ok        bool
	}{
		{"pyu4v shape", `{"alertId":["a1","a2"],"num_of_alerts":2}`, 2, true},
		{"bare list", `["a1","a2","a1"]`, 2, true},
		{"objects", `{"alerts":[{"alertId":"x"},{"id":"y"}]}`, 2, true},
		{"count zero", `{"count":0}`, 0, true},
		{"not a list", `{"message":"oops","code":7}`, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ids, ok := parseAlertIDs([]byte(tc.raw))
			if ok != tc.ok || len(ids) != tc.want {
				t.Fatalf("got %v %v", ids, ok)
			}
		})
	}
}

func TestParseAlert(t *testing.T) {
	for _, tc := range []struct {
		name, raw              string
		sev, arr, obj, objType string
		acked, hasTime         bool
	}{
		{"10.1 shape", `{"alertId":"u1","state":"NEW","severity":"CRITICAL","type":"ARRAY","array":"000197900123","object":"FA-2D","object_type":"Director","created_date":"Dec-12-2026 10:01:00","created_date_milliseconds":1797069660000,"description":"Director FA-2D is offline","acknowledged":"No"}`,
			"critical", "000197900123", "FA-2D", "Director", false, true},
		{"acknowledged bool, text time", `{"alertId":"u2","severity":"WARNING","acknowledged":true,"created_date_milliseconds":"1797069660000","description":"SRP_1 is 85% full"}`,
			"warning", "", "", "", true, true},
		{"acknowledged state", `{"alertId":"u3","state":"ACKNOWLEDGED","severity":"FATAL","symmetrixId":"000197900999"}`,
			"fatal", "000197900999", "", "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var m map[string]any
			if err := json.Unmarshal([]byte(tc.raw), &m); err != nil {
				t.Fatal(err)
			}
			a, ok := parseAlert(m)
			if !ok || a.Severity != tc.sev || a.Array != tc.arr || a.Object != tc.obj || a.ObjectType != tc.objType || a.Acked != tc.acked || a.Created.IsZero() == tc.hasTime {
				t.Fatalf("got %+v ok=%v", a, ok)
			}
		})
	}
}

// fakeAlerts serves the alert list and details; filtered lists answer the
// ids created after the filter time.
type fakeAlerts struct {
	alerts   map[string]map[string]any
	calls    atomic.Int32
	details  atomic.Int32
	refuse   bool // 400 on any filter
	missing  bool // 404 on the list
	lastQ    atomic.Value
	openOnly []string // acknowledged=false answer (nil: every id)
}

func (f *fakeAlerts) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.calls.Add(1)
	p := r.URL.Path
	switch {
	case f.missing:
		http.NotFound(w, r)
	case strings.HasSuffix(p, "/system/alert"):
		f.lastQ.Store(r.URL.RawQuery)
		if f.refuse && r.URL.RawQuery != "" {
			http.Error(w, `{"message":"invalid query parameter"}`, http.StatusBadRequest)
			return
		}
		var ids []string
		if r.URL.Query().Get("acknowledged") == "false" && f.openOnly != nil {
			ids = f.openOnly
		} else {
			cut := int64(0)
			if c := r.URL.Query().Get("created_date_milliseconds"); c != "" {
				cut, _ = jsonInt(strings.TrimPrefix(c, ">"))
			}
			for id, a := range f.alerts {
				if ms, _ := a["created_date_milliseconds"].(float64); int64(ms) > cut {
					ids = append(ids, id)
				}
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"alertId": ids})
	case strings.Contains(p, "/system/alert/"):
		f.details.Add(1)
		id := p[strings.LastIndex(p, "/")+1:]
		a, ok := f.alerts[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(a)
	default:
		http.NotFound(w, r)
	}
}

func jsonInt(s string) (int64, error) {
	var n int64
	err := json.Unmarshal([]byte(s), &n)
	return n, err
}

func alertFixture(now time.Time) map[string]map[string]any {
	ms := func(d time.Duration) float64 { return float64(now.Add(-d).UnixMilli()) }
	return map[string]map[string]any{
		"a1": {"alertId": "a1", "severity": "CRITICAL", "state": "NEW", "array": "000197900123", "object": "FA-2D", "object_type": "Director",
			"description": "Director FA-2D is offline", "acknowledged": "No", "created_date_milliseconds": ms(2 * time.Hour)},
		"a2": {"alertId": "a2", "severity": "WARNING", "state": "NEW", "array": "000197900123", "object": "SRP_1", "object_type": "SRP",
			"description": "SRP_1 used capacity above 85%", "acknowledged": "No", "created_date_milliseconds": ms(30 * time.Minute)},
		"a3": {"alertId": "a3", "severity": "INFORMATION", "state": "ACKNOWLEDGED", "array": "000197900123",
			"description": "old", "acknowledged": "Yes", "created_date_milliseconds": ms(48 * time.Hour)},
	}
}

func alertCollector(t *testing.T, f *fakeAlerts) *Collector {
	t.Helper()
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	src := testSource(srv.URL)
	src.Budget.Retries = new(int)
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	return NewCollector(c)
}

func countSeries(s []sampleLike, name string) int {
	n := 0
	for _, x := range s {
		if x.name == name {
			n++
		}
	}
	return n
}

type sampleLike struct{ name, sev string }

func alertNames(t *testing.T, col *Collector, now time.Time, skip bool) []sampleLike {
	var out []sampleLike
	for _, s := range col.alertCycle(context.Background(), now, skip) {
		x := sampleLike{name: s.Name}
		for _, l := range s.Labels {
			if l.Name == "severity" {
				x.sev = l.Value
			}
		}
		out = append(out, x)
	}
	return out
}

func TestAlertCycle(t *testing.T) {
	now := time.Now()
	f := &fakeAlerts{alerts: alertFixture(now)}
	col := alertCollector(t, f)
	s := alertNames(t, col, now, false)
	if countSeries(s, AlertsReadMetric) != 1 || countSeries(s, AlertMetric) != 2 {
		t.Fatalf("first cycle: %+v", s)
	}
	if q, _ := f.lastQ.Load().(string); q != "acknowledged=false" {
		t.Errorf("first list asks the open ones, got %q", q)
	}
	d := f.details.Load()
	// Next cycle: incremental, nothing new: one list call, no detail.
	calls := f.calls.Load()
	s = alertNames(t, col, now.Add(5*time.Minute), false)
	if got := f.calls.Load() - calls; got != 1 || f.details.Load() != d {
		t.Errorf("second cycle: %d calls, %d details (want 1, %d)", got, f.details.Load(), d)
	}
	if q, _ := f.lastQ.Load().(string); !strings.HasPrefix(q, "created_date_milliseconds=%3E") {
		t.Errorf("second list is incremental, got %q", q)
	}
	if countSeries(s, AlertMetric) != 2 {
		t.Errorf("re-emitted: %+v", s)
	}
	// A new alert: one detail call for it only.
	f.alerts["a4"] = map[string]any{"alertId": "a4", "severity": "FATAL", "array": "000197900123", "description": "Drive 3A failed",
		"acknowledged": "No", "created_date_milliseconds": float64(now.Add(time.Minute).UnixMilli())}
	s = alertNames(t, col, now.Add(10*time.Minute), false)
	if f.details.Load() != d+1 || countSeries(s, AlertMetric) != 3 {
		t.Errorf("new alert: %d details, %+v", f.details.Load()-d, s)
	}
	// Busy server: no call, last values re-emitted.
	calls = f.calls.Load()
	s = alertNames(t, col, now.Add(15*time.Minute), true)
	if f.calls.Load() != calls || countSeries(s, AlertMetric) != 3 {
		t.Errorf("skip: %d calls, %+v", f.calls.Load()-calls, s)
	}
	// The hourly recount drops the acknowledged ones.
	f.openOnly = []string{"a4"}
	s = alertNames(t, col, now.Add(70*time.Minute), false)
	if countSeries(s, AlertMetric) != 1 || countSeries(s, AlertsOpenMetric) != 1 {
		t.Errorf("recount: %+v", s)
	}
}

func TestAlertCycleNotHere(t *testing.T) {
	f := &fakeAlerts{missing: true}
	col := alertCollector(t, f)
	if s := alertNames(t, col, time.Now(), false); len(s) != 0 {
		t.Fatalf("not here: %+v", s)
	}
	calls := f.calls.Load()
	alertNames(t, col, time.Now().Add(5*time.Minute), false)
	if f.calls.Load() != calls {
		t.Error("asked again within the hour")
	}
}

func TestAlertCycleFilterRefused(t *testing.T) {
	now := time.Now()
	f := &fakeAlerts{alerts: alertFixture(now), refuse: true}
	col := alertCollector(t, f)
	s := alertNames(t, col, now, false)
	if countSeries(s, AlertMetric) != 2 {
		t.Fatalf("unfiltered: %+v", s)
	}
	d := f.details.Load()
	alertNames(t, col, now.Add(5*time.Minute), false)
	if f.details.Load() != d {
		t.Error("known ids read again")
	}
}

func TestParseSRPEfficiency(t *testing.T) {
	for _, tc := range []struct {
		name, raw     string
		drr, snapUsed float64 // 0 = not read
		alloc         bool
	}{
		{"10.x", `{"srpId":"SRP_1","srp_capacity":{"usable_used_tb":100,"usable_total_tb":200,"subscribed_total_tb":300,"subscribed_allocated_tb":150,"snapshot_modified_tb":2,"snapshot_total_tb":20,"effective_used_capacity_percent":61},
			"srp_efficiency":{"data_reduction_ratio_to_one":2.4,"overall_efficiency_ratio_to_one":"6.1","data_reduction_enabled_percent":90}}`, 2.4, 2 * tb, true},
		{"ratio text", `{"srp_efficiency":{"data_reduction_ratio_to_one":"3.1:1"}}`, 3.1, 0, false},
		{"older gb keys", `{"total_usable_cap_gb":1024,"total_snapshot_allocated_cap_gb":"512","compression_ratio_to_one":1.8}`, 1.8, 512 * gb, false},
		{"not read", `{"srp_capacity":{"usable_used_tb":1},"srp_efficiency":{"data_reduction_ratio_to_one":"N/A"}}`, 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var obj map[string]json.RawMessage
			if err := json.Unmarshal([]byte(tc.raw), &obj); err != nil {
				t.Fatal(err)
			}
			e := parseSRP("SRP_1", obj).Eff
			if (e.DRR == nil) != (tc.drr == 0) || e.DRR != nil && *e.DRR != tc.drr {
				t.Errorf("drr %v", e.DRR)
			}
			if (e.SnapUsed == nil) != (tc.snapUsed == 0) || e.SnapUsed != nil && *e.SnapUsed != tc.snapUsed {
				t.Errorf("snap %v", e.SnapUsed)
			}
			if (e.Allocated != nil) != tc.alloc {
				t.Errorf("alloc %v", e.Allocated)
			}
		})
	}
}

// Against sansim: server 0 has a failed director, among others; the SRP
// answer carries the efficiency keys.
func TestAlertsAndSRPSim(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	e := sim.New(sim.Small, 1)
	srv := httptest.NewServer(e.Unisphere(0))
	defer srv.Close()
	src := testSource(srv.URL)
	src.Unisphere.Categories = []string{"StorageGroup"}
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	r, err := col.Cycle(context.Background(), time.Now())
	if err != nil && !sched.IsPartial(err) {
		t.Fatal(err)
	}
	var dir, drr bool
	for _, s := range r.State {
		for _, l := range s.Labels {
			dir = dir || s.Name == AlertMetric && l.Name == "object" && l.Value == "FA-2D"
		}
		drr = drr || s.Name == SRPDRRMetric && s.Value >= 1
	}
	if !dir || !drr {
		t.Errorf("director alert %v, DRR %v", dir, drr)
	}
}
