package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// daily builds n daily points ending today: v(i), i = 0 oldest.
func daily(now time.Time, n int, v func(i int) float64) [][2]float64 {
	out := make([][2]float64, n)
	for i := range out {
		out[i] = [2]float64{float64(now.Add(-time.Duration(n-1-i) * 24 * time.Hour).Unix()), v(i)}
	}
	return out
}

func TestHeadTrendRow(t *testing.T) {
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name      string
		hist      [][2]float64
		busy      float64
		days      float64 // -1: nil
		growth    bool
		isNew     bool
		wantState string
	}{
		// 30% rising 0.3 a day for 60 days -> about 47.7 now; (60-47.7)/0.3 = 41 days.
		{"rising", daily(now, 60, func(i int) float64 { return 30 + 0.3*float64(i) }), 47.7, 41, true, false, "warn"},
		{"flat", daily(now, 60, func(i int) float64 { return 30 + float64(i%3) }), 32, -1, false, false, "ok"},
		{"falling", daily(now, 60, func(i int) float64 { return 50 - 0.2*float64(i) }), 39.4, -1, false, false, "ok"},
		{"over now", daily(now, 60, func(i int) float64 { return 40 + 0.5*float64(i) }), 69.5, 0, true, false, "bad"},
		{"new", daily(now, 4, func(i int) float64 { return 30 + 5*float64(i) }), 45, -1, false, true, "ok"},
		{"new and over", daily(now, 4, func(int) float64 { return 70 }), 70, 0, false, true, "bad"},
		// One odd day does not make a trend (Theil-Sen ignores it, Mann-Kendall too).
		{"one spike", daily(now, 60, func(i int) float64 {
			if i == 59 {
				return 58
			}
			return 30 + float64(i%2)
		}), 58, -1, false, false, "ok"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := HeadroomRow{Limit: 60, hist: c.hist}
			headTrendRow(&r, float64(now.Unix()))
			r.State = headState(r)
			if r.Busy != c.busy {
				t.Errorf("busy %v, want %v", r.Busy, c.busy)
			}
			if c.days < 0 && r.DaysLeft != nil || c.days >= 0 && (r.DaysLeft == nil || *r.DaysLeft != c.days) {
				t.Errorf("days %v, want %v", fmtPtr(r.DaysLeft), c.days)
			}
			if (r.GrowthPerMonth != nil) != c.growth || r.New != c.isNew || r.State != c.wantState {
				t.Errorf("growth %v new %v state %s, want %v %v %s", fmtPtr(r.GrowthPerMonth), r.New, r.State, c.growth, c.isNew, c.wantState)
			}
		})
	}
}

func fmtPtr(p *float64) string {
	if p == nil {
		return "nil"
	}
	return strconv.FormatFloat(*p, 'f', 2, 64)
}

func TestHeadHostsFit(t *testing.T) {
	rows := []HeadroomRow{
		{Platform: "powermax", Kind: "director", Array: "A", Name: "FA-1D", Busy: 40, Limit: 60, Left: 20},
		{Platform: "powermax", Kind: "director", Array: "A", Name: "FA-2D", Busy: 20, Limit: 60, Left: 40},
		{Platform: "powermax", Kind: "director", Array: "A", Name: "FA-3D", Busy: 70, Limit: 60, Left: -10},
		{Platform: "powerflex", Kind: "pool", Array: "pf1", Name: "p1", Busy: 1, Limit: 5, Left: 4},
		{Platform: "powermax", Kind: "director", Array: "B", Name: "FA-1D", Busy: 20, Limit: 60, Left: 40},
	}
	// Array A: 130% over 3 directors and 26 hosts = 5% a host, 5/3 a director each.
	headHostsFit(rows, map[string]int{"powermax\x00A": 26, "powerflex\x00pf1": 10})
	want := []string{"12", "24", "0", "nil", "nil"} // B: hosts unknown
	for i, r := range rows {
		got := "nil"
		if r.MoreHosts != nil {
			got = strconv.Itoa(*r.MoreHosts)
		}
		if got != want[i] {
			t.Errorf("%s %s: %s more hosts, want %s", r.Array, r.Name, got, want[i])
		}
	}
	arrs := headArrays(rows, map[string]int{"powermax\x00A": 26})
	for _, a := range arrs {
		if a.Array == "A" && (a.MoreHosts == nil || *a.MoreHosts != 0 || a.Limiting != "director FA-3D" || a.Over != 1) {
			t.Errorf("array A: %+v", a)
		}
	}
}

