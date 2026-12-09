package api

import (
	"strings"
	"testing"
	"time"
)

func TestSourceProblems(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	mk := func(kind, d string, age time.Duration) Series {
		return Series{Labels: map[string]string{"source": "unisphere", "instance": "u1", "kind": kind, "detail": d},
			Points: [][2]float64{{0, float64(now.Add(-age).Unix())}}}
	}
	m := problemsFrom([]Series{
		mk("fe_ports_none", "array 0001 lists no FE ports", 5*time.Minute),
		mk("old_kind", "x", 3*time.Hour),
		mk("bad_items", "", 20*time.Minute),
	}, now)
	got := m["unisphere/u1"]
	if len(got) != 2 || !strings.HasPrefix(got[0], "fe ports none: array") || got[1] != "note: bad items" {
		t.Fatalf("got %v", got)
	}
	st, why := withProblems("healthy", "", got)
	if st != "late" || !strings.HasPrefix(why, "partly working: ") {
		t.Errorf("%s %q", st, why)
	}
	if st, why = withProblems("failing", "down", got); st != "failing" || !strings.HasPrefix(why, "down; partly") {
		t.Errorf("%s %q", st, why)
	}
	if st, why = withProblems("healthy", "", nil); st != "healthy" || why != "" {
		t.Errorf("%s %q", st, why)
	}
}

func TestSourceProblemsInfoKindsStayHealthy(t *testing.T) {
	st, why := withProblems("healthy", "", []string{"note: bad items: 3 left out"})
	if st != "healthy" || why == "" {
		t.Fatalf("got %q %q", st, why)
	}
	if st, _ := withProblems("healthy", "", []string{"note: bad items: x", "replication unread: y"}); st != "late" {
		t.Fatalf("got %q", st)
	}
}
