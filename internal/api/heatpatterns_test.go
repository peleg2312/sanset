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

// hourly builds 4 weeks of hourly points (hour starts, local time) ending
// before now: v(local time, weeks back 1..4).
func hourly4w(now time.Time, v func(t time.Time, week int) float64) [][2]float64 {
	lt := now.In(time.Local)
	end := time.Date(lt.Year(), lt.Month(), lt.Day(), lt.Hour(), 0, 0, 0, time.Local)
	var out [][2]float64
	for t := end.Add(-28 * 24 * time.Hour); t.Before(end); t = t.Add(time.Hour) {
		week := int(end.Sub(t)/(7*24*time.Hour)) + 1
		out = append(out, [2]float64{float64(t.Unix()), v(t.In(time.Local), week)})
	}
	return out
}

func TestRecurring(t *testing.T) {
	now := time.Date(2026, 12, 10, 14, 0, 0, 0, time.Local) // a Thursday
	cases := []struct {
		name string
		f    func(t time.Time, week int) float64
		want []string
	}{
		{"nightly backup", func(t time.Time, _ int) float64 {
			if h := t.Hour(); h >= 1 && h < 4 {
				return 6
			}
			return 1
		}, []string{"every day 01:00-04:00"}},
		{"sunday, 3 of 4 weeks", func(t time.Time, week int) float64 {
			if t.Weekday() == time.Sunday && t.Hour() >= 2 && t.Hour() < 4 && week != 2 {
				return 9
			}
			return 0.8
		}, []string{"every Sunday 02:00-04:00"}},
		{"only 2 of 4 weeks", func(t time.Time, week int) float64 {
			if t.Weekday() == time.Sunday && t.Hour() == 2 && week <= 2 {
				return 9
			}
			return 0.8
		}, nil},
		{"weekday mornings", func(t time.Time, _ int) float64 {
			if wd := t.Weekday(); wd != time.Saturday && wd != time.Sunday && t.Hour() == 8 {
				return 4
			}
			return 1
		}, []string{"weekdays 08:00-09:00"}},
		{"always busy", func(t time.Time, _ int) float64 {
			if t.Hour()%3 != 0 {
				return 8
			}
			return 1
		}, nil},
		{"under the floor", func(t time.Time, _ int) float64 {
			if t.Hour() == 3 {
				return 0.9
			}
			return 0.1
		}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wins, _, weeks := recurring(hourly4w(now, c.f), now, patFloorMs)
			if weeks != 4 {
				t.Errorf("weeks %d", weeks)
			}
			var got []string
			for _, w := range wins {
				got = append(got, patWhen(w.days, w.from, w.to))
			}
			if strings.Join(got, "; ") != strings.Join(c.want, "; ") {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
	// Two weeks of history: nothing can repeat 3 times yet.
	pts := hourly4w(now, func(t time.Time, _ int) float64 { return 1 + 5*float64(t.Hour()/23) })
	if wins, _, weeks := recurring(pts[len(pts)-13*24:], now, patFloorMs); len(wins) != 0 || weeks != 2 {
		t.Errorf("2 weeks: %d windows, %d weeks", len(wins), weeks)
	}
}

func TestPatWhenNote(t *testing.T) {
	cases := []struct {
		days       []int
		from, to   int
		when, note string
	}{
		{[]int{0, 1, 2, 3, 4, 5, 6}, 1, 4, "every day 01:00-04:00", "likely a backup or batch window"},
		{[]int{0, 6}, 22, 24, "weekends 22:00-24:00", "likely a backup or batch window"},
		{[]int{1, 4}, 12, 13, "every Monday and Thursday 12:00-13:00", ""},
		{[]int{1, 2, 3}, 12, 13, "every Monday, Tuesday and Wednesday 12:00-13:00", ""},
		{[]int{1, 2, 3, 4, 5}, 7, 9, "weekdays 07:00-09:00", "likely the morning start (logins, boot storms)"},
	}
	for _, c := range cases {
		if w, n := patWhen(c.days, c.from, c.to), patNote(c.days, c.from, c.to); w != c.when || n != c.note {
			t.Errorf("%v %d-%d: %q %q", c.days, c.from, c.to, w, n)
		}
	}
}

// TestHeatmapKindsAndPatterns: pools and FE ports are their own row kinds
// (the default view keeps groups and volumes), and a group busy every night
// in the 7-day heatmap is read back over 4 weeks and named.
func TestHeatmapKindsAndPatterns(t *testing.T) {
	var patQ []string
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		start, _ := strconv.ParseInt(r.FormValue("start"), 10, 64)
		end, _ := strconv.ParseInt(r.FormValue("end"), 10, 64)
		step, _ := time.ParseDuration(r.FormValue("step"))
		if step <= 0 {
			step = time.Minute
		}
		// The highest value in the step ending at t (as the max_over_time reads ask), so a
		// 4-hour 7-day step sees the night peak whatever hour the test runs.
		night := func(t int64) float64 {
			for x := t - int64(step.Seconds()) + 1; x <= t; x += 600 {
				if h := time.Unix(x, 0).In(time.Local).Hour(); h >= 1 && h < 4 {
					return 7
				}
			}
			return 1
		}
		series := func(labels string, v func(t int64) float64) string {
			var pts []string
			for t := start; t <= end; t += int64(step.Seconds()) {
				pts = append(pts, fmt.Sprintf(`[%d,"%g"]`, t, v(t)))
			}
			return fmt.Sprintf(`{"metric":%s,"values":[%s]}`, labels, strings.Join(pts, ","))
		}
		var res []string
		if strings.Contains(q, "[1h]") {
			patQ = append(patQ, q)
		}
		switch {
		case strings.Contains(q, "quantile_over_time"), strings.Contains(q, "host_ios"):
		case strings.Contains(q, "storage_group_write_response_time"):
			res = []string{series(`{"array":"000120000786","id":"SG_BACKUP"}`, night), series(`{"array":"000120000786","id":"SG_FLAT"}`, func(int64) float64 { return 1 })}
		case strings.Contains(q, "srp_response_time"):
			res = []string{series(`{"array":"000120000786","id":"SRP_1"}`, func(int64) float64 { return 0.6 })}
		case strings.Contains(q, "fe_port_response_time"):
			res = []string{series(`{"array":"000120000786","id":"FA-1D:4"}`, func(int64) float64 { return 0.4 })}
		case strings.Contains(q, "array_percent_cache_wp"):
			res = []string{series(`{"array":"000120000786"}`, func(int64) float64 { return 42 })}
		}
		fmt.Fprintf(w, `{"status":"success","data":{"result":[%s]}}`, strings.Join(res, ","))
	}))
	defer vm.Close()
	h := (&Server{Snaps: &Snapshots{}, Metrics: &VMClient{URL: vm.URL}}).Handler()
	var out heatmapResp
	get(t, h, "/api/heatmap?range=24h", &out)
	if out.Total != 2 {
		t.Errorf("default view: %d rows, want the 2 groups", out.Total)
	}
	get(t, h, "/api/heatmap?range=24h&kind=pool", &out)
	if out.Total != 1 || out.Rows[0].Name != "SRP_1" || out.Rows[0].Kind != "pool" {
		t.Errorf("pools: %+v", out.Rows)
	}
	get(t, h, "/api/heatmap?range=24h&kind=port", &out)
	if out.Total != 1 || out.Rows[0].Name != "FA-1D:4" {
		t.Errorf("ports: %+v", out.Rows)
	}
	get(t, h, "/api/heatmap?range=24h&kind=all", &out)
	if out.Total != 4 {
		t.Errorf("all kinds: %d", out.Total)
	}
	get(t, h, "/api/heatmap?range=24h&mode=wp", &out)
	if out.Mode != "wp" || out.Unit != "%" || out.Total != 1 || out.Rows[0].Kind != "array" || *out.Rows[0].Latency[0] != 42 {
		t.Errorf("write pending: %+v", out)
	}
	if len(out.Notes) != 1 || !strings.Contains(out.Notes[0], "WPCount") {
		t.Errorf("wp notes: %v", out.Notes)
	}

	var p heatPatternsResp
	if code := get(t, h, "/api/heatmap/patterns", &p); code != 200 {
		t.Fatalf("patterns: %d", code)
	}
	if p.Checked != 1 || p.Total != 1 || p.Patterns[0].Name != "SG_BACKUP" || p.Patterns[0].When != "every day 01:00-04:00" || p.Patterns[0].Weeks < 3 { // 3 when tonight's window is still running
		t.Fatalf("patterns: %+v", p)
	}
	if len(patQ) != 1 || !strings.Contains(patQ[0], `id=~"SG_BACKUP"`) {
		t.Errorf("one 4-week read of the peaky group only: %q", patQ)
	}
	get(t, h, "/api/heatmap/patterns?platform=ontap", &p)
	if p.Total != 0 {
		t.Errorf("ontap filter: %d", p.Total)
	}
}
