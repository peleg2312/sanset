package metrics

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Refused queries say which VictoriaMetrics limit, in a line a page can
// show. Answers are VictoriaMetrics v1.158.0's own (run with each flag set
// low), plus what vmauth and a proxy answer.
func TestQueryRangeRefusedReasons(t *testing.T) {
	for _, tc := range []struct {
		name, ctype, answer string
		status              int
		want                []string
		notWant             string
		limit               string
	}{
		{"unique series (v1.158)", "application/json", `{"status":"error","errorType":"422","error":"search error after reading 0 data blocks: error when searching for tagFilters=[{__name__=\"lun_avg_write_latency\"}] on the time range [2026-12-09T21:34:34Z..2026-12-09T21:50:34Z]: failed to search TSIDs in indexDB \"2026_12\": the number of matching timeseries exceeds 300000; either narrow down the search or increase -search.max* command-line flag values (the most likely limit is -search.maxUniqueTimeseries); see https://docs.victoriametrics.com/victoriametrics/single-server-victoriametrics/#resource-usage-limits"}`,
			422, []string{"more than 300000 series", "-search.maxUniqueTimeseries", "HTTP 422"}, "indexDB", "maxUniqueTimeseries"},
		{"samples per query", "application/json", `{"status":"error","errorType":"422","error":"cannot select more than -search.maxSamplesPerQuery=1000000000 samples; possible solutions: increase the -search.maxSamplesPerQuery; reduce time range for the query; use more specific label filters in order to select fewer series"}`,
			422, []string{"more than 1000000000 samples", "-search.maxSamplesPerQuery"}, "possible solutions", "maxSamplesPerQuery"},
		{"query length", "application/json", `{"status":"error","errorType":"400","error":"too long query; got 76000 bytes; mustn't exceed ` + "`-search.maxQueryLen=16384`" + ` bytes"}`,
			400, []string{"76000 bytes, over 16384", "-search.maxQueryLen"}, "", "maxQueryLen"},
		{"points per line", "application/json", `{"status":"error","errorType":"422","error":"error when executing query=\"vector(1)\" on the time range (start=1, end=2, step=60000): too many points for the given start=1, end=2 and step=60000: 101; the maximum number of points is 20; (see -search.maxPointsPerTimeseries command-line flag)"}`,
			422, []string{"-search.maxPointsPerTimeseries"}, "", "maxPointsPerTimeseries"},
		{"query duration", "application/json", `{"status":"error","errorType":"422","error":"context error before starting the query processing: request timeout reached: 30 seconds (elapsed 30.2 seconds); the timeout can be adjusted with ` + "`-search.maxQueryDuration`" + ` command-line flag: context deadline exceeded"}`,
			422, []string{"ran out of time", "-search.maxQueryDuration"}, "", "maxQueryDuration"},
		{"vmauth plain text", "text/plain", "missing route for \"/api/v1/query_range\"\n", 400, []string{"HTTP 400", "missing route"}, "invalid character", ""},
		{"proxy HTML", "text/html", "<html><body><h1>502 Bad Gateway</h1></body></html>", 502, []string{"HTTP 502", "web page"}, "invalid character", ""},
		{"empty 500", "text/plain", "", 500, []string{"HTTP 500", "no reason"}, "EOF", ""},
		{"other error passes through", "application/json", `{"status":"error","errorType":"bad_data","error":"unknown func \"foo\""}`, 400, []string{`unknown func "foo"`}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.ctype)
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.answer)
			}))
			defer srv.Close()
			_, err := (&VMClient{URL: srv.URL}).QueryRange(context.Background(), "lun_avg_write_latency", time.Unix(0, 0), time.Unix(60, 0), time.Minute)
			if err == nil {
				t.Fatal("no error")
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("err %q, want %q", err, w)
				}
			}
			if tc.notWant != "" && strings.Contains(err.Error(), tc.notWant) {
				t.Errorf("err %q still has %q", err, tc.notWant)
			}
			var le *LimitError
			if got := errors.As(err, &le); got != (tc.limit != "") || (got && le.Flag != tc.limit) {
				t.Errorf("LimitError %v %+v, want flag %q", got, le, tc.limit)
			}
		})
	}
}
