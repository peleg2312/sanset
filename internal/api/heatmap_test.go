package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestHeatmap(t *testing.T) {
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		start, _ := strconv.ParseInt(r.FormValue("start"), 10, 64)
		end, _ := strconv.ParseInt(r.FormValue("end"), 10, 64)
		series := func(labels string, v func(i int) float64) string {
			var pts []string
			for i, t := 0, start; t <= end; i, t = i+1, t+1800 {
				pts = append(pts, fmt.Sprintf(`[%d,"%g"]`, t, v(i)))
			}
			return fmt.Sprintf(`{"metric":%s,"values":[%s]}`, labels, strings.Join(pts, ","))
		}
		prod, idle := `{"array":"0786","id":"SG_ORA_PROD"}`, `{"array":"0786","id":"SG_IDLE"}`
		var res []string
		switch {
		case !strings.Contains(q, "sanset_powermax_"):
			// other platforms: no data
		case strings.Contains(q, "quantile_over_time"):
			res = []string{series(prod, func(int) float64 { return 0.9 }), series(idle, func(int) float64 { return 4 })}
		case strings.Contains(q, "host_ios"):
			res = []string{series(prod, func(int) float64 { return 14600 }), series(idle, func(int) float64 { return 20 })}
		default:
			res = []string{series(prod, func(i int) float64 { return 1 + float64(i%5) }), series(idle, func(int) float64 { return 6 })}
		}
		fmt.Fprintf(w, `{"status":"success","data":{"result":[%s]}}`, strings.Join(res, ","))
	}))
	defer vm.Close()
	h := (&Server{Snaps: &Snapshots{}, Metrics: &VMClient{URL: vm.URL}}).Handler()

	var out heatmapResp
	if code := get(t, h, "/api/heatmap?range=24h", &out); code != 200 {
		t.Fatalf("code %d", code)
	}
	if len(out.Cells) != 48 || out.Total != 2 {
		t.Fatalf("cells %d total %d", len(out.Cells), out.Total)
	}
	if out.Rows[0].Name != "SG_IDLE" || out.Rows[0].Worst != 6 {
		t.Errorf("by latency the idle group (6 ms flat) is worst: %+v", out.Rows[0].Name)
	}
	filled := 0
	for _, v := range out.Rows[1].Latency {
		if v != nil {
			filled++
		}
	}
	if filled != 48 {
		t.Errorf("%d of 48 cells filled", filled)
	}

	get(t, h, "/api/heatmap?range=24h&sort=baseline", &out)
	if out.Rows[0].Name != "SG_ORA_PROD" || out.Rows[0].Worst < 5.5 {
		t.Errorf("vs baseline, SG_ORA_PROD (5 ms against 0.9) is worst: %s %.1f", out.Rows[0].Name, out.Rows[0].Worst)
	}
	get(t, h, "/api/heatmap?range=24h&min_iops=100", &out)
	if out.Total != 1 || out.Rows[0].Name != "SG_ORA_PROD" {
		t.Errorf("min_iops hides the idle group: %d rows", out.Total)
	}
	get(t, h, "/api/heatmap?range=24h&array=0786", &out)
	if out.Total != 2 {
		t.Errorf("array=0786 keeps both groups: %d rows", out.Total)
	}
	get(t, h, "/api/heatmap?range=24h&array=0412", &out)
	if out.Total != 0 || len(out.Rows) != 0 {
		t.Errorf("array=0412 has no rows: %d", out.Total)
	}
}

