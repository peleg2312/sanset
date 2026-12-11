package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/defchange"
	"github.com/peleg2312/sanset/internal/sources/ontap"
)

// fakeTakeover is ONTAP cluster na1: node n3 fails (taken over by n4,
// version unchanged) from failFrom to failTo, its LUN latency up meanwhile.
// With upAt set, node n1 is upgraded 9.15.1 -> 9.18.1 (taken over 30
// minutes before, giveback at upAt) and its latency steps from 1 to 2 ms
// with IOPS steady: a definition change.
type fakeTakeover struct {
	upAt             time.Time
	failFrom, failTo time.Time
}

func (f *fakeTakeover) QueryRange(_ context.Context, q string, start, end time.Time, step time.Duration) ([]Series, error) {
	in := func(t, a, b time.Time) bool { return !t.Before(a) && !t.After(b) }
	gen := func(l map[string]string, v func(t time.Time) float64) Series {
		s := Series{Labels: l}
		for t := start; !t.After(end); t = t.Add(step) {
			if x := v(t); x > 0 {
				s.Points = append(s.Points, [2]float64{float64(t.Unix()), x})
			}
		}
		return s
	}
	node := func(n string, kv ...string) map[string]string {
		l := map[string]string{"cluster": "na1", "node": n}
		for i := 0; i+1 < len(kv); i += 2 {
			l[kv[i]] = kv[i+1]
		}
		return l
	}
	one := func(on bool) float64 {
		if on {
			return 1
		}
		return 0
	}
	up := !f.upAt.IsZero()
	switch {
	case q == defNodeVersionQuery:
		out := []Series{
			gen(node("n1", "version", "NetApp Release 9.15.1"), func(t time.Time) float64 { return one(!up || t.Before(f.upAt)) }),
			gen(node("n2", "version", "NetApp Release 9.15.1"), func(time.Time) float64 { return 1 }),
			gen(node("n3", "version", "NetApp Release 9.15.1"), func(time.Time) float64 { return 1 }),
			gen(node("n4", "version", "NetApp Release 9.15.1"), func(time.Time) float64 { return 1 }),
		}
		if up {
			out = append(out, gen(node("n1", "version", "NetApp Release 9.18.1"), func(t time.Time) float64 { return one(!t.Before(f.upAt)) }))
		}
		return out, nil
	case q == defDownStateQuery:
		out := []Series{gen(node("n3", "ha_partner", "n4"), func(t time.Time) float64 { return one(in(t, f.failFrom, f.failTo)) })}
		if up {
			out = append(out, gen(node("n1", "ha_partner", "n2"), func(t time.Time) float64 { return one(in(t, f.upAt.Add(-30*time.Minute), f.upAt.Add(-time.Minute))) }))
		}
		return out, nil
	case strings.Contains(q, "lun_avg_write_latency") && strings.Contains(q, ") > "):
		// the alert replay: n3's LUN during its failure, n1's after its upgrade
		out := []Series{gen(node("n3", "lun", "L3"), func(t time.Time) float64 { return 5 * one(in(t, f.failFrom, f.failTo)) })}
		if up {
			out = append(out, gen(node("n1", "lun", "L1"), func(t time.Time) float64 { return 5 * one(!t.Before(f.upAt)) }))
		}
		return out, nil
	case strings.Contains(q, "lun_avg_write_latency"):
		return []Series{
			gen(node("n1"), func(t time.Time) float64 {
				if up && !t.Before(f.upAt) {
					return 2
				}
				return 1
			}),
			gen(node("n3"), func(t time.Time) float64 { return 1 + 4*one(in(t, f.failFrom, f.failTo)) }),
		}, nil
	case strings.Contains(q, "lun_read_ops"), strings.Contains(q, "lun_write_ops"), strings.Contains(q, "lun_read_data"), strings.Contains(q, "lun_write_data"):
		return []Series{gen(node("n1"), func(time.Time) float64 { return 500 }), gen(node("n3"), func(time.Time) float64 { return 500 })}, nil
	}
	return nil, nil
}

