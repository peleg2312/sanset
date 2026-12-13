package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/incidents"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestParsePeriod(t *testing.T) {
	now := time.Date(2026, 12, 7, 14, 30, 0, 0, time.UTC)
	for _, c := range []struct {
		in     string
		ok     bool
		days   int
		hasErr bool
	}{
		{"", false, 0, false}, {"day", false, 0, false}, {"week", true, 7, false}, {"month", true, 30, false},
		{"monthly", true, 30, false}, {"year", false, 0, true},
	} {
		w, ok, err := parsePeriod(c.in, now)
		if ok != c.ok || (err != nil) != c.hasErr || w.Days != c.days {
			t.Errorf("%q: %+v %v %v", c.in, w, ok, err)
			continue
		}
		if ok && (!w.To.Equal(now.Truncate(time.Hour)) || w.To.Sub(w.From) != w.From.Sub(w.PrevFrom) || !w.PrevTo.Equal(w.From)) {
			t.Errorf("%q: window %+v", c.in, w)
		}
	}
}

func TestGroupedCount(t *testing.T) {
	for _, c := range []struct {
		detail, act string
		want        int
	}{
		{"HBA not logged in: 4,651 HBAs on 2,330 hosts cleared: a, b", "cleared", 4651},
		{"Single fabric: 12 appeared: h1, h2", "appeared", 12},
		{"Single fabric (esx01 in vc1): one HBA", "appeared", 1},
	} {
		if got := groupedCount(c.detail, c.act); got != c.want {
			t.Errorf("%q: %d, want %d", c.detail, got, c.want)
		}
	}
}

func TestAvailOf(t *testing.T) {
	to := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	w := periodWin{Period: "week", Days: 7, To: to, From: to.Add(-7 * 24 * time.Hour), PrevTo: to.Add(-7 * 24 * time.Hour), PrevFrom: to.Add(-14 * 24 * time.Hour)}
	step := time.Hour
	mk := func(down func(ts time.Time) bool, from time.Time) [][2]float64 {
		var p [][2]float64
		for ts := from.Add(step); !ts.After(to); ts = ts.Add(step) {
			last := ts.Add(-time.Minute)
			if down(ts) {
				last = ts.Add(-3 * time.Hour)
			}
			p = append(p, [2]float64{float64(ts.Unix()), float64(last.Unix())})
		}
		return p
	}
	// a: fine; b: down 6 hours in this period; c: new 2 days ago (no previous period).
	ser := []availSeries{
		{Type: "unisphere", Name: "a", Points: mk(func(time.Time) bool { return false }, w.PrevFrom)},
		{Type: "unisphere", Name: "b", Points: mk(func(ts time.Time) bool { return ts.After(to.Add(-30*time.Hour)) && !ts.After(to.Add(-24*time.Hour)) }, w.PrevFrom)},
		{Type: "aria", Name: "c", Points: mk(func(time.Time) bool { return false }, to.Add(-48*time.Hour))},
	}
	got := availOf(ser, w, step)
	if len(got) != 3 || got[0].Name != "b" || got[0].LongestMin != 360 || got[0].Prev == nil || *got[0].Prev != 100 {
		t.Fatalf("availOf: %+v", got)
	}
	if want := 100 * float64(168-6) / 168; got[0].Pct != want {
		t.Errorf("b: %.3f, want %.3f", got[0].Pct, want)
	}
	for _, a := range got[1:] {
		if a.Pct != 100 || (a.Name == "c") != (a.Prev == nil) {
			t.Errorf("%+v", a)
		}
	}
}

