package api

import (
	"context"
	"fmt"
	"math"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestAnomalyScore(t *testing.T) {
	th := config.DefaultThresholds
	for _, tc := range []struct {
		name            string
		now, mean, std  float64
		off             bool
		scoreMin, scMax float64
	}{
		{"normal", 2, 2, 0.5, false, -0.1, 0.1},
		{"far above, over the floor", 12, 2, 0.5, true, 9, 99},
		{"far above in Z but under the slow floor", 1.5, 0.3, 0.02, false, 1, 1},
		{"noisy object: 2x is not enough when the spread is wide", 8, 4, 3, false, 1, 1.4},
		{"flat object: the band is at least slow_ratio x normal", 7.5, 4, 0.01, false, 2, 3},
		{"flat object past 2x", 8.5, 4, 0.01, true, 3, 4},
		{"below normal", 0.1, 3, 1, false, -3, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, off := anomalyScore(tc.now, tc.mean, tc.std, &th)
			if off != tc.off || s < tc.scoreMin || s > tc.scMax {
				t.Fatalf("score %.2f off %v, want %v in [%g, %g]", s, off, tc.off, tc.scoreMin, tc.scMax)
			}
			if hi := bandHigh(tc.mean, tc.std, &th); off != (tc.now > hi && tc.now >= th.SlowMs) {
				t.Fatalf("band %.2f disagrees with off=%v", hi, off)
			}
		})
	}
}

func TestSeason(t *testing.T) {
	for _, tc := range []struct {
		days   float64
		period time.Duration
		need   int
	}{{14, 168 * time.Hour, 2}, {7, 168 * time.Hour, 1}, {21, 168 * time.Hour, 3}, {2, 24 * time.Hour, 2}, {0.5, 24 * time.Hour, 1}} {
		th := config.Thresholds{LearnDays: tc.days}
		if p, n := season(&th); p != tc.period || n != tc.need {
			t.Errorf("%g days: %v %d, want %v %d", tc.days, p, n, tc.period, tc.need)
		}
	}
}