func TestHeatArray(t *testing.T) {
	rows := []HeatRow{
		{Platform: "powermax", Array: "000197900412", Name: "SG_A"},
		{Platform: "powermax", Array: "000120000786", Name: "SG_B"},
		{Platform: "ontap", Array: "cl-prod-01", Name: "svm1/vol1"},
		{Platform: "powerflex", Array: "PFX-East", Name: "vol9"},
	}
	tests := []struct {
		array string
		want  []string
	}{
		{"000197900412", []string{"SG_A"}},
		{"0412", []string{"SG_A"}},
		{"…0786", []string{"SG_B"}},
		{"cl-prod-01", []string{"svm1/vol1"}},
		{"pfx-east", []string{"vol9"}},
		{"prod", nil}, // no substring match on system names
		{"12", nil},   // too short to be a serial tail
		{"9999", nil},
	}
	for _, tc := range tests {
		var got []string
		for _, r := range heatArray(rows, tc.array) {
			got = append(got, r.Name)
		}
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("heatArray(%q) = %v, want %v", tc.array, got, tc.want)
		}
	}
}

func TestPickRowsBaselineMissing(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	row := func(name string, base *float64, lat ...float64) HeatRow {
		r := HeatRow{Platform: "powermax", Name: name, Baseline: base}
		for _, v := range lat {
			r.Latency = append(r.Latency, f(v))
			r.IOPS = append(r.IOPS, f(100))
		}
		return r
	}
	tests := []struct {
		name    string
		rows    []HeatRow
		want    []string
		missing int
	}{
		{"fresh install, no baselines: sorted by latency", []HeatRow{row("a", nil, 1, 2), row("b", nil, 9, 3), row("c", f(0), 4, 4)}, []string{"b", "c", "a"}, 3},
		{"rows with a ratio come first", []HeatRow{row("nobase", nil, 50, 50), row("low", f(10), 11, 11), row("high", f(1), 3, 1)}, []string{"high", "low", "nobase"}, 1},
		{"all have baselines", []HeatRow{row("x", f(2), 2, 2), row("y", f(1), 3, 3)}, []string{"y", "x"}, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := pickRows(&heatmapResp{Rows: tc.rows}, "baseline", 0, 0, 15)
			var got []string
			for _, r := range out.Rows {
				got = append(got, r.Name)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") || out.Total != len(tc.want) {
				t.Errorf("rows %v total %d, want %v", got, out.Total, tc.want)
			}
			if out.BaselineMissing != tc.missing {
				t.Errorf("BaselineMissing %d, want %d", out.BaselineMissing, tc.missing)
			}
			for _, r := range out.Rows {
				if r.BaselineMissing != (r.Baseline == nil || *r.Baseline <= 0) {
					t.Errorf("%s: row BaselineMissing %v", r.Name, r.BaselineMissing)
				}
			}
			// Sorted by latency nothing is flagged.
			if lat := pickRows(&heatmapResp{Rows: tc.rows}, "latency", 0, 0, 15); lat.BaselineMissing != 0 || lat.Total != len(tc.rows) {
				t.Errorf("latency sort: missing %d total %d", lat.BaselineMissing, lat.Total)
			}
		})
	}
}

