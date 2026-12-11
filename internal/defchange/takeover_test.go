package defchange

import (
	"strings"
	"testing"
	"time"
)

// A takeover is not an upgrade: only a change of the node's own version
// across it is. Each case: version series and not-up samples of cluster
// na1; what Rolling makes of the versions and what Takeovers says of each
// not-up span.
func TestTakeoverNotUpgrade(t *testing.T) {
	old, nw := "NetApp Release 9.15.1P2: Tue Oct", "NetApp Release 9.18.1: Mon Dec"
	type want struct {
		node     string
		from     int
		upgrade  bool
		textHas  string
		isActive bool
	}
	for _, tc := range []struct {
		name     string
		vers     []VersionSeries
		downs    []NodeDown
		upgrades []string // nodes with an object upgrade
		takes    []want
	}{
		{
			name: "failure: takeover and giveback, same version",
			vers: []VersionSeries{
				{System: "na1", Member: "n1", Version: old, Times: steps10(0, 400)},
				{System: "na1", Member: "n2", Version: old, Times: steps10(0, 400)},
			},
			downs: []NodeDown{{System: "na1", Member: "n1", Partner: "n2", Times: steps10(200, 205)}},
			takes: []want{{"n1", 200, false, "node n1 taken over by n2 (not an upgrade: version unchanged, 9.15.1P2)", false}},
		},
		{
			name: "upgrade: the node's version changes across its takeover",
			vers: []VersionSeries{
				{System: "na1", Member: "n1", Version: old, Times: steps10(0, 99)},
				{System: "na1", Member: "n1", Version: nw, Times: steps10(100, 400)},
				{System: "na1", Member: "n2", Version: old, Times: steps10(0, 400)},
			},
			downs:    []NodeDown{{System: "na1", Member: "n1", Partner: "n2", Times: steps10(97, 100)}},
			upgrades: []string{"n1"},
			takes:    []want{{"n1", 97, true, "for the upgrade 9.15.1P2 -> 9.18.1", false}},
		},
		{
			name: "a non-upgrading node fails inside another node's mixed-version window",
			vers: []VersionSeries{
				{System: "na1", Member: "n1", Version: old, Times: steps10(0, 99)},
				{System: "na1", Member: "n1", Version: nw, Times: steps10(100, 400)},
				{System: "na1", Member: "n2", Version: old, Times: steps10(0, 105)},
				{System: "na1", Member: "n2", Version: nw, Times: steps10(106, 400)},
				{System: "na1", Member: "n3", Version: old, Times: steps10(0, 400)},
				{System: "na1", Member: "n4", Version: old, Times: steps10(0, 400)},
			},
			downs: []NodeDown{
				{System: "na1", Member: "n1", Partner: "n2", Times: steps10(97, 100)},
				{System: "na1", Member: "n2", Partner: "n1", Times: steps10(102, 106)},
				{System: "na1", Member: "n3", Partner: "n4", Times: steps10(103, 108)}, // a panic, between n1 and n2
			},
			upgrades: []string{"n1", "n2"},
			takes: []want{{"n1", 97, true, "upgrade", false}, {"n2", 102, true, "upgrade", false},
				{"n3", 103, false, "not an upgrade", false}},
		},
		{
			name: "a node fails right after its own upgrade: the second takeover is real",
			vers: []VersionSeries{
				{System: "na1", Member: "n1", Version: old, Times: steps10(0, 99)},
				{System: "na1", Member: "n1", Version: nw, Times: steps10(100, 400)},
				{System: "na1", Member: "n2", Version: nw, Times: steps10(0, 400)},
			},
			downs:    []NodeDown{{System: "na1", Member: "n1", Partner: "n2", Times: append(steps10(97, 100), steps10(108, 112)...)}},
			upgrades: []string{"n1"},
			takes: []want{{"n1", 97, true, "upgrade", false},
				{"n1", 108, false, "not an upgrade: version unchanged, 9.18.1", false}},
		},
		{
			name: "still taken over now, same version, partner unknown",
			vers: []VersionSeries{
				{System: "na1", Member: "n1", Version: old, Times: steps10(0, 400)},
			},
			downs: []NodeDown{{System: "na1", Member: "n1", Times: steps10(390, 400)}},
			takes: []want{{"n1", 390, false, "taken over by its HA partner (not an upgrade", true}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ups := Rolling(PlatONTAP, tc.vers)
			var got []string
			for _, u := range ups {
				if u.Scope == ScopeObject {
					got = append(got, u.Object)
				}
			}
			if strings.Join(got, ",") != strings.Join(tc.upgrades, ",") {
				t.Errorf("object upgrades %v, want %v (a takeover alone is never one)", got, tc.upgrades)
			}
			ts := Takeovers(tc.vers, tc.downs, 10*time.Minute)
			if len(ts) != len(tc.takes) {
				t.Fatalf("takeovers %+v, want %d", ts, len(tc.takes))
			}
			for i, w := range tc.takes {
				o := ts[i]
				if o.Object != w.node || !o.From.Equal(at10(w.from)) || o.Upgrade != w.upgrade || o.Active != w.isActive || !strings.Contains(o.Text, w.textHas) {
					t.Errorf("takeover %d: %+v, want %+v", i, o, w)
				}
			}
			real := 0
			for _, w := range tc.takes {
				if !w.upgrade {
					real++
				}
			}
			if n := len(Unplanned(ts)); n != real {
				t.Errorf("unplanned %d, want %d", n, real)
			}
		})
	}
}

