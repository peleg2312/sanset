package metrics

import (
	"compress/gzip"
	"context"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A NaN, an Inf or a zero time from a collector must not reach the database:
// one +Inf poisons every sum() over its series, a zero time is ignored without a word.
func TestWriterDropsUnwritable(t *testing.T) {
	var body strings.Builder
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gz, _ := gzip.NewReader(r.Body)
		b, _ := io.ReadAll(gz)
		body.Write(b)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	ts := time.UnixMilli(1765087500000)
	in := []Sample{
		NewSample("ok1", 1, ts),
		NewSample("nan", math.NaN(), ts),
		NewSample("inf", math.Inf(1), ts, L("a", "b")),
		NewSample("ninf", math.Inf(-1), ts),
		NewSample("zerotime", 1, time.Time{}),
		NewSample("ok2", 0, ts),
	}
	w := &Writer{URL: srv.URL}
	if err := w.Write(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if got := body.String(); got != "ok1 1 1765087500000\nok2 0 1765087500000\n" {
		t.Errorf("written %q", got)
	}
	if len(in) != 6 || in[1].Name != "nan" {
		t.Error("caller's slice was modified")
	}
	var m strings.Builder
	WritePrometheus(&m)
	for _, want := range []string{`sanset_samples_dropped_total{reason="nan"} 1`, `sanset_samples_dropped_total{reason="inf"} 2`, `sanset_samples_dropped_total{reason="no_timestamp"} 1`} {
		if !strings.Contains(m.String(), want) {
			t.Errorf("missing %s", want)
		}
	}
}

// failures_total exists at 0 for a source that never failed.
func TestPullFailuresCounterExistsAtZero(t *testing.T) {
	RecordPull(PullResult{Source: "aria", Instance: "zero-fail", OK: true})
	var m strings.Builder
	WritePrometheus(&m)
	if !strings.Contains(m.String(), `sanset_pull_failures_total{source="aria",instance="zero-fail"} 0`) {
		t.Errorf("no zero failures counter:\n%s", m.String())
	}
	ForgetInstance("zero-fail")
}

func TestGapCheckerQueriesWithoutCache(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.FormValue("nocache")
		io.WriteString(w, `{"status":"success","data":{"result":[]}}`)
	}))
	defer srv.Close()
	g := &GapChecker{Q: &VMClient{URL: srv.URL, NoCache: true}, Checks: []GapCheck{{Source: "aria", Instance: "a", Metric: "m"}}}
	g.Run(context.Background(), time.Now())
	if got != "1" {
		t.Errorf("nocache=%q", got)
	}
	c := &VMClient{URL: srv.URL}
	c.QueryRange(context.Background(), "up", time.Now(), time.Now(), time.Minute)
	if got != "" {
		t.Errorf("other queries must keep the cache, nocache=%q", got)
	}
}
