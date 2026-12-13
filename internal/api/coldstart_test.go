package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// An answer built from an empty array window is fresh for cacheThinTTL only
// and never served stale: the next request after that waits for the rebuild.
// Others keep the normal minute and stale-while-refresh.
func TestCacheThinAnswer(t *testing.T) {
	tests := []struct {
		name string
		thin bool
		age  time.Duration
		want int
	}{
		{"thin, young: kept", true, cacheThinTTL / 2, 1},
		{"thin, past its short ttl: rebuilt before answering", true, cacheThinTTL + time.Second, 2},
		{"full, past the thin ttl: kept", false, cacheThinTTL + time.Second, 1},
		{"full, past the minute: stale served while it refreshes", false, cacheTTL + time.Second, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var c cache[int]
			c.setThin(func(v int) bool { return v == 1 && tt.thin })
			c.get("k", func() (int, error) { return 1, nil })
			ageEntry(&c, "k", tt.age)
			v, err := c.get("k", func() (int, error) { return 2, nil })
			if err != nil || v != tt.want {
				t.Errorf("get = %d, %v; want %d", v, err, tt.want)
			}
		})
	}
	// Once the rebuilt answer is full, it keeps the normal minute.
	var c cache[int]
	c.setThin(func(v int) bool { return v == 1 })
	c.get("k", func() (int, error) { return 1, nil })
	ageEntry(&c, "k", cacheThinTTL+time.Second)
	c.get("k", func() (int, error) { return 2, nil })
	ageEntry(&c, "k", cacheThinTTL+time.Second)
	if v, _ := c.get("k", func() (int, error) { return 3, nil }); v != 2 {
		t.Errorf("full answer replaced after %s: %d", cacheThinTTL, v)
	}
}

// arrayQuery: the array platforms' series (PowerMax, PowerFlex, Harvest).
func arrayQuery(q string) bool {
	for _, p := range []string{"sanset_powermax_", "sanset_powerflex_", "lun_", "volume_", "aggr_", "node_", "fcp_", "lif_"} {
		if strings.Contains(q, p) {
			return true
		}
	}
	return false
}

// coldMetrics answers like the demo's VictoriaMetrics, except that while cold
// is set no array series exist yet (the first minutes after a start).
type coldMetrics struct {
	m    *demo.Metrics
	cold atomic.Bool
}