// The 30-minute pad and the 1-hour join only ever extend the span of a node
// whose version changed, and only with other nodes whose version changed:
// a failure of n3 next to n1's upgrade does not change n1's quiet span, and
// n3 has no span of its own.
func TestQuietOnlyVersionChanges(t *testing.T) {
	old, nw := "9.15.1P2", "9.18.1"
	base := []VersionSeries{
		{System: "na1", Member: "n1", Version: old, Times: steps10(0, 99)},
		{System: "na1", Member: "n1", Version: nw, Times: steps10(100, 400)},
		{System: "na1", Member: "n2", Version: old, Times: steps10(0, 400)},
	}
	// n3 fails twice near n1's giveback; Harvest still reports its version
	// with holes while it is down: same version, no change.
	withFail := append(base[:len(base):len(base)],
		VersionSeries{System: "na1", Member: "n3", Version: old, Times: append(steps10(0, 95), steps10(104, 400)...)})
	q := func(ss []VersionSeries) (time.Time, time.Time, int) {
		ups := Rolling(PlatONTAP, ss)
		objs := 0
		var n1 Upgrade
		for _, u := range ups {
			if u.Scope == ScopeObject {
				objs++
				if u.Object == "n1" {
					n1 = u
				}
			}
		}
		f, to := Quiet(n1, ups, DefaultStep().Gap)
		return f, to, objs
	}
	f0, t0, n0 := q(base)
	f1, t1, n1 := q(withFail)
	if n0 != 1 || n1 != 1 {
		t.Fatalf("object upgrades %d / %d, want 1 (n3's failure is not one)", n0, n1)
	}
	if !f0.Equal(f1) || !t0.Equal(t1) {
		t.Errorf("n3's failure changed n1's quiet span: %s..%s vs %s..%s", f0, t0, f1, t1)
	}
	if !f0.Equal(at10(99).Add(-30*time.Minute)) || !t0.Equal(at10(100).Add(15*time.Minute)) {
		t.Errorf("n1 quiet %s..%s", f0, t0)
	}
}

// Baselines and the alert replay: a marker of node n1 is not about node
// n3's series; a series that names no node still sees it (conservative).
func TestSetFirstOn(t *testing.T) {
	at := time.Unix(100*600, 0).UTC()
	s := NewSet([]Marker{{Platform: PlatONTAP, System: "na1", Object: "n1", Scope: ScopeObject, Family: FamLatency, Status: Marked, At: at, Before: 1, After: 2}})
	from, to := at.Add(-time.Hour), at.Add(time.Hour)
	if s.FirstOn(PlatONTAP, "na1", "n3", FamLatency, from, to) != nil {
		t.Error("n1's marker applied to n3's numbers: n3's failure would be hidden")
	}
	if s.FirstOn(PlatONTAP, "na1", "n1", FamLatency, from, to) == nil || s.FirstOn(PlatONTAP, "na1", "", FamLatency, from, to) == nil {
		t.Error("n1's own marker missed")
	}
	// No version change anywhere: no marker, so nothing is ever left out.
	if NewSet(nil).FirstOn(PlatONTAP, "na1", "n3", FamLatency, from, to) != nil {
		t.Error("empty set")
	}
}
