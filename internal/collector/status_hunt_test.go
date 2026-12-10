package collector

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sched"
)

func gaugeLine(t *testing.T, prefix string) string {
	t.Helper()
	var b strings.Builder
	metrics.WritePrometheus(&b)
	for _, l := range strings.Split(b.String(), "\n") {
		if strings.HasPrefix(l, prefix) {
			return l
		}
	}
	return ""
}

// A cycle whose samples did not reach the sink is half working: partial 1
// with a reason, a failure counted, the last-success time not moved. The
// breaker still hears nothing (the source answered).
func TestStoreWriteFailureMarksCyclePartial(t *testing.T) {
	c := &Collector{sink: failSink{errors.New("vmagent 503")}, lv: metrics.NewLastValues(time.Hour)}
	pull := metrics.PullResult{Source: "wf", Instance: "wf-ok", OK: true}
	err := c.store(context.Background(), []metrics.Sample{metrics.NewSample("x", 1, time.Now())}, nil, pull, nil, nil)
	if err == nil || !sched.IsPartial(err) {
		t.Fatalf("a sink error is partial, so the breaker stays shut: %v", err)
	}
	setOutcome("wf", "wf-ok", err, time.Now()) // what tracked does
	if l := gaugeLine(t, `sanset_pull_partial{source="wf",instance="wf-ok"}`); !strings.HasSuffix(l, " 1") {
		t.Errorf("partial gauge: %q", l)
	}
	if l := gaugeLine(t, `sanset_source_last_success_timestamp{source="wf",instance="wf-ok"}`); l != "" {
		t.Errorf("last success moved on a failed write: %q", l)
	}
	if l := gaugeLine(t, `sanset_source_last_error_timestamp{source="wf",instance="wf-ok",kind="partial"`); !strings.Contains(l, "metrics write failed") {
		t.Errorf("no 'metrics write failed' reason: %q", l)
	}
	// A good write of the same kind of cycle stays a success.
	c = &Collector{sink: failSink{}, lv: metrics.NewLastValues(time.Hour)}
	_ = c.store(context.Background(), nil, nil, metrics.PullResult{Source: "wf", Instance: "wf-good", OK: true}, nil, nil)
	if l := gaugeLine(t, `sanset_source_last_success_timestamp{source="wf",instance="wf-good"}`); l == "" {
		t.Error("good write: last success missing")
	}
}

// The collector serves each source's last cycle from memory for the api to
// fall back on: the error, the breaker's pause and the last success.
func TestStatusSourcesEndpoint(t *testing.T) {
	c := &Collector{cfg: &config.Config{}, sink: failSink{}, lv: metrics.NewLastValues(time.Hour)}
	cause := &httpx.ConnError{Kind: httpx.KindRefused, Plain: "refused"}
	_ = c.store(context.Background(), nil, nil, metrics.PullResult{Source: "st", Instance: "st-down"}, cause, nil)
	setOutcome("st", "st-down", cause, time.Now())
	until := time.Now().Add(10 * time.Minute)
	breakerState("st", "st-down")(until, 3)
	rec := httptest.NewRecorder()
	c.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/status/sources", nil))
	var got []metrics.SourceNow
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err, rec.Body.String())
	}
	var row *metrics.SourceNow
	for i := range got {
		if got[i].Instance == "st-down" {
			row = &got[i]
		}
	}
	if row == nil || row.Kind != "failed" || row.Error == "" || row.PausedUntil != until.Unix() {
		t.Fatalf("status row: %+v", row)
	}
	breakerState("st", "st-down")(time.Time{}, 0)
	setOutcome("st", "st-down", nil, time.Now())
	for _, r := range metrics.SourcesNow() {
		if r.Instance == "st-down" && (r.Kind != "" || r.PausedUntil != 0) {
			t.Errorf("not cleared: %+v", r)
		}
	}
}
