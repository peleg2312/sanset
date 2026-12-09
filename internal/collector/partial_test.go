package collector

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
)

// One array of a Unisphere down (HTTP 503) while the other arrays come in:
// the source has fresh data, so it gets a last-success time (it showed as
// "failing: never succeeded" on the Sources page and fired SansetSourceStale),
// and its error is served on /sources/errors for the page to say why.
func TestStorePartialCycleCountsAsSuccessWithError(t *testing.T) {
	tests := []struct {
		name        string
		ok          bool
		progress    float64
		err         error
		wantSuccess bool
		wantPartial bool
		wantErr     string
	}{
		{"clean", true, 1, nil, true, false, ""},
		{"one array 503", false, 0.5, errors.New("array 000120000003: GET /volumes: HTTP 503: not available"), true, true, "array 000120000003"},
		{"nothing came", false, 0, errors.New(`Get "https://u2:8443/univmax/restapi/version?x=secret": dial tcp: connect: connection refused`), false, false, "connection refused"},
	}
	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			inst := fmt.Sprintf("unis-partial-%d", i)
			c := &Collector{cfg: &config.Config{}, sink: failSink{}, lv: metrics.NewLastValues(time.Hour)}
			pull := metrics.PullResult{Source: "unisphere", Instance: inst, OK: tc.ok, Progress: tc.progress, Interval: 5 * time.Minute}
			_ = c.store(context.Background(), nil, nil, pull, tc.err, nil)
			var b strings.Builder
			metrics.WritePrometheus(&b)
			has := strings.Contains(b.String(), `sanset_source_last_success_timestamp{source="unisphere",instance="`+inst+`"}`)
			if has != tc.wantSuccess {
				t.Fatalf("last success set %v, want %v", has, tc.wantSuccess)
			}
			if p := strings.Contains(b.String(), `sanset_pull_partial{source="unisphere",instance="`+inst+`"} 1`); p != tc.wantPartial {
				t.Fatalf("sanset_pull_partial 1: %v, want %v", p, tc.wantPartial)
			}
			rec := httptest.NewRecorder()
			c.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/sources/errors", nil))
			body := rec.Body.String()
			if tc.wantErr == "" {
				if strings.Contains(body, inst) {
					t.Fatalf("clean cycle still has an error: %s", body)
				}
				return
			}
			if !strings.Contains(body, inst) || !strings.Contains(body, tc.wantErr) {
				t.Fatalf("errors %s, want %q for %s", body, tc.wantErr, inst)
			}
			if strings.Contains(body, "secret") {
				t.Fatalf("query string leaked: %s", body)
			}
			metrics.ForgetInstance(inst)
		})
	}
}
