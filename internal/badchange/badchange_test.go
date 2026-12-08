package badchange

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

// estate: n hosts on ESXi; the first up of them changed from -> to, one per
// 3 hours starting days ago. flapsNew faults per upgraded host after its
// change, flapsOld per host (all of them) in the window before/without it.
func estate(n, up int, days float64, flapsNew, flapsOld int) Input {
	in := Input{Now: now, From: now.Add(-14 * 24 * time.Hour), Measured: map[string]string{KindPath: "", KindLatency: "no metrics database"}}
	start := now.Add(-time.Duration(days * 24 * float64(time.Hour)))
	for i := 0; i < n; i++ {
		ref := fmt.Sprintf("host:vc/esx-%02d", i)
		ver := "8.0.3-1"
		if i < up {
			ver = "8.0.3-2"
			at := start.Add(time.Duration(i) * 3 * time.Hour)
			in.Upgrades = append(in.Upgrades, Upgrade{Ref: ref, Name: ref[8:], Component: "ESXi", From: "8.0.3-1", To: "8.0.3-2", Since: at.Add(-time.Hour), At: at})
			// A reboot logout during the change itself: not counted.
			in.Events = append(in.Events, Event{Ref: ref, Kind: KindPath, At: at.Add(-20 * time.Minute)})
			for k := 0; k < flapsNew; k++ {
				in.Events = append(in.Events, Event{Ref: ref, Kind: KindPath, At: at.Add(2*time.Hour + time.Duration(k)*time.Hour)})
			}
		}
		for k := 0; k < flapsOld; k++ {
			t := start.Add(-time.Duration(k+1) * 5 * time.Hour)
			if i >= up {
				t = start.Add(time.Duration(k) * 5 * time.Hour)
			}
			in.Events = append(in.Events, Event{Ref: ref, Kind: KindPath, At: t})
		}
		in.Objects = append(in.Objects, Object{Ref: ref, Name: ref[8:], Kind: "host", Component: "ESXi", Version: ver})
	}
	return in
}

func TestAnalyze(t *testing.T) {
	for _, c := range []struct {
		name    string
		in      Input
		verdict string
		reason  string
		up, tot int
	}{
		{"bad build", estate(24, 8, 3, 3, 1), Stop, "hosts on ESXi 8.0.3-2 have", 8, 24},
		{"healthy", estate(24, 8, 3, 0, 1), Fine, "no fault rate is up", 8, 24},
		{"same rate both sides", estate(24, 8, 3, 1, 1), Fine, "no fault rate is up", 8, 24},
		{"too few objects", estate(24, 2, 3, 6, 0), Watch, "too early for a stop", 2, 24},
		{"done, compared with the days before", estate(10, 10, 3, 3, 1), Stop, "hosts on ESXi", 10, 10},
		{"done, healthy", estate(10, 10, 3, 0, 2), Fine, "no fault rate is up", 10, 10},
		{"too early, quiet", estate(24, 1, 0.1, 0, 0), Watch, "too early to tell", 1, 24},
	} {
		t.Run(c.name, func(t *testing.T) {
			ro := Analyze(c.in)
			if len(ro) != 1 {
				t.Fatalf("want 1 rollout, got %d", len(ro))
			}
			r := ro[0]
			if r.Verdict != c.verdict || !strings.HasPrefix(r.Reason, c.reason) && !strings.Contains(r.Reason, c.reason) {
				t.Fatalf("verdict %s %q, want %s %q; scores %+v", r.Verdict, r.Reason, c.verdict, c.reason, r.Scores)
			}
			if r.Upgraded != c.up || r.Total != c.tot {
				t.Fatalf("progress %d of %d, want %d of %d", r.Upgraded, r.Total, c.up, c.tot)
			}
			if len(r.Scores) != 2 || r.Scores[1].Measured || r.Scores[1].Note == "" {
				t.Fatalf("latency should be listed as not measured: %+v", r.Scores)
			}
		})
	}
}

// The reboot logout inside the change window is neither a vote nor a veto.
func TestSettleExcluded(t *testing.T) {
	r := Analyze(estate(10, 5, 3, 0, 0))[0]
	if s := r.Scores[0]; s.Votes != 0 || s.Vetoes != 0 {
		t.Fatalf("change-window faults counted: %+v", s)
	}
}

func TestBinomialTail(t *testing.T) {
	for _, c := range []struct {
		n, k int
		p    float64
		want float64
	}{
		{10, 0, 0.5, 1},
		{10, 10, 0.5, math.Pow(0.5, 10)},
		{4, 2, 0.5, 11.0 / 16},
		{3, 4, 0.5, 0},
	} {
		if got := BinomialTail(c.n, c.k, c.p); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("BinomialTail(%d,%d,%g) = %g, want %g", c.n, c.k, c.p, got, c.want)
		}
	}
}

func TestNote(t *testing.T) {
	r := Analyze(estate(24, 8, 3, 3, 1))[0]
	n := Note(r)
	if lines := strings.Split(n, "\n"); len(lines) != 3 || !strings.HasPrefix(lines[0], "Stop the ESXi") {
		t.Fatalf("note:\n%s", n)
	}
}

func TestReasonText(t *testing.T) {
	r := Analyze(estate(24, 8, 3, 3, 1))[0]
	if want := "hosts on ESXi 8.0.3-2 have ×3.4 path flaps (24 vs 7.1 expected)"; r.Reason != want {
		t.Fatalf("reason %q, want %q", r.Reason, want)
	}
}