func TestIsSurge(t *testing.T) {
	th := config.DefaultThresholds
	tb := float64(1 << 40)
	for _, tc := range []struct {
		name               string
		grew, usual, total float64
		want               bool
	}{
		{"9 TiB in 3 h, usually 0.1", 9 * tb, 0.1 * tb, 1000 * tb, true},
		{"6 TiB but it always grows 2 TiB", 6 * tb, 2 * tb, 1000 * tb, false},
		{"small pool +4%", 2 * tb, 0, 50 * tb, true},
		{"small growth", 0.5 * tb, 0, 1000 * tb, false},
		{"shrank", -3 * tb, 0, 100 * tb, false},
	} {
		if got := isSurge(poolGrowth{grew: tc.grew, usual: tc.usual, total: tc.total}, &th); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

func TestSurgeText(t *testing.T) {
	tb := float64(1 << 40)
	s := Surge{Grew: 9 * tb, Usual: 0.2 * tb, Share: 0.8, Top: []SurgeBy{
		{Kind: "volume", Name: "svm1/trident_a", Grew: 4 * tb, Claims: []string{"etl/a", "etl/b"}, Namespaces: []string{"etl"}},
		{Kind: "volume", Name: "svm1/trident_b", Grew: 3.2 * tb, Claims: []string{"etl/c", "etl/d"}, Namespaces: []string{"etl"}},
	}}
	if got, want := surgeText(s), "+9.0 TB in 3 h (usually 205 GB); 80% from 4 PVCs in ns etl"; got != want {
		t.Fatalf("%q, want %q", got, want)
	}
	s.Top[1].Namespaces, s.Top[1].Claims = nil, nil
	if got := surgeText(s); !strings.Contains(got, "trident_a +4.0 TB (2 PVCs in ns etl), svm1/trident_b +3.2 TB") {
		t.Fatalf("%q", got)
	}
}

func TestBuildPVCFull(t *testing.T) {
	gib := float64(1 << 30)
	used := map[string]float64{"c1\x00etl/a": 97 * gib, "c1\x00etl/b": 3 * gib, "c1\x00etl/c": 1, "c2\x00x/d": 50 * gib}
	capa := map[string]float64{"c1\x00etl/a": 100 * gib, "c1\x00etl/b": 1000 * gib, "c1\x00etl/c": 10 * gib, "c2\x00x/d": 100 * gib}
	r := buildPVCFull(used, capa, map[string]string{"c1\x00etl/a": "000197900123/SG_OCP"}, 90, 5, 200)
	if r.FullN != 1 || r.Full[0].Claim != "a" || r.Full[0].Array != "000197900123/SG_OCP" || r.Full[0].Pct != 97 {
		t.Fatalf("full %+v", r.Full)
	}
	if r.EmptyN != 1 || r.Empty[0].Claim != "b" { // c is barely used but small
		t.Fatalf("empty %+v", r.Empty)
	}
	if r.Claims != 4 || len(r.Clusters) != 2 {
		t.Fatalf("%d claims, clusters %v", r.Claims, r.Clusters)
	}
	if r.FullBy["c1"] != 1 || r.FullBy["c2"] != 0 || r.EmptyBy["c1"] != 1 {
		t.Fatalf("per cluster %v %v", r.FullBy, r.EmptyBy)
	}
}

// One cluster's many full claims must not push another cluster's out of the list.
func TestBuildPVCFullPerClusterCap(t *testing.T) {
	gib := float64(1 << 30)
	used, capa := map[string]float64{}, map[string]float64{}
	for i := 0; i < pvcListMax+20; i++ {
		k := fmt.Sprintf("big\x00ns/p%03d", i)
		used[k], capa[k] = 99*gib, 100*gib
	}
	used["small\x00ns/x"], capa["small\x00ns/x"] = 91*gib, 100*gib
	r := buildPVCFull(used, capa, nil, 90, 5, 200)
	by := map[string]int{}
	for _, p := range r.Full {
		by[p.Cluster]++
	}
	if by["big"] != pvcListMax || by["small"] != 1 || r.FullBy["big"] != pvcListMax+20 || r.FullN != pvcListMax+21 {
		t.Fatalf("listed %v, counted %v, total %d", by, r.FullBy, r.FullN)
	}
}

// TestDemoAnomaly runs the seasonal insights, the surge check and PVC
// fullness against the demo estate's fake metrics.
func TestDemoAnomaly(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	dm := &demo.Metrics{E: e}
	vm := httptest.NewServer(dm)
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}
	h := srv.Handler()

	var ins insightsResp
	if code := get(t, h, "/api/insights", &ins); code != 200 {
		t.Fatalf("insights: %d", code)
	}
	var seasonal, learn int
	for _, o := range ins.OffNormal {
		if o.Seasonal {
			seasonal++
			if o.Score <= lim().AnomalyZ || o.NowMs < lim().SlowMs || o.NowMs <= o.BandMs {
				t.Errorf("%s %s flagged: %+v", o.Kind, o.ID, o)
			}
		}
		if o.Learning {
			learn++
		}
	}
	if ins.Seasonal == 0 || seasonal == 0 {
		t.Fatalf("no seasonal normals: %d stored, %d off normal of %d", ins.Seasonal, seasonal, len(ins.OffNormal))
	}

	var sr surgesResp
	if code := get(t, h, "/api/capacity/surges", &sr); code != 200 {
		t.Fatalf("surges: %d", code)
	}
	if len(sr.Surges) != 1 || sr.Surges[0].Platform != "powermax" || math.Abs(sr.Surges[0].Grew-9*(1<<40)) > 0.7*(1<<40) /* the day's snapshot saw tooth adds up to 0.5 TB in 3 h (demo/capshape.go) */ {
		t.Fatalf("surges %+v", sr.Surges)
	}
	s := sr.Surges[0]
	if len(s.Top) == 0 || !strings.HasPrefix(s.Top[0].Name, "SG_OCP_PROD") || len(s.Top[0].Claims) == 0 || !strings.Contains(s.Text, "SG_OCP_PROD") {
		t.Fatalf("attribution %+v", s)
	}
	t.Log(s.Text)

	var pf pvcFullResp
	if code := get(t, h, "/api/ocp/pvcfull", &pf); code != 200 {
		t.Fatalf("pvcfull: %d", code)
	}
	if pf.FullN == 0 || pf.EmptyN == 0 || pf.Full[0].Array == "" {
		t.Fatalf("pvc fullness: %d full, %d empty, first %+v", pf.FullN, pf.EmptyN, pf.Full)
	}

	var lat struct{ Series map[string][]Series }
	v := e.VMs[0]
	if code := get(t, h, "/api/vms/"+v.VC+"/"+v.Name+"/latency?range=6h", &lat); code != 200 {
		t.Fatalf("latency: %d", code)
	}
	if len(lat.Series["normal"]) != 1 || len(lat.Series["band_high"]) != 1 {
		t.Logf("VM %s has no band (learning?)", v.Name)
	}
}

// fakeSeasons answers the normals' reads: storage group A has data in every
// past week, B only last week (learning); A's latency now is 9 ms.
type fakeSeasons struct{ queries []string }

func (f *fakeSeasons) QueryRange(_ context.Context, q string, start, end time.Time, step time.Duration) ([]Series, error) {
	f.queries = append(f.queries, q)
	if !strings.Contains(q, "sanset_powermax_storage_group_write_response_time") {
		return nil, nil
	}
	week := 0
	for w := 1; w <= 5; w++ {
		if strings.Contains(q, fmt.Sprintf("offset %dm", (w*168-1)*60)) {
			week = w
		}
	}
	pt := func(v float64) [][2]float64 { return [][2]float64{{float64(end.Unix()), v}} }
	a := map[string]string{"array": "000197900001", "id": "SG_A"}
	b := map[string]string{"array": "000197900001", "id": "SG_B"}
	switch {
	case week == 0: // the 15-minute "now"
		return []Series{{Labels: a, Points: pt(9)}, {Labels: b, Points: pt(9)}}, nil
	case strings.Contains(q, "stddev_over_time"):
		return []Series{{Labels: a, Points: pt(0.3)}}, nil
	}
	out := []Series{{Labels: a, Points: pt([]float64{2, 2.2, 1.8, 2, 2}[week-1])}}
	if week == 1 {
		out = append(out, Series{Labels: b, Points: pt(1)})
	}
	return out, nil
}

func TestSeasonalNormals(t *testing.T) {
	th := config.DefaultThresholds
	f := &fakeSeasons{}
	vc := &VMClient{Direct: f}
	now := time.Date(2026, 12, 8, 14, 0, 0, 0, time.UTC)
	ns, learning, err := SeasonalNormals(context.Background(), vc, now, &th)
	if err != nil {
		t.Fatal(err)
	}
	if len(ns) != 1 || learning != 1 || ns[0].ID != "SG_A" || ns[0].Seasons != 5 {
		t.Fatalf("normals %+v, learning %d", ns, learning)
	}
	// mean 2; spread sqrt(0.09 + var(2,2.2,1.8,2,2)=0.016) = 0.326
	if n := ns[0]; math.Abs(n.Mean-2) > 1e-9 || math.Abs(n.Std-math.Sqrt(0.09+0.016)) > 1e-6 {
		t.Fatalf("mean %.4f std %.4f", n.Mean, n.Std)
	}
	got := 0
	for _, q := range f.queries {
		if !isDefVersionQuery(q) { // the definition-change version history (defchange.go)
			got++
		}
	}
	if got != len(anomFamilies)*5*2 {
		t.Errorf("%d reads, want %d (two per week and family)", got, len(anomFamilies)*5*2)
	}
	ss, off, err := AnomalyScores(context.Background(), vc, NormalIndex(ns), now, &th)
	if err != nil || len(ss) != 1 || off != 1 || ss[0].Value <= th.AnomalyZ {
		t.Fatalf("scores %+v off %d err %v (B is learning: no score)", ss, off, err)
	}
	if len(NormalSamples(ns, now)) != 2 {
		t.Error("normal samples")
	}
}

// A week before a DST change the same local hour is 167 or 169 hours back.
func TestSeasonBackDST(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Jerusalem")
	if err != nil {
		t.Skip("no tzdata")
	}
	old := time.Local
	time.Local = loc
	defer func() { time.Local = old }()
	week := 7 * 24 * time.Hour
	for _, c := range []struct {
		name string
		now  time.Time
		w    int
		per  time.Duration
		want time.Duration
	}{
		{"quiet week", time.Date(2026, 12, 7, 2, 0, 0, 0, loc), 1, week, week},
		{"clocks back 25 Oct 2026", time.Date(2026, 10, 26, 2, 0, 0, 0, loc), 1, week, week + time.Hour},
		{"clocks forward 27 Mar 2026", time.Date(2026, 3, 30, 2, 0, 0, 0, loc), 1, week, week - time.Hour},
		{"daily learning", time.Date(2026, 10, 26, 0, 30, 0, 0, loc), 1, 24 * time.Hour, 25 * time.Hour},
		{"two weeks back over change", time.Date(2026, 11, 2, 2, 0, 0, 0, loc), 2, week, 2*week + time.Hour},
	} {
		if got := seasonBack(c.now.UTC(), c.w, c.per); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
