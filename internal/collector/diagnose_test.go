package collector

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sched"
)

func problemSeries(inst string) string {
	var b strings.Builder
	metrics.WritePrometheus(&b)
	for _, l := range strings.Split(b.String(), "\n") {
		if strings.HasPrefix(l, "sanset_source_problem{") && strings.Contains(l, `instance="`+inst+`"`) {
			return l
		}
	}
	return ""
}

// A failed cycle leaves sanset_source_problem with its class, host and
// partial flag; a half-failed one says partial="1"; a good one removes it.
func TestStoreSetsAndClearsProblem(t *testing.T) {
	c := &Collector{sink: failSink{}, lv: metrics.NewLastValues(time.Hour)}
	inst := "unis-diag-1"
	pull := metrics.PullResult{Source: "unisphere", Instance: inst}
	forbidden := fmt.Errorf("list arrays: %w", &httpx.StatusError{Code: http.StatusForbidden, Host: "u1.site.local:8443"})
	err := c.store(context.Background(), nil, nil, pull, forbidden, nil)
	var ex sched.Explained
	if !errors.As(err, &ex) {
		t.Fatalf("store did not explain %v", err)
	}
	got := problemSeries(inst)
	for _, want := range []string{`class="forbidden"`, `host="u1.site.local:8443"`, `partial="0"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("%q lacks %s", got, want)
		}
	}
	// Half working: one array of several failed.
	pull.Progress = 0.5
	_ = c.store(context.Background(), nil, nil, pull, &httpx.StatusError{Code: 500, Host: "u1.site.local:8443"}, nil)
	if got := problemSeries(inst); !strings.Contains(got, `class="server_error"`) || !strings.Contains(got, `partial="1"`) || strings.Count(got, "\n") > 0 {
		t.Fatalf("partial: %q", got)
	}
	var b strings.Builder
	metrics.WritePrometheus(&b)
	if strings.Count(b.String(), `sanset_source_problem{source="unisphere",instance="`+inst+`"`) != 1 {
		t.Fatalf("old class series kept:\n%s", b.String())
	}
	pull.Progress, pull.OK = 1, true
	if err := c.store(context.Background(), nil, nil, pull, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := problemSeries(inst); got != "" {
		t.Fatalf("not cleared: %q", got)
	}
}

// The scheduler's "cycle failed" line names the source, host, problem and a
// source-specific hint: one line an operator can act on.
func TestCycleFailedLogLine(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(old)
	err := explain(metrics.PullResult{Source: "unisphere", Instance: "unis-a"},
		fmt.Errorf("version: %w", &httpx.StatusError{Method: "GET", Path: "/univmax/restapi/101/sloprovisioning/symmetrix", Code: 404, Body: "Not Found", Host: "u1:8443"}))
	ex := err.(sched.Explained)
	slog.Error("cycle failed", append([]any{"job", "unis-a", "err", err}, ex.LogAttrs()...)...)
	line := buf.String()
	for _, want := range []string{"source=unisphere", "instance=unis-a", "problem=not_found", "host=u1:8443", "status=404", "10.1 or later"} {
		if !strings.Contains(line, want) {
			t.Errorf("log line lacks %q: %s", want, line)
		}
	}
	if strings.Count(line, "\n") != 1 {
		t.Errorf("not one line: %q", line)
	}
}
