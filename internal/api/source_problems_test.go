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

// A source's reason is short: no bracketed hint, no raw answer body, the
// cycle error not said twice (once as the failure, once as a problem line).
func TestTidyWhyAndDedupe(t *testing.T) {
	errTxt := `array 000120000022: GET /univmax/rest/v1/systems/000120000022/volumes: HTTP 500: {"message":"internal error"} [the source failed to answer (HTTP 5xx)]; no devices for it until it is read`
	status, why := withProblems("late", "last cycle failed: "+errTxt+"; last success 5m ago", []string{"array inventory missing: " + errTxt})
	if status != "late" || strings.Count(why, "array 000120000022") != 1 || strings.Contains(why, "partly working") {
		t.Errorf("not deduped: %q", why)
	}
	got := tidyWhy(why)
	if strings.ContainsAny(got, "[{") || len([]rune(got)) > 205 {
		t.Errorf("not short: %d %q", len(got), got)
	}
	// A different problem line stays.
	_, why = withProblems("late", "last success 5m ago", []string{"flogi refused: NPV mode"})
	if !strings.Contains(why, "flogi refused") {
		t.Errorf("lost: %q", why)
	}
	if g := tidyWhy("short one"); g != "short one" {
		t.Errorf("changed: %q", g)
	}
}

func TestDownloadDataLeftOutIsNote(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	mk := func(detail string) []Series {
		return []Series{{Labels: map[string]string{"source": "kuparashit", "instance": "k", "kind": "download_data", "detail": detail}, Points: [][2]float64{{0, float64(now.Unix())}}}}
	}
	if l := problemsFrom(mk("1 ds rows that are not objects (null, text); left out"), now)["kuparashit/k"]; len(l) != 1 || !strings.HasPrefix(l[0], "note: ") {
		t.Errorf("left out should be a note: %v", l)
	}
	if l := problemsFrom(mk("only the first page was read"), now)["kuparashit/k"]; len(l) != 1 || strings.HasPrefix(l[0], "note: ") {
		t.Errorf("first page only must stay a problem: %v", l)
	}
}