func TestBuildPeriod(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 10, 0, 0, time.UTC)
	w, _, _ := parsePeriod("week", now)
	end := w.To.Add(-2 * time.Hour)
	in := &periodIn{win: w,
		owners:    []OwnerCap{{Owner: "ORA", Used: f64(10 << 40), Growth: f64(2 << 40)}, {Owner: "SAP", Used: f64(5 << 40), Growth: f64(1 << 40)}},
		ownerPrev: map[string]*float64{"ORA": f64(1 << 40)},
		runway:    map[string]float64{"ORA": 21}, runwayPool: map[string]string{"ORA": "000197900412 SRP_1"},
		pools: []Pool{{DaysLeft: f64(21)}, {DaysLeft: f64(60)}},
		vmH:   map[string]float64{"vc1/ora01": 12, "vc2/ora01": 3}, vmHPrev: map[string]float64{"vc1/ora01": 2},
		grpH: map[string]float64{"000197900412/SG_ORA": 10, "000197900413/SG_X": 1},
		incs: []*incidents.Incident{
			{ID: "INC-1", Title: "Busy FE directors on 412", Start: w.From.Add(time.Hour), End: &end, Members: []incidents.Signal{{Key: "rc:director:000197900412", Source: incidents.SrcRootCause}}},
			{ID: "INC-2", Title: "Grafana", Start: w.PrevFrom.Add(time.Hour), Members: []incidents.Signal{{Key: "grafana:x", Source: incidents.SrcGrafana, Labels: map[string]string{"alertname": "VMDiskLatencyHigh"}}}},
		},
		finds: []topology.Finding{{Check: "host_one_fabric", Object: "c/h", FirstSeen: w.From.Add(time.Hour).Format(time.RFC3339)}},
		prob:  [2][2]int{{3, 5}, {1, 0}},
		avail: []srcAvail{{Type: "unisphere", Name: "unis02", Pct: 97.5, Prev: f64(100), LongestMin: 45}, {Type: "aria", Name: "aria1", Pct: 100}},
		kinds: map[string]int{"zone": 4, "login": 20}, kPrev: map[string]int{"zone": 1}, total: [2]int{24, 1},
		notable: []topology.Change{{At: w.To.Add(-time.Hour).Format(time.RFC3339), Kind: "zone", Object: "z1", Detail: "zone created"}},
	}
	r := buildPeriod(in, now)
	if len(r.Sections) != 6 || len(r.Headline) < 6 {
		t.Fatalf("sections %d headline %+v", len(r.Sections), r.Headline)
	}
	md := r.Markdown()
	for _, want := range []string{
		"SANset weekly report", "VM-hours slow: 15 (previous 2)", "Incidents opened: 1 (previous 1)", "Busy FE directors", "Grafana alert: VMDiskLatencyHigh",
		"| ORA | 10.0 TB | +2.0 TB | +1.0 TB | 21 days | 000197900412 SRP_1 |", "| ora01 | vc1 | 12 | 2 |", "| ora01 | vc2 | 3 | 0 |",
		"Source availability: 98.7% (previous 100.0%)", "| unis02 | unisphere | 97.5% | 100.0% | 45 min |", "Problems fixed 5 (previous 0)", "Check findings new: 1 (previous 0)",
		"| 000197900412 | 10 | 1 | 0 |", "Changes: 24 (previous 1)",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown lacks %q:\n%s", want, md)
		}
	}
	csv := r.CSV()
	if !strings.Contains(csv, "Time spent slow,VM-hours slow,15,2,") || !strings.Contains(csv, "Capacity by owner: Owners growing fastest") {
		t.Errorf("csv:\n%s", csv)
	}
	// A month: closed incidents are kept 30 days, so no previous month.
	mw, _, _ := parsePeriod("month", now)
	in.win = mw
	mr := buildPeriod(in, now)
	for _, c := range mr.Headline {
		if c.Label == "Incidents opened" && c.Prev != nil {
			t.Errorf("month compares incidents: %+v", c)
		}
	}
}

// TestDemoPeriodReport: the weekly and monthly report on the demo estate,
// every section with numbers, the second read from the cache.
func TestDemoPeriodReport(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	_, h := demoReportServer(t)
	for _, p := range []string{"week", "month"} {
		var r PeriodReport
		t0 := time.Now()
		if code := get(t, h, "/api/report?period="+p, &r); code != 200 {
			t.Fatalf("%s: %d", p, code)
		}
		cold := time.Since(t0)
		t0 = time.Now()
		get(t, h, "/api/report?period="+p, &r)
		if warm := time.Since(t0); warm > 300*time.Millisecond {
			t.Errorf("%s warm: %v", p, warm)
		}
		t.Logf("%s cold %v", p, cold)
		var b strings.Builder
		for _, s := range r.Sections {
			if s.Note != "" && strings.Contains(s.Note, "unavailable") {
				t.Errorf("%s %s: %s", p, s.ID, s.Note)
			}
			if s.ID != "changes" && s.ID != "checks" && len(s.Tables) == 0 {
				t.Errorf("%s %s: no table (%s %s)", p, s.ID, s.Summary, s.Note)
			}
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/report?period="+p+"&format=md", nil))
		b.WriteString(rec.Body.String())
		for _, want := range []string{"Owners growing fastest", "Storage groups slow longest", "Top causes", "| unis02 | unisphere |"} {
			if !strings.Contains(b.String(), want) {
				t.Errorf("%s: no %q", p, want)
			}
		}
		if testing.Verbose() && p == "week" {
			t.Log(b.String())
		}
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/report?period="+p+"&format=csv", nil))
		if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/csv") || !strings.Contains(rec.Body.String(), "Section,Measure") {
			t.Errorf("csv: %d %s", rec.Code, rec.Body.String()[:min(200, rec.Body.Len())])
		}
	}
}

// demoReportServer is the demo estate (2,400 VMs) with metrics, the
// incident history and four sources, for the report and ticket tests.
func demoReportServer(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	dm := &demo.Metrics{E: e, NoBaselines: true, Sources: []demo.Source{{Type: "unisphere", Name: "unis01"}, {Type: "unisphere", Name: "unis02"}, {Type: "aria", Name: "aria-01"}}}
	for _, sw := range e.MDS {
		dm.Sources = append(dm.Sources, demo.Source{Type: "mds", Name: sw})
	}
	vm := httptest.NewServer(dm)
	t.Cleanup(vm.Close)
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	ic := &IncidentConf{Engine: &incidents.Engine{Store: &MemStore{}, Self: "api-0", ReadEvery: time.Nanosecond}, Seed: e.IncidentHistory(time.Now())}
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}, Incidents: ic}
	h := srv.Handler()
	if err := srv.SeedIncidents(context.Background(), ic.Seed); err != nil {
		t.Fatal(err)
	}
	return srv, h
}