// Stored baselines replace the 28-day median where the collector wrote
// them, and every platform and range filter reads one load per range.
func TestHeatmapStoredBaselineOneLoad(t *testing.T) {
	var mu sync.Mutex
	var quantile, latency int
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		start, _ := strconv.ParseInt(r.FormValue("start"), 10, 64)
		mu.Lock()
		if strings.Contains(q, "quantile_over_time") {
			quantile++
		}
		if strings.Contains(q, "max_over_time(") {
			latency++
		}
		mu.Unlock()
		var res string
		switch {
		case strings.Contains(q, BaselineMetric):
			res = `{"metric":{"kind":"pflex","system":"pf1","id":"vol1"},"values":[[1,"0.08"]]}`
		case strings.Contains(q, "max_over_time(sanset_powerflex_volume_write_latency_ms"):
			res = fmt.Sprintf(`{"metric":{"system":"pf1","volume":"vol1"},"values":[[%d,"8"]]}`, start)
		}
		fmt.Fprintf(w, `{"status":"success","data":{"result":[%s]}}`, res)
	}))
	defer vm.Close()
	h := (&Server{Snaps: &Snapshots{}, Metrics: &VMClient{URL: vm.URL}}).Handler()
	var out heatmapResp
	get(t, h, "/api/heatmap?range=24h&platform=powerflex&sort=baseline", &out)
	if out.Total != 1 || out.Rows[0].Baseline == nil || *out.Rows[0].Baseline != 0.08 {
		t.Fatalf("stored baseline not used: %+v", out.Rows)
	}
	if out.Rows[0].Worst != 16 { // 8 ms over the 0.5 ms floor, not over 0.08
		t.Errorf("ratio %v, want 16 (normal floored at 0.5 ms)", out.Rows[0].Worst)
	}
	get(t, h, "/api/heatmap?range=24h", &out)
	get(t, h, "/api/heatmap?range=24h&platform=powermax", &out)
	if out.Total != 0 {
		t.Errorf("powermax rows: %d", out.Total)
	}
	mu.Lock()
	defer mu.Unlock()
	// One load: 9 sources (VAST, pools and FE ports too); PowerMax, ONTAP volumes and LUNs, pools and ports have no stored normals.
	if latency != 9 || quantile != 8 {
		t.Errorf("%d latency and %d median queries, want 9 and 8", latency, quantile)
	}
}

// The page colours "times normal" with the same floor the sort uses, so an
// idle volume with a 0.05 ms normal does not paint 0.4 ms as ×8.
func TestHeatmapRatioFloorSent(t *testing.T) {
	out := pickRows(&heatmapResp{}, "baseline", 0, 0, 15)
	if out.RatioFloorMs != ratioFloorMs || ratioFloorMs <= 0 {
		t.Fatalf("RatioFloorMs %v, want %v", out.RatioFloorMs, ratioFloorMs)
	}
	if r := normRatio(0.4, 0.05); r >= 1.5 {
		t.Errorf("0.4 ms on a 0.05 ms normal scores %v: past normal", r)
	}
}

// The headline counts come from every row, not the page shown, and rows
// with no baseline yet that are slow are counted apart.
func TestPickRowsOffNowCounts(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	row := func(base *float64, lat ...float64) HeatRow {
		r := HeatRow{Platform: "powermax", Baseline: base}
		for _, v := range lat {
			r.Latency = append(r.Latency, f(v))
			r.IOPS = append(r.IOPS, f(100))
		}
		return r
	}
	var rows []HeatRow
	for range 20 {
		rows = append(rows, row(f(1), 1, 12)) // off: 12 ms against 1 ms
	}
	rows = append(rows, row(f(1), 1, 4), row(f(4), 1, 7), row(nil, 1, 11), row(nil, 1, 2), row(f(1), 30, 1))
	for _, by := range []string{"baseline", "latency"} {
		out := pickRows(&heatmapResp{Rows: rows}, by, 0, 0, 15)
		if out.OffNow != 20 || out.SlowNoNormal != 1 || len(out.Rows) != 15 {
			t.Errorf("%s: OffNow %d SlowNoNormal %d rows %d, want 20, 1, 15", by, out.OffNow, out.SlowNoNormal, len(out.Rows))
		}
	}
}

func TestHeatSilent(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	for _, c := range []struct {
		name string
		lat  []*float64
		iops []*float64
		want bool
	}{
		{"stopped", []*float64{f(1), f(2), nil, nil}, nil, true},
		{"stopped, iops too", []*float64{f(1), f(2), nil, nil}, []*float64{f(5), f(5), nil, nil}, true},
		{"idle: ops 0 still reported", []*float64{f(1), f(2), nil, nil}, []*float64{f(5), f(5), f(0), f(0)}, false},
		{"live", []*float64{f(1), nil, nil, f(2)}, nil, false},
		{"never", []*float64{nil, nil, nil, nil}, nil, false},
		{"short", []*float64{f(1), nil}, nil, false},
	} {
		if got := heatSilent(c.lat, c.iops); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}
