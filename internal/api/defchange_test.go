package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/defchange"
)

func TestDefBaselines(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	at := now.Add(-3 * 24 * time.Hour)
	set := defchange.NewSet([]defchange.Marker{
		{Platform: defchange.PlatPowerMax, System: "A1", Family: defchange.FamLatency, Status: defchange.Marked, At: at, Before: 1, After: 2},
		{Platform: defchange.PlatONTAP, System: "na1", Family: defchange.FamCapacity, Status: defchange.Marked, At: at, Before: 10, After: 12},
		{Platform: defchange.PlatONTAP, System: "na2", Family: defchange.FamLatency, Status: defchange.Expected, At: at},
	})
	// Seasonal normals: a week before the change reads x2; after it, as is; unmeasured: left out.
	for _, tc := range []struct {
		kind, sys string
		end       time.Time
		f         float64
		drop      bool
	}{
		{"sg", "A1", now.Add(-7 * 24 * time.Hour), 2, false},
		{"sg", "A1", now.Add(-time.Hour), 1, false},
		{"sg", "A2", now.Add(-7 * 24 * time.Hour), 1, false},
		{"ontap", "na2", now.Add(-7 * 24 * time.Hour), 1, true},
		{"vm", "A1", now.Add(-7 * 24 * time.Hour), 1, false},
	} {
		if f, drop := defRebase(set, tc.kind, tc.sys, tc.end, now); f != tc.f || drop != tc.drop {
			t.Errorf("rebase %s %s: %v %v, want %v %v", tc.kind, tc.sys, f, drop, tc.f, tc.drop)
		}
	}
	if v, drop := defRebaseMedian(set, "sg", "A1", 1.1, now); drop || v != 2.2 {
		t.Errorf("median: %v %v", v, drop)
	}
	// Runway: 30 days growing 1 a day, then the step: fitted on the days after it only.
	p := Pool{Platform: defchange.PlatONTAP, Array: "na1", Name: "aggr1", Total: 1000}
	day := 86400.0
	for i := 30; i >= 0; i-- {
		t0 := float64(now.Truncate(24*time.Hour).Unix()) - float64(i)*day
		v := 500 - float64(i)
		if t0 >= float64(at.Unix()) {
			v += 100
		}
		p.History = append(p.History, [2]float64{t0, v})
	}
	q := p
	forecast(&q)
	defForecast(set, &p)
	if p.DefChange == nil || !p.New {
		t.Errorf("runway after the step: %d days only, want no trend yet (New) and the mark; got %+v", 3, p)
	}
	if q.GrowthPerDay < 2 {
		t.Errorf("without the marker the step reads as growth: %.2f a day", q.GrowthPerDay)
	}
	// Decay: a pool row on na1 is left out; a latency row on A1 too; IOPS rows stay.
	if decayDefChange(set, "pool_growth", "na1", now.Add(-35*24*time.Hour), now) == nil ||
		decayDefChange(set, "sg_lat", "A1", now.Add(-35*24*time.Hour), now) == nil ||
		decayDefChange(set, "sg_iops", "A1", now.Add(-35*24*time.Hour), now) != nil {
		t.Error("decay rows")
	}
}

// fakeDefStep answers the alert replay: one storage group over 2 ms from an
// upgrade on, and the version history of that upgrade.
type fakeDefStep struct{ at time.Time }

func (f *fakeDefStep) QueryRange(_ context.Context, q string, start, end time.Time, step time.Duration) ([]Series, error) {
	var pts [][2]float64
	ver := func(v string, on func(t time.Time) bool) Series {
		s := Series{Labels: map[string]string{"array": "A1", "ucode": v}}
		for t := start; !t.After(end); t = t.Add(step) {
			if on(t) {
				s.Points = append(s.Points, [2]float64{float64(t.Unix()), 1})
			}
		}
		return s
	}
	switch {
	case strings.Contains(q, "sanset_powermax_array_info"):
		return []Series{ver("6079.125.0", func(t time.Time) bool { return t.Before(f.at) }), ver("6079.175.0", func(t time.Time) bool { return !t.Before(f.at) })}, nil
	case strings.Contains(q, ") > 2"):
		for t := start; !t.After(end); t = t.Add(step) {
			if !t.Before(f.at) {
				pts = append(pts, [2]float64{float64(t.Unix()), 3})
			}
		}
		return []Series{{Labels: map[string]string{"array": "A1", "id": "SG1"}, Points: pts}}, nil
	case strings.Contains(q, "write_response_time"), strings.Contains(q, "host_ios"), strings.Contains(q, "host_mbs"):
		v := 1.0
		if strings.Contains(q, "host_") {
			v = 500
		}
		for t := start; !t.After(end); t = t.Add(step) {
			x := v
			if strings.Contains(q, "write_response_time") && !t.Before(f.at) {
				x = 3
			}
			pts = append(pts, [2]float64{float64(t.Unix()), x})
		}
		return []Series{{Labels: map[string]string{"array": "A1"}, Points: pts}}, nil
	}
	return nil, nil
}

// The alert-draft replay lists a firing that starts at a definition change but does not count it.
func TestDefAlertReplay(t *testing.T) {
	SetDefChange(config.DefChange{})
	f := &fakeDefStep{at: time.Now().Add(-3 * 24 * time.Hour).Truncate(time.Hour)}
	s := &Server{Metrics: &VMClient{Direct: f}}
	bt, err := s.backtest(context.Background(), "max by (array, id) (sanset_powermax_storage_group_write_response_time)", ">", 2, 15*time.Minute, 7, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if bt.Fired != 0 || bt.DefChanged != 1 || len(bt.Firings) != 1 || bt.Firings[0].DefChange == "" || bt.Verdict != "never" {
		t.Fatalf("replay: fired %d, def %d, firings %+v, verdict %s", bt.Fired, bt.DefChanged, bt.Firings, bt.Verdict)
	}
}
