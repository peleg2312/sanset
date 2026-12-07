package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestHeatmap(t *testing.T) {
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		start, _ := strconv.ParseInt(r.URL.Query().Get("start"), 10, 64)
		end, _ := strconv.ParseInt(r.URL.Query().Get("end"), 10, 64)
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
}
