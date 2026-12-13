package api

import (
	"context"
	"math"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

func decayM(id string) decayMeasure {
	for _, m := range decayMeasures {
		if m.ID == id {
			return m
		}
	}
	panic(id)
}

func TestJudgeDecay(t *testing.T) {
	nan := math.NaN()
	lat := decayM("sg_lat") // MinAbs 0.3 ms, MinRel 1.3, Floor 0.3
	pool := decayM("pool_growth")
	for _, c := range []struct {
		name   string
		m      decayMeasure
		p      []float64
		worse  bool
		steady bool
		ratio  float64
	}{
		{"steady creep", lat, []float64{1, 1.2, 1.4, 1.6, 1.8}, true, true, 1.8},
		{"flat", lat, []float64{1, 1.02, 0.98, 1.01, 1}, false, false, 0},
		{"noise under the absolute floor", lat, []float64{0.1, 0.12, 0.15, 0.18, 0.2}, false, false, 0},
		{"big absolute, small relative", lat, []float64{10, 10.5, 11, 11.5, 12}, false, false, 0},
		{"one bad week only (the anomaly page's job)", lat, []float64{1, 1, 1, 1, 2}, false, false, 0},
		{"better", lat, []float64{2, 1.8, 1.6, 1.4, 1.2}, false, false, 0},
		{"two steps up, not steady", lat, []float64{1, 1.5, 1.5, 1.5, 1.6}, true, false, 1.6},
		{"one week missing in the middle", lat, []float64{1, nan, 1.4, 1.6, 1.8}, true, true, 1.8},
		{"two weeks missing", lat, []float64{1, nan, nan, 1.6, 1.8}, false, false, 0},
		{"new object: no week 1", lat, []float64{nan, 1, 1.4, 1.6, 1.8}, false, false, 0},
		{"from near zero: floor divides", lat, []float64{0.01, 0.2, 0.4, 0.6, 0.8}, true, true, 2.67},
		// Pools: 6 levels (used %), 5 weekly growths: 0.1 -> 0.9 points a week.
		{"pool growing faster", pool, []float64{50, 50.1, 50.3, 50.7, 51.3, 52.2}, true, true, 9},
		{"pool growing steadily", pool, []float64{50, 51, 52, 53, 54, 55}, false, false, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, ok := judgeDecay(c.m, decayKey{"A", "B"}, c.p)
			if ok != c.worse {
				t.Fatalf("worse = %v, want %v (%+v)", ok, c.worse, r)
			}
			if !ok {
				return
			}
			if r.Steady != c.steady || math.Abs(r.Ratio-c.ratio) > 0.01 {
				t.Errorf("steady %v ratio %v, want %v %v", r.Steady, r.Ratio, c.steady, c.ratio)
			}
			if len(r.Points) != 5 || r.Trend <= 0 {
				t.Errorf("points %d trend %v", len(r.Points), r.Trend)
			}
		})
	}
}

func TestRankDecay(t *testing.T) {
	m := decayM("sg_lat")
	m.Top = 2
	objs := map[decayKey][]float64{
		{"0001", "SG_A"}: {1, 1.2, 1.4, 1.6, 1.8}, // x1.8
		{"0001", "SG_B"}: {1, 1.5, 2, 2.5, 3},     // x3
		{"0002", "SG_C"}: {1, 1.1, 1.2, 1.3, 1.4}, // x1.4
		{"0002", "SG_D"}: {1, 1, 1, 1, 1},
	}
	rows := rankDecay(m, objs)
	if len(rows) != 2 || rows[0].Object != "SG_B" || rows[1].Object != "SG_A" {
		t.Fatalf("rows %+v", rows)
	}
	rep := &DecayReport{Rows: rows}
	if f := filterDecay(rep, "sg", "sg_a", 0, 50); f.Total != 1 || f.Rows[0].Object != "SG_A" {
		t.Errorf("filter: %+v", f)
	}
	if f := filterDecay(rep, "pool", "", 0, 50); f.Total != 0 || f.Rows == nil {
		t.Errorf("kind filter: %+v", f)
	}
	if l := decayLine(rows[0]); !strings.Contains(l, "SG_B (0001)") || !strings.Contains(l, "1 -> 3 ms") {
		t.Errorf("line %q", l)
	}
}

func TestFoldVals(t *testing.T) {
	vs := []float64{5, 1, 3, 2, 4}
	for how, want := range map[string]float64{"max": 5, "sum": 15, "p95": 5} {
		if got := foldVals(vs, how); got != want {
			t.Errorf("%s: %v, want %v", how, got, want)
		}
	}
	if !math.IsNaN(foldVals(nil, "max")) {
		t.Error("empty: want NaN")
	}
}

// TestDemoDecay: on the demo estate the planted creepers are found and the
// flat rest stays out.
func TestDemoDecay(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	dm := &demo.Metrics{E: e, NoBaselines: true}
	vm := httptest.NewServer(dm)
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}
	h := srv.Handler()
	t0 := time.Now()
	var rep DecayReport
	if code := get(t, h, "/api/decay?limit=200", &rep); code != 200 {
		t.Fatalf("decay: %d", code)
	}
	t.Logf("%d rows in %v", rep.Total, time.Since(t0))
	for _, r := range rep.Rows {
		t.Log(decayLine(r))
	}
	if len(rep.Errors) > 0 {
		t.Errorf("errors: %v", rep.Errors)
	}
	if len(rep.Weeks) != 5 {
		t.Errorf("weeks %v", rep.Weeks)
	}
	kinds := map[string]int{}
	measures := map[string]int{}
	for _, r := range rep.Rows {
		kinds[r.Kind]++
		measures[r.Measure]++
		if len(r.Points) != 5 || r.Points[0] == nil || r.Points[4] == nil {
			t.Errorf("%s: points %v", decayLine(r), r.Points)
		}
	}
	for _, k := range []string{"array", "sg", "fe_dir", "pool", "pflex", "ontap", "switch", "esx_cluster"} {
		if kinds[k] == 0 {
			t.Errorf("no %s row: %v", k, kinds)
		}
	}
	// The flat rest: a handful of rows, not hundreds (3 planted groups, each up to 3 measures).
	if measures["sg_lat"] != 3 || rep.Total > 25 {
		t.Errorf("rows by measure %v, total %d", measures, rep.Total)
	}
	var page DecayReport
	if get(t, h, "/api/decay?kind=sg&limit=2", &page); len(page.Rows) != 2 || page.Total != kinds["sg"] {
		t.Errorf("page: %d rows of %d", len(page.Rows), page.Total)
	}
}