// An unplanned takeover (n3 fails, version unchanged) is never a marker: its
// numbers count, it is an ONTAP event that says so and an incident signal.
func TestTakeoverFailureIsReal(t *testing.T) {
	SetDefChange(config.DefChange{})
	now := time.Now().Truncate(time.Minute)
	f := &fakeTakeover{failFrom: now.Add(-3 * time.Hour), failTo: now.Add(-2*time.Hour - 20*time.Minute)}
	vc := &VMClient{Direct: f}
	r := computeDefChanges(context.Background(), vc, nil, now, config.DefChange{}, map[string]defchange.Marker{})
	if len(r.Markers) != 0 || len(r.Upgrades) != 0 {
		t.Fatalf("a failure made markers %+v / upgrades %+v", r.Markers, r.Upgrades)
	}
	if len(r.Takeovers) != 1 || r.Takeovers[0].Upgrade || r.Takeovers[0].Object != "n3" ||
		r.Takeovers[0].Text != "node n3 taken over by n4 (not an upgrade: version unchanged, 9.15.1)" {
		t.Fatalf("takeovers %+v", r.Takeovers)
	}
	// Baselines: nothing to leave out.
	set := defchange.NewSet(r.Markers)
	if fac, drop := defRebase(set, "ontap", "na1", now.Add(-7*24*time.Hour), now); drop || fac != 1 {
		t.Errorf("rebase %v %v", fac, drop)
	}
	// ONTAP events: the takeover, in plain words.
	s := &Server{Metrics: vc}
	ev, err := s.ontapEventsFor(context.Background(), "24h", "", ontap.EventFilter{})
	if err != nil || len(ev.Items) != 1 {
		t.Fatalf("ontap events %+v %v", ev, err)
	}
	if e := ev.Items[0]; e.Category != "ha" || e.Node != "n3" || e.Active || !strings.Contains(e.Text, "not an upgrade: version unchanged") {
		t.Errorf("event %+v", e)
	}
	// Incidents: a signal right after the giveback, gone later.
	evs, _ := s.haTakeoverEvents(24*time.Hour, "24h")
	if sig := takeoverSignals(evs, f.failTo.Add(15*time.Minute), nil); len(sig) != 1 || sig[0].Element != "ontap:na1" || !strings.Contains(sig[0].Title, "not an upgrade") {
		t.Errorf("signals %+v", sig)
	}
	if sig := takeoverSignals(evs, now, nil); len(sig) != 0 {
		t.Errorf("signal two hours after the giveback: %+v", sig)
	}
}

// n1 is upgraded (marked); n3, not upgrading, fails 20 minutes after n1's
// giveback, inside the mixed-version window. n3's takeover is a real event
// and its alert firing counts; only n1's firing is the definition change.
func TestTakeoverDuringUpgradeCounts(t *testing.T) {
	SetDefChange(config.DefChange{})
	now := time.Now().Truncate(time.Hour)
	upAt := now.Add(-3 * 24 * time.Hour)
	f := &fakeTakeover{upAt: upAt, failFrom: upAt.Add(20 * time.Minute), failTo: upAt.Add(60 * time.Minute)}
	vc := &VMClient{Direct: f}
	r := computeDefChanges(context.Background(), vc, nil, now, config.DefChange{}, map[string]defchange.Marker{})
	var n1 *defchange.Marker
	for i, m := range r.Markers {
		if m.Object == "n3" {
			t.Errorf("a marker on n3, which did not upgrade: %+v", m)
		}
		if m.Object == "n1" && m.Family == defchange.FamLatency {
			n1 = &r.Markers[i]
		}
	}
	if n1 == nil || n1.Status != defchange.Marked {
		t.Fatalf("n1's upgrade not marked: %+v", r.Markers)
	}
	var planned, unplanned int
	for _, o := range r.Takeovers {
		if o.Upgrade {
			planned++
		} else if o.Object == "n3" {
			unplanned++
		}
	}
	if planned != 1 || unplanned != 1 {
		t.Errorf("takeovers %+v", r.Takeovers)
	}
	// The alert replay: n3's firing near n1's marker counts.
	s := &Server{Metrics: vc}
	bt, err := s.backtest(context.Background(), "max by (cluster, node, lun) (lun_avg_write_latency)", ">", 3, 15*time.Minute, 7, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if bt.Fired != 1 || bt.DefChanged != 1 {
		t.Errorf("replay: fired %d (want n3's failure), definition change %d (want n1's): %+v", bt.Fired, bt.DefChanged, bt.Firings)
	}
}
