package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// vmstats and groupstats carry the 4-week normals when the store has them,
// and leave them out when it does not.
func TestStatsNormals(t *testing.T) {
	vm := httptest.NewServer(fakeVM{
		"avg_over_time(sanset_vm_write_latency_ms":                                  {{"vc": "vc-a", "vm": "db01", "value": "4"}, {"vc": "vc-a", "vm": "ghost", "value": "9"}},
		"quantile_over_time(0.5, sanset_vm_write_latency_ms":                        {{"vc": "vc-a", "vm": "db01", "value": "1.5"}},
		"quantile_over_time(0.5, sanset_vm_read_latency_ms":                         {{"vc": "vc-a", "vm": "db01", "value": "0.8"}},
		"avg_over_time(sanset_powermax_storage_group_write_response_time":           {{"array": "0786", "id": "SG_A", "value": "3"}},
		"quantile_over_time(0.5, sanset_powermax_storage_group_write_response_time": {{"array": "0786", "id": "SG_A", "value": "0.9"}},
	})
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(fixtureDB(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()

	var vs map[string]*VMStat
	if code := get(t, h, "/api/vmstats?vm=vc-a/db01&vm=vc-a/ghost", &vs); code != 200 {
		t.Fatalf("vmstats code %d", code)
	}
	w := vs["vc-a/db01"]
	if w == nil || w.Write == nil || *w.Write != 4 || w.WriteNormal == nil || *w.WriteNormal != 1.5 || w.ReadNormal == nil || *w.ReadNormal != 0.8 {
		t.Errorf("db01 %+v", w)
	}
	if d := vs["vc-a/ghost"]; d == nil || d.Write == nil || d.WriteNormal != nil || d.ReadNormal != nil {
		t.Errorf("ghost has no normal yet: %+v", d)
	}

	var gs map[string]*VMStat
	if code := get(t, h, "/api/groupstats?g=0786/SG_A&g=0786/SG_B", &gs); code != 200 {
		t.Fatalf("groupstats code %d", code)
	}
	if a := gs["0786/SG_A"]; a == nil || a.Write == nil || *a.Write != 3 || a.WriteNormal == nil || *a.WriteNormal != 0.9 || a.ReadNormal != nil {
		t.Errorf("SG_A %+v", a)
	}
	if b := gs["0786/SG_B"]; b == nil || b.WriteNormal != nil {
		t.Errorf("SG_B %+v", b)
	}
}

// The VM list asks vmstats for the same rows for everyone: one load serves
// the same set in any order and either form (slim or not); an answer with a
// failed read is shown but not kept, so the next ask reads again.
func TestVMStatsShared(t *testing.T) {
	var calls atomic.Int32
	var failRead atomic.Bool
	failRead.Store(true)
	fake := fakeVM{"avg_over_time(sanset_vm_write_latency_ms": {{"vc": "vc-a", "vm": "db01", "value": "4"}}}
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if failRead.Load() && strings.Contains(r.FormValue("query"), "avg_over_time(sanset_vm_read_latency_ms") {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		fake.ServeHTTP(w, r)
	}))
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(fixtureDB(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()
	ask := func(q string) map[string]*VMStat {
		t.Helper()
		var vs map[string]*VMStat
		if code := get(t, h, "/api/vmstats?"+q, &vs); code != 200 {
			t.Fatalf("%s: code %d", q, code)
		}
		return vs
	}
	// A read failed: the write numbers still show, nothing is kept.
	vs := ask("vm=vc-a/db01&vm=vc-a/ghost")
	if w := vs["vc-a/db01"]; w == nil || w.Write == nil || *w.Write != 4 || w.Read != nil {
		t.Fatalf("partial %+v", w)
	}
	first := calls.Load()
	failRead.Store(false)
	ask("vm=vc-a/db01&vm=vc-a/ghost")
	if n := calls.Load(); n == first {
		t.Fatalf("a partial answer was kept")
	}
	loaded := calls.Load()
	vs = ask("vm=vc-a/ghost&vm=vc-a/db01&slim=1")
	if n := calls.Load(); n != loaded {
		t.Errorf("same rows in another order read the store again (%d -> %d reads)", loaded, n)
	}
	if w := vs["vc-a/db01"]; w == nil || w.Write == nil || *w.Write != 4 || len(w.Spark) != 0 || w.WState == "" {
		t.Errorf("cached answer, slim: %+v", w)
	}
	if g := vs["vc-a/ghost"]; g == nil || g.Write != nil {
		t.Errorf("ghost %+v", g)
	}
	ask("vm=vc-a/db01")
	if n := calls.Load(); n == loaded {
		t.Errorf("another set of rows was answered from the cache")
	}
}

// groupstats (every LUN list and OpenShift page, nine reads with two 28-day
// medians) is shared like vmstats: same set in any order from one load, a
// partial answer not kept.
func TestGroupStatsShared(t *testing.T) {
	var calls atomic.Int32
	var failRead atomic.Bool
	failRead.Store(true)
	fake := fakeVM{"avg_over_time(sanset_powermax_storage_group_write_response_time": {{"array": "0786", "id": "SG_A", "value": "3"}}}
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if failRead.Load() && strings.Contains(r.FormValue("query"), "avg_over_time(sanset_powermax_storage_group_read_response_time") {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		fake.ServeHTTP(w, r)
	}))
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(fixtureDB(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()
	ask := func(q string) map[string]*VMStat {
		t.Helper()
		var gs map[string]*VMStat
		if code := get(t, h, "/api/groupstats?"+q, &gs); code != 200 {
			t.Fatalf("%s: code %d", q, code)
		}
		return gs
	}
	gs := ask("g=0786/SG_A&g=0786/SG_B")
	if a := gs["0786/SG_A"]; a == nil || a.Write == nil || *a.Write != 3 || a.Read != nil {
		t.Fatalf("partial %+v", a)
	}
	first := calls.Load()
	failRead.Store(false)
	ask("g=0786/SG_A&g=0786/SG_B")
	if calls.Load() == first {
		t.Fatalf("a partial answer was kept")
	}
	loaded := calls.Load()
	gs = ask("g=0786/SG_B&g=0786/SG_A&slim=1")
	if n := calls.Load(); n != loaded {
		t.Errorf("same groups in another order read the store again (%d -> %d reads)", loaded, n)
	}
	if a := gs["0786/SG_A"]; a == nil || a.Write == nil || *a.Write != 3 || len(a.Spark) != 0 || a.WState == "" {
		t.Errorf("cached answer, slim: %+v", a)
	}
	if b := gs["0786/SG_B"]; b == nil || b.Write != nil {
		t.Errorf("SG_B %+v", b)
	}
	if gs := ask("g=nogroup"); len(gs) != 0 {
		t.Errorf("a key without array/: %v", gs)
	}
	ask("g=0786/SG_A")
	if calls.Load() == loaded {
		t.Errorf("another set of groups was answered from the cache")
	}
}
