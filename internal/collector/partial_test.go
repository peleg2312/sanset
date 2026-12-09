package collector

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
)

// One array of a Unisphere down (HTTP 503) while the other arrays come in:
// the source has fresh data, so it gets a last-success time (it showed as
// "failing: never succeeded" on the Sources page and fired SansetSourceStale),
// and sanset_pull_partial is 1 (Grafana SansetSourcePartial when it stays so).
func TestStorePartialCycleCountsAsSuccessWithError(t *testing.T) {
	tests := []struct {
		name        string
		ok          bool
		progress    float64
		err         error
		wantSuccess bool
		wantPartial bool
	}{
		{"clean", true, 1, nil, true, false},
		{"one array 503", false, 0.5, errors.New("array 000120000003: GET /volumes: HTTP 503: not available"), true, true},
		{"nothing came", false, 0, errors.New("dial tcp: connect: connection refused"), false, false},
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
			metrics.ForgetInstance(inst)
		})
	}
}
