package api

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestForecast(t *testing.T) {
	p := Pool{Used: 130, Total: 300}
	for d := 0; d < 31; d++ { // 1 unit a day, from 100 to 130
		p.History = append(p.History, [2]float64{float64(d * 86400), float64(100 + d)})
	}
	forecast(&p)
	if p.DaysLeft == nil || math.Abs(*p.DaysLeft-170) > 0.01 || math.Abs(p.GrowthPerDay-1) > 1e-9 {
		t.Fatalf("days %v growth %v", p.DaysLeft, p.GrowthPerDay)
	}
	if *p.DaysLow > 170.01 || *p.DaysHigh < 169.99 {
		t.Errorf("band %v..%v does not hold 170", *p.DaysLow, *p.DaysHigh)
	}

	flat := Pool{Used: 10, Total: 100}
	for d := 0; d < 30; d++ {
		flat.History = append(flat.History, [2]float64{float64(d * 86400), 10})
	}
	forecast(&flat)
	if flat.DaysLeft != nil {
		t.Errorf("a flat pool got a date: %v", *flat.DaysLeft)
	}
	short := Pool{Used: 10, Total: 100, History: [][2]float64{{0, 1}, {86400, 5}}}
	if forecast(&short); short.DaysLeft != nil {
		t.Error("two points are not a trend")
	}
}

func TestCapacityEndpoint(t *testing.T) {
	var calls atomic.Int32
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		q := r.FormValue("query")
		var vals []string
		for d := 0; d < 30; d++ {
			vals = append(vals, fmt.Sprintf(`[%d,"%d"]`, 1765000000+d*86400, (100+d)<<40))
		}
		switch {
		case strings.Contains(q, "aggr_space"):
			w.Write([]byte(`{"status":"error","error":"boom"}`))
		case strings.Contains(q, "sanset_powermax_srp_used_bytes"):
			fmt.Fprintf(w, `{"status":"success","data":{"result":[{"metric":{"array":"000197800786","srp":"SRP_1"},"values":[%s]}]}}`, strings.Join(vals, ","))
		case strings.Contains(q, "sanset_powermax_srp_capacity_bytes"):
			fmt.Fprintf(w, `{"status":"success","data":{"result":[{"metric":{"array":"000197800786","srp":"SRP_1"},"values":[[1767000000,"%d"]]}]}}`, 300<<40)
		default:
			w.Write([]byte(`{"status":"success","data":{"result":[]}}`))
		}
	}))
	defer vm.Close()
	h := (&Server{Snaps: &Snapshots{}, Metrics: &VMClient{URL: vm.URL}}).Handler()
	var out capacityResp
	if code := get(t, h, "/api/capacity?window=30d", &out); code != 200 {
		t.Fatalf("code %d", code)
	}
	if len(out.Pools) != 1 || len(out.Errors) != 1 || !strings.HasPrefix(out.Errors[0], "ontap") {
		t.Fatalf("pools %d errors %v", len(out.Pools), out.Errors)
	}
	p := out.Pools[0]
	if p.Platform != "powermax" || p.Name != "SRP_1" || p.Total != 300<<40 || p.DaysLeft == nil || math.Abs(*p.DaysLeft-171) > 0.5 {
		t.Errorf("pool %+v days %v", p, p.DaysLeft)
	}
	// The point at midnight is the day before's high: dated that day.
	if len(p.History) != 30 || p.History[0][0] != 1765000000-86400 || p.History[29][0] != 1765000000+28*86400 {
		t.Errorf("history days %v .. %v", p.History[0], p.History[len(p.History)-1])
	}
	n := calls.Load()
	get(t, h, "/api/capacity?window=30d", &out)
	if calls.Load() != n {
		t.Error("second request within a minute was not served from cache")
	}
}
