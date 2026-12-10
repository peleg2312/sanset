package api

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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
	if forecast(&short); short.DaysLeft != nil || !short.New {
		t.Error("two points are not a trend, and the pool must say it is new, not flat")
	}
	if flat.New {
		t.Error("30 flat days is not new")
	}

	// Shrinking pool (space given back): no date, negative growth kept for the page.
	shrink := Pool{Used: 70, Total: 100}
	for d := 0; d < 10; d++ {
		shrink.History = append(shrink.History, [2]float64{float64(d * 86400), float64(80 - d)})
	}
	if forecast(&shrink); shrink.DaysLeft != nil || shrink.GrowthPerDay >= 0 || shrink.New {
		t.Errorf("shrinking pool: days %v growth %v", shrink.DaysLeft, shrink.GrowthPerDay)
	}
	// Already over its size (thin pool overrun): full now, 0 days, not negative.
	over := Pool{Used: 110, Total: 100}
	for d := 0; d < 10; d++ {
		over.History = append(over.History, [2]float64{float64(d * 86400), float64(100 + d)})
	}
	if forecast(&over); over.DaysLeft == nil || *over.DaysLeft != 0 {
		t.Errorf("overfull pool: days %v", over.DaysLeft)
	}
}

func TestCapacityEndpoint(t *testing.T) {
	var calls atomic.Int32
	// 30 daily points, the last one at the coming midnight (today's high), as VictoriaMetrics answers.
	t0 := time.Now().UTC().Truncate(24 * time.Hour).Add(-28 * 24 * time.Hour).Unix()
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		q := r.FormValue("query")
		var vals []string
		for d := 0; d < 30; d++ {
			vals = append(vals, fmt.Sprintf(`[%d,"%d"]`, t0+int64(d)*86400, (100+d)<<40))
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
	if len(p.History) != 30 || p.History[0][0] != float64(t0-86400) || p.History[29][0] != float64(t0+28*86400) || p.Stale || p.New {
		t.Errorf("history days %v .. %v", p.History[0], p.History[len(p.History)-1])
	}
	n := calls.Load()
	get(t, h, "/api/capacity?window=30d", &out)
	if calls.Load() != n {
		t.Error("second request within a minute was not served from cache")
	}
}

// A pool whose source stopped days ago is marked stale and gets no date (its
// trend would date "full" from a day long past); its size is the last known.
func TestCapacityStalePool(t *testing.T) {
	now := time.Now() // one clock read: the window and the fixture agree across midnight UTC
	end := now.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
	old := end.Add(-5 * 24 * time.Hour).Unix() // last number 4 days ago
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		var vals []string
		for d := 0; d < 20; d++ {
			vals = append(vals, fmt.Sprintf(`[%d,"%d"]`, old-int64(19-d)*86400, (100+d)<<40))
		}
		switch {
		case strings.Contains(q, "sanset_powermax_srp_used_bytes"):
			fmt.Fprintf(w, `{"status":"success","data":{"result":[{"metric":{"array":"000197800786","srp":"SRP_1"},"values":[%s]}]}}`, strings.Join(vals, ","))
		case strings.Contains(q, "sanset_powermax_srp_capacity_bytes"):
			fmt.Fprintf(w, `{"status":"success","data":{"result":[{"metric":{"array":"000197800786","srp":"SRP_1"},"values":[[%d,"%d"]]}]}}`, old, 300<<40)
		default:
			w.Write([]byte(`{"status":"success","data":{"result":[]}}`))
		}
	}))
	defer vm.Close()
	s := &Server{Metrics: &VMClient{URL: vm.URL}}
	resp := s.loadCapacity(t.Context(), "90d", 90, now)
	if len(resp.Pools) != 1 {
		t.Fatalf("pools %+v", resp.Pools)
	}
	p := resp.Pools[0]
	if !p.Stale || p.DaysLeft != nil || p.Total != 300<<40 || p.Used != 119<<40 {
		t.Errorf("stale pool: stale %v days %v total %v used %v", p.Stale, p.DaysLeft, p.Total, p.Used)
	}
}