func (c *coldMetrics) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if c.cold.Load() && arrayQuery(r.FormValue("query")) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"success","data":{"resultType":"matrix","result":[]}}`))
		return
	}
	c.m.ServeHTTP(w, r)
}

// TestColdStartNotMeasured: before the first array pull, Home's estate says
// the arrays are not read yet (not "0 slow"), a VM's array steps are "not
// measured" (ArrayUnread), and once the numbers land both answers update
// within the short thin ttl, not minutes later.
func TestColdStartNotMeasured(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	cm := &coldMetrics{m: &demo.Metrics{E: e, NoBaselines: true}}
	cm.cold.Store(true)
	vm := httptest.NewServer(cm)
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}
	h := srv.Handler()

	var est Estate
	if code := get(t, h, "/api/estate", &est); code != 200 {
		t.Fatalf("estate: %d", code)
	}
	if !est.ArraysUnread || len(est.ArraysNotIn) == 0 || len(est.Arrays) != 0 {
		t.Fatalf("cold estate: ArraysUnread %v, %d arrays", est.ArraysUnread, len(est.Arrays))
	}
	// A VM whose LUNs are on a PowerMax (its storage group step is listed).
	ref, err := snaps.Acquire()
	if err != nil {
		t.Fatal(err)
	}
	dmap, err := ref.Snap.DeviceMap(context.Background())
	ref.Release()
	if err != nil {
		t.Fatal(err)
	}
	var vc, name string
	for _, v := range dmap.VMs {
		if len(v.LUNs) > 0 && dmap.LUNs[v.LUNs[0]].Array != "" {
			vc, name = v.VC, v.Name
			break
		}
	}
	if name == "" {
		t.Fatal("no VM on a PowerMax in the demo")
	}
	path := "/api/vms/" + vc + "/" + name + "/diagnosis"
	var d Diagnosis
	if code := get(t, h, path, &d); code != 200 {
		t.Fatalf("diagnosis %d", code)
	}
	if !d.ArrayUnread {
		t.Fatalf("cold diagnosis: ArrayUnread false; verdict %+v", d.Verdict)
	}
	for _, hp := range d.Hops {
		if hp.Key == "group" && hp.Status != "nodata" {
			t.Errorf("cold storage group step %q, want nodata", hp.Status)
		}
	}
	if strings.Contains(d.Verdict.Title, "reads no array") {
		t.Errorf("cold verdict says the array is not read at all: %q", d.Verdict.Title)
	}

	// The first array pull lands. Past the thin ttl (no wall-clock wait: the
	// entries are aged), the next request already has the array's numbers.
	cm.cold.Store(false)
	sha, _ := snaps.Info()
	ageEntry(&srv.diagCache, sha+"|"+vc+"/"+name, cacheThinTTL+time.Second)
	ageEntry(&srv.estateCache, "estate|"+srv.freshSig(), cacheThinTTL+time.Second)
	d = Diagnosis{}
	get(t, h, path, &d)
	if d.ArrayUnread || !hopsRead(&d, arrayHops...) {
		t.Errorf("after the first array pull: ArrayUnread %v, verdict %+v", d.ArrayUnread, d.Verdict)
	}
	est = Estate{}
	get(t, h, "/api/estate", &est)
	if est.ArraysUnread || len(est.ArraysNotIn) > 0 || len(est.Arrays) == 0 {
		t.Errorf("after the first array pull: ArraysUnread %v, %d arrays", est.ArraysUnread, len(est.Arrays))
	}
}

// A slow VM whose array steps are listed but not read yet: "not measured
// yet", not "SANset reads no array"; with no array step at all it is still
// the latter.
func TestVerdictArrayNotMeasuredYet(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	group := DiagHop{Key: "group", Layer: "PowerMax storage group", Items: []DiagItem{{Name: "SG1", Status: "nodata", Checks: []Check{{Label: "Write latency", State: "nodata"}}}}}
	vmHop := DiagHop{Key: "vm", Layer: "VM and ESXi host", Items: []DiagItem{{Name: "vm", Status: "ok", Checks: []Check{{Label: "Write latency", Now: f(30), State: "ok"}, {Label: "Read latency", State: "nodata"}, {Label: "IOPS", State: "nodata"}, {Label: "Added before the array", State: "nodata"}}}}}
	for _, c := range []struct {
		name   string
		hops   []DiagHop
		unread bool
		title  string
	}{
		{"array listed, not read", []DiagHop{vmHop, group}, true, "The VM is slow, but its array's latency is not measured yet"},
		{"no array step", []DiagHop{vmHop}, false, "The VM is slow, but SANset reads no array for its LUNs"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := &Diagnosis{VM: DiagVM{WriteNow: f(30), WriteNormal: f(2), Slow: true}, Hops: c.hops}
			d.ArrayUnread = arrayUnread(d)
			v := diagVerdict(d)
			if d.ArrayUnread != c.unread || v.State != "nodata" || v.Title != c.title {
				t.Errorf("unread %v, verdict %s %q", d.ArrayUnread, v.State, v.Title)
			}
		})
	}
}

// Each array platform the site has must have readings before Storage counts
// as measured; one platform in is not enough.
func TestArraysNotIn(t *testing.T) {
	some := map[string]float64{"a/sg1": 1}
	for _, c := range []struct {
		name  string
		ps    []arrayReadings
		notIn []string
		all   bool
	}{
		{"cold: nothing in", []arrayReadings{{"PowerMax", true, nil}, {"PowerFlex", true, nil}, {"NetApp", true, nil}}, []string{"PowerMax", "PowerFlex", "NetApp"}, true},
		{"NetApp in first", []arrayReadings{{"PowerMax", true, nil}, {"PowerFlex", true, nil}, {"NetApp", true, some}}, []string{"PowerMax", "PowerFlex"}, false},
		{"all in", []arrayReadings{{"PowerMax", true, some}, {"PowerFlex", false, nil}}, nil, false},
		{"no arrays at all", []arrayReadings{{"PowerMax", false, nil}}, nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			notIn, all := arraysNotIn(c.ps)
			if !slices.Equal(notIn, c.notIn) || all != c.all {
				t.Errorf("got %v %v, want %v %v", notIn, all, c.notIn, c.all)
			}
		})
	}
}
