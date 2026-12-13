package api

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// The graphs fold per-volume answers (the browser demo answers unfolded),
// divide ONTAP logical by physical for the reduction, leave unread measures
// out, and give growth from the used series.
func TestCapHistory(t *testing.T) {
	var calls atomic.Int32
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		q := r.FormValue("query")
		start, _ := time.Parse(time.RFC3339, "2000-01-01T00:00:00Z")
		if s := r.FormValue("start"); s != "" {
			var f float64
			fmt.Sscan(s, &f)
			start = time.Unix(int64(f), 0)
		}
		series := func(labels string, f func(d int) float64) string {
			var vals []string
			for d := 0; d < 30; d++ {
				vals = append(vals, fmt.Sprintf(`[%d,"%g"]`, start.Unix()+int64(d)*86400, f(d)))
			}
			return fmt.Sprintf(`{"metric":{%s},"values":[%s]}`, labels, strings.Join(vals, ","))
		}
		var res []string
		switch {
		case strings.Contains(q, "aggr_space_used"):
			res = append(res, series(`"cluster":"c1","aggr":"a1"`, func(d int) float64 { return float64(100+d) * (1 << 40) }))
			res = append(res, series(`"cluster":"c1","aggr":"a2"`, func(int) float64 { return 50 << 40 }))
		case strings.Contains(q, "aggr_space_total"):
			res = append(res, series(`"cluster":"c1","aggr":"a1"`, func(int) float64 { return 300 << 40 }))
			res = append(res, series(`"cluster":"c1","aggr":"a2"`, func(int) float64 { return 100 << 40 }))
		case strings.Contains(q, "volume_size"):
			// Two volumes on a1, unfolded.
			res = append(res, series(`"cluster":"c1","aggr":"a1","svm":"s","volume":"v1"`, func(int) float64 { return 200 << 40 }))
			res = append(res, series(`"cluster":"c1","aggr":"a1","svm":"s","volume":"v2"`, func(int) float64 { return 250 << 40 }))
		case strings.Contains(q, "aggr_logical_used"):
			res = append(res, series(`"cluster":"c1","aggr":"a1"`, func(int) float64 { return 300 }))
		case strings.Contains(q, "aggr_physical_used"):
			res = append(res, series(`"cluster":"c1","aggr":"a1"`, func(int) float64 { return 100 }))
		}
		fmt.Fprintf(w, `{"status":"success","data":{"resultType":"matrix","result":[%s]}}`, strings.Join(res, ","))
	}))
	defer vm.Close()
	h := (&Server{Snaps: &Snapshots{}, Metrics: &VMClient{URL: vm.URL}}).Handler()
	var out capHistResp
	if code := get(t, h, "/api/capacity/history?range=90d&platform=ontap&array=c1", &out); code != 200 {
		t.Fatalf("code %d", code)
	}
	if out.Step != 86400 || len(out.T) != 90 || len(out.Pools) != 2 {
		t.Fatalf("step %d points %d pools %d", out.Step, len(out.T), len(out.Pools))
	}
	a1 := out.Pools[0]
	if a1.Name != "a1" || a1.Series["subscribed"] == nil || a1.Series["drr"] == nil || a1.Series["allocated"] != nil {
		t.Fatalf("a1 measures %v", keys(a1.Series))
	}
	if v := a1.Series["subscribed"][0]; v != 450<<40 {
		t.Errorf("subscribed folded %g TiB, want 450", v/(1<<40))
	}
	if v := a1.Series["drr"][0]; v != 3 {
		t.Errorf("drr %g, want 3", v)
	}
	if math.Abs(a1.PerDay-(1<<40)) > 1e6 || a1.Grew != 29<<40 || a1.Points != 30 {
		t.Errorf("growth per day %g grew %g points %d", a1.PerDay/(1<<40), a1.Grew/(1<<40), a1.Points)
	}
	if out.Pools[1].PerDay != 0 || out.Pools[1].Series["subscribed"] != nil {
		t.Errorf("a2 %+v", out.Pools[1])
	}
	if strings.Join(out.Measures, ",") != "used,total,subscribed,snapshot,drr" && strings.Join(out.Measures, ",") != "used,total,subscribed,drr" {
		t.Errorf("measures %v", out.Measures)
	}
	n := calls.Load()
	get(t, h, "/api/capacity/history?range=90d&platform=ontap&array=c1", &out)
	if calls.Load() != n {
		t.Error("second request was not served from cache")
	}
	// The systems view: used and size only.
	calls.Store(0)
	if code := get(t, h, "/api/capacity/history?range=1y", &out); code != 200 || len(out.T) != 365 || calls.Load() != int32(2*len(capHistOrder)) {
		t.Fatalf("all: code %d points %d calls %d", code, len(out.T), calls.Load())
	}
	if code := get(t, h, "/api/capacity/history?platform=bogus", &out); code != 400 {
		t.Errorf("bogus platform: %d", code)
	}
}

func keys[V any](m map[string]V) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// On the demo estate every platform with pools draws, at every range.
func TestDemoCapHistory(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 2, Hosts: 60, VMs: 600})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	vm := httptest.NewServer(&demo.Metrics{E: e, NoBaselines: true})
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()
	var all capHistResp
	if code := get(t, h, "/api/capacity/history?range=90d", &all); code != 200 || len(all.Pools) == 0 {
		t.Fatalf("all: %d, %d pools", code, len(all.Pools))
	}
	plats := map[string]string{}
	for _, p := range all.Pools {
		plats[p.Platform] = p.Array
	}
	for _, plat := range []string{"powermax", "ontap", "powerflex"} {
		arr := plats[plat]
		if arr == "" {
			t.Errorf("no %s pools", plat)
			continue
		}
		for rng := range capRanges {
			var out capHistResp
			if code := get(t, h, "/api/capacity/history?range="+rng+"&platform="+plat+"&array="+arr, &out); code != 200 || len(out.Pools) == 0 {
				t.Errorf("%s %s: %d, %d pools", plat, rng, code, len(out.Pools))
				continue
			}
			for _, p := range out.Pools {
				if p.Array != arr || p.Series["used"] == nil || p.Series["total"] == nil || p.Points < len(out.T)-1 {
					t.Errorf("%s %s %s: measures %v points %d of %d", plat, rng, p.Name, keys(p.Series), p.Points, len(out.T))
				}
			}
			if plat == "powermax" && !strings.Contains(strings.Join(out.Measures, ","), "drr") {
				t.Errorf("powermax %s measures %v", rng, out.Measures)
			}
		}
	}
}
