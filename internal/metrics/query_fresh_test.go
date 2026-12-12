package metrics

import (
	"testing"
	"time"
)

func TestFreshCut(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	step := 5 * time.Minute
	for _, c := range []struct {
		name       string
		start, end time.Time
		step       time.Duration
		want       bool
	}{
		{"6h to now", now.Add(-6 * time.Hour), now, step, true},
		{"7d to now, 33m step", now.Add(-7 * 24 * time.Hour), now, 33 * time.Minute, true},
		{"old range", now.Add(-48 * time.Hour), now.Add(-24 * time.Hour), step, false},
		{"inside the window", now.Add(-30 * time.Minute), now, step, false},
		{"one point", now, now, time.Minute, false},
	} {
		b, ok := freshCut(c.start, c.end, c.step, now)
		if ok != c.want {
			t.Fatalf("%s: cut %v, want %v", c.name, ok, c.want)
		}
		if !ok {
			continue
		}
		if b.After(now.Add(-freshWindow)) || now.Add(-freshWindow).Sub(b) >= c.step {
			t.Errorf("%s: cut at %v, want the last grid point before now-%v", c.name, b, freshWindow)
		}
		if b.Sub(c.start)%c.step != 0 || b.Add(c.step).After(c.end) {
			t.Errorf("%s: cut %v off the grid or past the end", c.name, b)
		}
	}
}

func TestJoinSeries(t *testing.T) {
	a := []Series{{Labels: map[string]string{"vm": "a"}, Points: [][2]float64{{1, 1}, {2, 2}}}}
	r := []Series{
		{Labels: map[string]string{"vm": "a"}, Points: [][2]float64{{2, 9}, {3, 3}}},
		{Labels: map[string]string{"vm": "b"}, Points: [][2]float64{{3, 4}}},
	}
	got := joinSeries(a, r)
	if len(got) != 2 || len(got[0].Points) != 3 || got[0].Points[1][1] != 2 || got[0].Points[2][0] != 3 || got[1].Labels["vm"] != "b" {
		t.Fatalf("joined: %+v", got)
	}
}
