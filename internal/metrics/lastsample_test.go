package metrics

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLastSampleTimes(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, by string
		series   []map[string]any
		want     map[string]time.Time
		wantQ    string
	}{
		{"whole instance", "", []map[string]any{{"metric": map[string]string{}, "values": [][2]any{{float64(now.Unix()), "1765368000"}}}},
			map[string]time.Time{"": time.Unix(1765368000, 0).UTC()}, `max(tlast_over_time(m{instance="a b"}[86400s]))`},
		{"per array", "array", []map[string]any{
			{"metric": map[string]string{"array": "A1"}, "values": [][2]any{{float64(now.Unix()), "1765368000"}}},
			{"metric": map[string]string{"array": "A2"}, "values": [][2]any{{float64(now.Unix()), "1765367700"}}}},
			map[string]time.Time{"A1": time.Unix(1765368000, 0).UTC(), "A2": time.Unix(1765367700, 0).UTC()}, `max by (array) (tlast_over_time(`},
		{"nothing stored", "", nil, map[string]time.Time{}, ""},
		{"nonsense in the future is ignored", "", []map[string]any{{"metric": map[string]string{}, "values": [][2]any{{float64(now.Unix()), "9999999999"}}}}, map[string]time.Time{}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var q string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q = r.FormValue("query")
				json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"result": tc.series}})
			}))
			defer srv.Close()
			got, err := LastSampleTimes(context.Background(), &VMClient{URL: srv.URL, NoCache: true}, "m", "a b", tc.by, 24*time.Hour, now)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %v want %v", got, tc.want)
			}
			for k, v := range tc.want {
				if !got[k].Equal(v) {
					t.Errorf("%q: %v want %v", k, got[k], v)
				}
			}
			if !strings.Contains(q, tc.wantQ) {
				t.Errorf("query %q lacks %q", q, tc.wantQ)
			}
		})
	}
	// A store that does not answer is "not known", not "nothing stored".
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "x", 500) }))
	defer srv.Close()
	if _, err := LastSampleTimes(context.Background(), &VMClient{URL: srv.URL, NoCache: true}, "m", "i", "", time.Hour, now); err == nil {
		t.Error("want an error from a failing store")
	}
}
