package metrics

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAppendText(t *testing.T) {
	ts := time.UnixMilli(1765087500000)
	tests := []struct {
		s    Sample
		want string
	}{
		{NewSample("m", 1.5, ts, L("vm", "app01"), L("array", "0001")), `m{array="0001",vm="app01"} 1.5 1765087500000` + "\n"},
		{NewSample("m", 2, ts, L("id", `a"b\c`)), `m{id="a\"b\\c"} 2 1765087500000` + "\n"},
		{NewSample("up", 0, ts), "up 0 1765087500000\n"},
	}
	for _, tc := range tests {
		var b strings.Builder
		tc.s.AppendText(&b)
		if b.String() != tc.want {
			t.Errorf("got  %q\nwant %q", b.String(), tc.want)
		}
	}
}

func TestLastValues(t *testing.T) {
	lv := NewLastValues(time.Hour)
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	perf := NewSample("lat", 1, t0, L("vm", "a"))
	older := NewSample("lat", 9, t0.Add(-5*time.Minute), L("vm", "a"))
	inv := NewSample("volumes", 100, t0, L("array", "x"))
	lv.Observe([]Sample{perf}, false)
	lv.Observe([]Sample{older}, false) // late refill must not replace newer
	lv.Observe([]Sample{inv}, true)

	now := t0.Add(12 * time.Minute)
	got := map[string]Sample{}
	for _, s := range lv.Reemit(now, 5*time.Minute) {
		got[s.Name] = s
	}
	if s := got["lat"]; s.Value != 1 || !s.Time.Equal(t0) {
		t.Errorf("perf re-emit %+v: want value 1 at its source time", s)
	}
	if s := got["volumes"]; !s.Time.Equal(t0.Add(10 * time.Minute)) {
		t.Errorf("state re-emit at %v, want the current 5-min boundary", s.Time)
	}
	if n := len(lv.Reemit(t0.Add(2*time.Hour), 5*time.Minute)); n != 0 || lv.Len() != 0 {
		t.Errorf("stale series kept: %d", n)
	}
}

func TestWriter(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gz, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		b, _ := io.ReadAll(gz)
		body += string(b)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	w := &Writer{URL: srv.URL, BatchSize: 2}
	ts := time.UnixMilli(1)
	err := w.Write(context.Background(), []Sample{NewSample("a", 1, ts), NewSample("b", 2, ts), NewSample("c", 3, ts)})
	if err != nil || strings.Count(body, "\n") != 3 {
		t.Fatalf("err %v body %q", err, body)
	}
}

func TestRecordPullFailedKeepsObjects(t *testing.T) {
	RecordPull(PullResult{Source: "aria", Instance: "keep-1", Objects: 18000, Lag: 340 * time.Second, OK: true})
	RecordPull(PullResult{Source: "aria", Instance: "keep-1", Objects: 0, OK: false})
	var b bytes.Buffer
	WritePrometheus(&b)
	if !strings.Contains(b.String(), `sanset_pull_objects{source="aria",instance="keep-1"} 18000`) {
		t.Error("a failed cycle with no objects wiped the object count")
	}
	if !strings.Contains(b.String(), `sanset_pull_lag_seconds{source="aria",instance="keep-1"} 340`) {
		t.Error("a failed cycle with no data set the lag to 0")
	}
	ForgetInstance("keep-1")
}