func TestPerfHeadroomEndpoint(t *testing.T) {
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		start, _ := strconv.ParseInt(r.FormValue("start"), 10, 64)
		end, _ := strconv.ParseInt(r.FormValue("end"), 10, 64)
		series := func(labels string, v func(i int) float64) string {
			var pts []string
			for i, t := 0, start; t <= end; i, t = i+1, t+86400 {
				pts = append(pts, fmt.Sprintf(`[%d,"%g"]`, t, v(i)))
			}
			return fmt.Sprintf(`{"metric":%s,"values":[%s]}`, labels, strings.Join(pts, ","))
		}
		var res []string
		switch {
		case strings.Contains(q, "fe_director_percent_busy"):
			res = []string{
				series(`{"array":"000120000786","id":"FA-1D"}`, func(i int) float64 { return 20 + 0.3*float64(i) }),
				series(`{"array":"000120000786","id":"FA-2D"}`, func(int) float64 { return 25 }),
			}
		case strings.Contains(q, "fe_port_percent_busy"):
			res = []string{series(`{"array":"000120000786","id":"FA-1D:4"}`, func(int) float64 { return 75 })}
		case strings.Contains(q, "headroom_cpu"):
			res = []string{series(`{"cluster":"na1","node":"na1-01"}`, func(int) float64 { return 50 })}
		}
		fmt.Fprintf(w, `{"status":"success","data":{"result":[%s]}}`, strings.Join(res, ","))
	}))
	defer vm.Close()
	h := (&Server{Snaps: &Snapshots{}, Metrics: &VMClient{URL: vm.URL}}).Handler()
	var out headroomResp
	if code := get(t, h, "/api/capacity/headroom", &out); code != 200 {
		t.Fatalf("code %d", code)
	}
	if out.Total != 4 || out.Kinds["director"] != 2 || out.Kinds["port"] != 1 || out.Kinds["node"] != 1 {
		t.Fatalf("total %d kinds %v", out.Total, out.Kinds)
	}
	// Soonest first: the port is over now (0 days), then FA-1D's trend.
	if out.Rows[0].Name != "FA-1D:4" || out.Rows[0].State != "bad" || out.Rows[1].Name != "FA-1D" || out.Rows[1].DaysLeft == nil {
		t.Errorf("order: %+v", out.Rows[:2])
	}
	if len(out.Rows[1].Daily) != 91 {
		t.Errorf("daily points %d", len(out.Rows[1].Daily))
	}
	if len(out.NotRead) != 2 { // aggregates and PowerFlex
		t.Errorf("not read %v", out.NotRead)
	}
	if out.Limits["director"] != 60 || out.Limits["port"] != 50 || out.Limits["node"] != 85 {
		t.Errorf("limits %v", out.Limits)
	}
	get(t, h, "/api/capacity/headroom?kind=director&sort=-busy&limit=1", &out)
	if out.Total != 2 || len(out.Rows) != 1 || out.Rows[0].Name != "FA-1D" {
		t.Errorf("kind=director sort=-busy: %d %+v", out.Total, out.Rows)
	}
	get(t, h, "/api/capacity/headroom?array=0786&state=risk", &out)
	if out.Total != 2 {
		t.Errorf("array 0786 at risk: %d", out.Total)
	}
	get(t, h, "/api/capacity/headroom?q=na1-01", &out)
	if out.Total != 1 || out.Rows[0].Kind != "node" {
		t.Errorf("q=na1-01: %+v", out.Rows)
	}
}
