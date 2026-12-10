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
	if err != nil {
		t.Fatalf("a sink error must not reach the breaker: %v", err)
	}
	if l := gaugeLine(t, `sanset_pull_partial{source="wf",instance="wf-ok"}`); !strings.HasSuffix(l, " 1") {
		t.Errorf("partial gauge: %q", l)
	}
	if l := gaugeLine(t, `sanset_source_last_success_timestamp{source="wf",instance="wf-ok"}`); l != "" {
		t.Errorf("last success moved on a failed write: %q", l)
	}
	if l := gaugeLine(t, `sanset_source_problem_info{source="wf",instance="wf-ok",reason="metrics write failed`); l == "" {
		t.Error("no 'metrics write failed' reason")
	}
	// A good write of the same kind of cycle stays a success.
	c = &Collector{sink: failSink{}, lv: metrics.NewLastValues(time.Hour)}
	_ = c.store(context.Background(), nil, nil, metrics.PullResult{Source: "wf", Instance: "wf-good", OK: true}, nil, nil)
	if l := gaugeLine(t, `sanset_source_last_success_timestamp{source="wf",instance="wf-good"}`); l == "" {
		t.Error("good write: last success missing")
	}
}

// The collector serves each source's last cycle from memory for the api to
// fall back on, and the circuit gauge shows while the breaker is open.
func TestStatusSourcesEndpointAndCircuit(t *testing.T) {
	c := &Collector{cfg: &config.Config{}, sink: failSink{}, lv: metrics.NewLastValues(time.Hour)}
	cause := &httpx.ConnError{Kind: httpx.KindRefused, Plain: "refused"}
	_ = c.store(context.Background(), nil, nil, metrics.PullResult{Source: "st", Instance: "st-down"}, cause, nil)
	until := time.Now().Add(10 * time.Minute)
	metrics.CircuitState("st", "st-down", true, until)
	metrics.NoteCircuit("st", "st-down", true, until)
	if l := gaugeLine(t, `sanset_source_circuit_open{source="st",instance="st-down"}`); !strings.HasSuffix(l, " 1") {
		t.Errorf("circuit gauge: %q", l)
	}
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
	if row == nil || row.Kind != httpx.KindRefused || row.Error == "" || row.OK || !row.CircuitOpen || row.CircuitUntil != until.Unix() {
		t.Fatalf("status row: %+v", row)
	}
	metrics.CircuitState("st", "st-down", false, time.Time{})
	if l := gaugeLine(t, `sanset_source_circuit_until_timestamp{source="st",instance="st-down"}`); l != "" {
		t.Errorf("until gauge stays after close: %q", l)
	}
}