func TestMissingPools(t *testing.T) {
	pm := capacitySources[0]
	pools := []Pool{{Platform: "powermax", Array: "000120000001", Name: "SRP_1"}, {Platform: "powermax", Array: "000120000003", Name: "SRP_1"}}
	known := map[string]string{"000120000001": "u1", "000120000002": "u2", "000120000003": "u3", "000120000007": "u2"}
	many := map[string]string{}
	for i := range 10 {
		many[fmt.Sprintf("0001200000%02d", i+10)] = "u"
	}
	for _, c := range []struct {
		name  string
		pools []Pool
		known map[string]string
		want  string
	}{
		{"platform not on site", nil, nil, ""},
		{"snapshot not loaded, no pools", nil, map[string]string{}, "PowerMax: no data from the Unisphere collector (sanset_powermax_srp_used_bytes). Totals and forecasts leave PowerMax out."},
		{"snapshot not loaded, some pools", pools, map[string]string{}, ""},
		{"no pools at all", nil, known, "PowerMax: no data from the Unisphere collector (sanset_powermax_srp_used_bytes). Totals and forecasts leave PowerMax out."},
		{"all there", pools, map[string]string{"000120000001": "u1", "000120000003": "u3"}, ""},
		{"two arrays missing", pools, known, "PowerMax: no pool numbers from the Unisphere collector for 2 of 4 arrays (000120000002, 000120000007). Totals leave them out."},
		{"long list cut", pools, many, "PowerMax: no pool numbers from the Unisphere collector for 10 of 10 arrays (000120000010, 000120000011, 000120000012, 000120000013, 000120000014, 000120000015 and 4 more). Totals leave them out."},
	} {
		if got := missingPools(pm, c.pools, c.known); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
	if got := missingPools(capacitySources[2], []Pool{{Array: "cl1"}}, map[string]string{"cl1": "harvest", "cl2": "harvest"}); !strings.Contains(got, "1 of 2 clusters (cl2)") {
		t.Errorf("ontap: %q", got)
	}
}

// Report: protection TB is 2^40 bytes like every size in SANset (it was 10^12,
// 9% low), and the capacity section says when pools are too new for a trend
// instead of only "No pool fills within 90 days".
func TestReportCapacityUnitsAndCaveats(t *testing.T) {
	in := &reportIn{day: reportDay{Today: true}}
	in.prot = &protResp{Counts: map[string]ProtCount{"powermax": {Gaps: 2, Bytes: 3 << 40}, "netapp": {Gaps: 1, Bytes: 1 << 40}},
		Owners: []ProtOwner{{Owner: "ORA", Gaps: 2, Bytes: 3 << 40}}}
	sec := protectionSection(in)
	if got := sec.Counts[1]; got.Unit != "TB" || got.N != 4 {
		t.Errorf("TB with no copy = %v %s, want 4 TB", got.N, got.Unit)
	}
	if got := sec.Tables[0].Rows[0][2]; got != "3.0" {
		t.Errorf("owner TB %q, want 3.0", got)
	}

	// No OpenShift volume read: no "OpenShift PVs on them: 0" tile.
	for _, c := range sec.Counts {
		if strings.HasPrefix(c.Label, "OpenShift") {
			t.Errorf("OpenShift count without OpenShift: %+v", c)
		}
	}
	in.prot.Counts["openshift"] = ProtCount{Gaps: 0}
	if sec = protectionSection(in); sec.Counts[len(sec.Counts)-1].Label != "OpenShift PVs on them" {
		t.Errorf("OpenShift read, count missing: %+v", sec.Counts)
	}
	delete(in.prot.Counts, "openshift")

	in.capa = &capacityResp{Pools: []Pool{
		{Platform: "powermax", Array: "1", Name: "SRP_1", Used: 1, Total: 2, New: true},
		{Platform: "powermax", Array: "2", Name: "SRP_1", Used: 1, Total: 2, New: true},
		{Platform: "ontap", Array: "c", Name: "a", Used: 1, Total: 2, Stale: true},
	}, NoData: []string{"PowerMax: no pool numbers from the Unisphere collector for 1 of 3 arrays (3). Totals leave them out."}}
	sec = capacitySection(in)
	for _, want := range []string{"2 pools have under 7 days of history: no forecast for them yet.", "1 pool has no numbers since before yesterday", "for 1 of 3 arrays"} {
		if !strings.Contains(sec.Note, want) {
			t.Errorf("capacity note %q lacks %q", sec.Note, want)
		}
	}
	if c := capacityCaveats(&capacityResp{Pools: []Pool{{Total: 1}}}); len(c) != 0 {
		t.Errorf("caveats for a pool with a trend: %v", c)
	}
}

// A pool at 95% or more is full now: the report and the brief say so (Home
// said "2 pools full" while both said no pool fills within 30 or 90 days).
func TestReportAndBriefFullPools(t *testing.T) {
	d := func(v float64) *float64 { return &v }
	in := &reportIn{day: reportDay{Today: true}, capa: &capacityResp{Pools: []Pool{
		{Platform: "powerflex", Array: "pflex-04", Name: "SP-SSD-1", Used: 97, Total: 100},
		{Platform: "powermax", Array: "000120000001", Name: "SRP_1", Used: 50, Total: 100, DaysLeft: d(12)},
		{Platform: "ontap", Array: "ntap-01", Name: "aggr1", Used: 10, Total: 100},
	}}}
	sec := capacitySection(in)
	if c := sec.Counts[0]; c.Label != "Pools full now" || c.N != 1 || c.Level != "crit" {
		t.Errorf("full now: %+v", c)
	}
	if c := sec.Counts[1]; c.N != 1 {
		t.Errorf("within 30 days: %+v", c)
	}
	if !strings.HasPrefix(sec.Summary, "1 pools full now,") {
		t.Errorf("summary %q", sec.Summary)
	}
	if len(sec.Tables) == 0 || sec.Tables[0].Title != "Full now" || sec.Tables[0].Rows[0][0] != "PowerFlex pflex-04 SP-SSD-1" || !strings.HasPrefix(sec.Tables[0].Rows[0][1], "97% of") {
		t.Errorf("tables %+v", sec.Tables)
	}
	var notes []string
	r := briefRunway(&briefIn{capa: in.capa}, &notes)
	if len(r) != 2 || r[0].Text != "PowerFlex pflex-04 pool SP-SSD-1 is full (97% used)" || r[0].Link != "/capacity?pool=powerflex%2Fpflex-04%2FSP-SSD-1" ||
		!strings.Contains(r[1].Text, "full in 12 days") {
		t.Errorf("brief runway %+v", r)
	}
	if h := strings.Join(runwayHeadline(r), " "); h != "1 pool full now. 1 pool full within 30 days." {
		t.Errorf("brief headline %q", h)
	}
	in.capa.Pools = in.capa.Pools[2:]
	if sec := capacitySection(in); sec.Summary != "No pool is full or fills within 90 days." {
		t.Errorf("calm summary %q", sec.Summary)
	}
}

// "Nothing has sat idle for 30 days" says what it cannot see yet.
func TestIdleCaveats(t *testing.T) {
	if c := idleCaveats(nil, nil); len(c) != 0 {
		t.Errorf("calm: %v", c)
	}
	got := strings.Join(idleCaveats(map[string]int{"powerflex": 640}, map[string]int{"netapp": 72}), " ")
	if got != "640 objects with no I/O so far, but under 30 days of numbers: not counted yet. 72 objects with no I/O numbers at all: not judged." {
		t.Errorf("%q", got)
	}
	if got := idleCaveats(map[string]int{"powermax": 1}, nil); got[0] != "1 object with no I/O so far, but under 30 days of numbers: not counted yet." {
		t.Errorf("%q", got)
	}
}

// A pool read 6 hours ago is "last known, 6 h old": it keeps its numbers, says so, and raises no alert samples.
func TestCapacityOldHoursPool(t *testing.T) {
	now := time.Now()
	end := now.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
	newest := now.Add(-6 * time.Hour).Unix()
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		var vals []string
		for d := 0; d < 20; d++ {
			vals = append(vals, fmt.Sprintf(`[%d,"%d"]`, end.Unix()-int64(20-d)*86400, (100+d*3)<<40))
		}
		switch {
		case strings.Contains(q, "tlast_over_time"):
			fmt.Fprintf(w, `{"status":"success","data":{"result":[{"metric":{"array":"A","srp":"SRP_1"},"values":[[%d,"%d"]]}]}}`, now.Unix(), newest)
		case strings.Contains(q, "sanset_powermax_srp_used_bytes"):
			fmt.Fprintf(w, `{"status":"success","data":{"result":[{"metric":{"array":"A","srp":"SRP_1"},"values":[%s]}]}}`, strings.Join(vals, ","))
		case strings.Contains(q, "sanset_powermax_srp_capacity_bytes"):
			fmt.Fprintf(w, `{"status":"success","data":{"result":[{"metric":{"array":"A","srp":"SRP_1"},"values":[[%d,"%d"]]}]}}`, now.Unix(), 300<<40)
		default:
			w.Write([]byte(`{"status":"success","data":{"result":[]}}`))
		}
	}))
	defer vm.Close()
	s := &Server{Metrics: &VMClient{URL: vm.URL}}
	resp := s.loadCapacity(t.Context(), "90d", 90, now)
	if len(resp.Pools) != 1 || resp.Pools[0].AgeHours < 5 || resp.Pools[0].AgeHours > 7 {
		t.Fatalf("pools %+v", resp.Pools)
	}
	if n := resp.Pools[0].oldNote(); !strings.Contains(n, "last known") {
		t.Errorf("note %q", n)
	}
	if got := strings.Join(capacityCaveats(resp), " "); !strings.Contains(got, "hours old") {
		t.Errorf("caveats %q", got)
	}
	smp, _ := RunwaySamples(t.Context(), &VMClient{URL: vm.URL}, now)
	for _, x := range smp {
		if strings.Contains(x.Name, "capacity_days_left") || strings.Contains(x.Name, "used_ratio") {
			t.Errorf("old pool raised %s", x.Name)
		}
	}
}
