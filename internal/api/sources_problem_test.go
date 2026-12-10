package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

// The collector's reason (sanset_source_problem_info) reaches the Sources
// page: a failing switch says why, a switch whose counters flow with a part
// missing is "partial" with the part, not "healthy" with no word.
func TestClassifyProblem(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	f := func(v float64) *float64 { return &v }
	at := func(d time.Duration) *int64 { x := now.Add(-d).Unix(); return &x }
	for _, tc := range []struct {
		name        string
		st          SourceStatus
		status, why string
	}{
		{"healthy", SourceStatus{LastSuccess: at(time.Minute), Progress: f(1)}, "healthy", ""},
		{"failing with reason", SourceStatus{LastSuccess: at(time.Hour), Problem: "login refused (HTTP 401): wrong user"}, "failing", "no success for 1h: login refused (HTTP 401)"},
		{"partial stale inventory", SourceStatus{LastSuccess: at(time.Minute), Progress: f(1), Problem: "inventory 3h05m old (last read failed: ...)"}, "partial", "inventory 3h05m old"},
		{"partial ports", SourceStatus{LastSuccess: at(time.Minute), Progress: f(0.98), Problem: "3 of 200 ports missing from counters"}, "partial", "last cycle got 98%: 3 of 200 ports missing"},
		{"late lag in plain minutes", SourceStatus{LastSuccess: at(time.Minute), Progress: f(1), LagSeconds: f(660)}, "late", "newest data is 11m old"},
		{"late without reason", SourceStatus{LastSuccess: at(time.Minute), Progress: f(0.5)}, "late", "last cycle finished 50%"},
	} {
		st, why := classify(&tc.st, 5*time.Minute, now)
		if st != tc.status || !strings.Contains(why, tc.why) || tc.why == "" && why != "" {
			t.Errorf("%s: %s %q, want %s %q", tc.name, st, why, tc.status, tc.why)
		}
	}
}

func TestSourcesProblemFromMetrics(t *testing.T) {
	now := time.Now().Unix()
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		var res []string
		switch {
		case strings.Contains(q, "last_success"):
			res = append(res, fmt.Sprintf(`{"metric":{"source":"mds","instance":"mds-a1"},"values":[[%d,"%d"]]}`, now, now-60))
		case strings.Contains(q, "progress"):
			res = append(res, fmt.Sprintf(`{"metric":{"source":"mds","instance":"mds-a1"},"values":[[%d,"1"]]}`, now))
		case strings.Contains(q, "sanset_source_problem_info"):
			res = append(res, fmt.Sprintf(`{"metric":{"source":"mds","instance":"mds-a1","reason":"zones not read, last ones kept: command refused"},"values":[[%d,"1"]]}`, now))
		}
		fmt.Fprintf(w, `{"status":"success","data":{"result":[%s]}}`, strings.Join(res, ","))
	}))
	defer vm.Close()
	src := config.Source{Name: "mds-a1", Type: "mds", URL: "https://mds-a1"}
	src.Interval.Duration = 5 * time.Minute
	srv := &Server{Snaps: &Snapshots{}, Metrics: &VMClient{URL: vm.URL}, Sources: SourceList([]config.Source{src})}
	var out sourcesResp
	if code := get(t, srv.Handler(), "/api/sources", &out); code != 200 || len(out.Sources) != 1 {
		t.Fatalf("code %d %+v", code, out)
	}
	if s := out.Sources[0]; s.Status != "partial" || !strings.Contains(s.Why, "zones not read") || s.Problem == "" {
		t.Errorf("%+v", s)
	}
}
