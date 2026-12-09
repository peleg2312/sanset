package metrics

import (
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Answers of a site's own VictoriaMetrics (cluster, other version).
func TestQueryRangeSiteAnswers(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answer  string
		points  int
		wantErr string
	}{
		{"plain", `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"a":"b"},"values":[[1,"1"],[2,"2"]]}]}}`, 2, ""},
		{"NaN and Inf left out", `{"status":"success","data":{"result":[{"metric":{},"values":[[1,"+Inf"],[2,"NaN"],[3,"-Inf"],[4,"4"]]}]}}`, 1, ""},
		{"with stats", `{"status":"success","isPartial":false,"stats":{"seriesFetched":"1","executionTimeMsec":3},"data":{"result":[{"metric":{},"values":[[1,"1"]]}]}}`, 1, ""},
		{"partial", `{"status":"success","isPartial":true,"data":{"result":[{"metric":{},"values":[[1,"1"]]}]}}`, 0, "part of the data"},
		{"too many series", `{"status":"error","errorType":"422","error":"cannot select more than -search.maxUniqueTimeseries=300000 time series"}`, 0, "maxUniqueTimeseries"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var form string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				form = string(b)
				if strings.Contains(tc.answer, `"error"`) {
					w.WriteHeader(422)
				}
				io.WriteString(w, tc.answer)
			}))
			defer srv.Close()
			s, err := (&VMClient{URL: srv.URL}).QueryRange(context.Background(), "x", time.Unix(0, 0), time.Unix(60, 0), time.Minute)
			if !strings.Contains(form, "deny_partial_response=1") {
				t.Errorf("form %q: no deny_partial_response", form)
			}
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || len(s) != 1 || len(s[0].Points) != tc.points {
				t.Fatalf("%+v %v, want %d points", s, err, tc.points)
			}
		})
	}
}

// A proxy in front of the write path caps the body: a refused batch is
// halved, and the size that went through is kept for the next writes.
func TestWriterSplitsOn413(t *testing.T) {
	for _, tc := range []struct {
		name      string
		limit     int // lines a post may hold; 0: none
		n         int
		wantErr   bool
		wantPosts int // posts of the first write
	}{
		{"no cap", 0, 1000, false, 1},
		{"cap of a quarter", 250, 1000, false, 1 + 2 + 4},
		{"cap below 1/64", 10, 1000, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var posts, lines atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				posts.Add(1)
				b, _ := io.ReadAll(gunzip(t, r.Body))
				c := strings.Count(string(b), "\n")
				if tc.limit > 0 && c > tc.limit {
					w.WriteHeader(http.StatusRequestEntityTooLarge)
					return
				}
				lines.Add(int64(c))
				w.WriteHeader(http.StatusNoContent)
			}))
			defer srv.Close()
			w := &Writer{URL: srv.URL}
			ss := make([]Sample, tc.n)
			for i := range ss {
				ss[i] = NewSample("m", float64(i), time.Unix(int64(i), 0))
			}
			err := w.Write(context.Background(), ss)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err %v", err)
			}
			if tc.wantErr {
				return
			}
			if lines.Load() != int64(tc.n) || posts.Load() != int64(tc.wantPosts) {
				t.Fatalf("lines %d posts %d, want %d %d", lines.Load(), posts.Load(), tc.n, tc.wantPosts)
			}
			// The next write starts at the size that went through: no refusals.
			posts.Store(0)
			if err := w.Write(context.Background(), ss); err != nil {
				t.Fatal(err)
			}
			if want := int64((tc.n + tc.limit - 1) / max(tc.limit, 1)); tc.limit > 0 && posts.Load() != want {
				t.Fatalf("second write %d posts, want %d", posts.Load(), want)
			}
		})
	}
}

// A sample stamped in the future (a source clock ahead, later fixed) must
// not freeze the series: later real samples replace it.
func TestLastValuesFutureSample(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name  string
		first time.Time
		want  float64
	}{
		{"refill older than kept: kept stays", now.Add(-time.Minute), 1},
		{"slightly ahead (skew within limit): kept stays", now.Add(5 * time.Minute), 1},
		{"far ahead: replaced", now.Add(3 * time.Hour), 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lv := NewLastValues(time.Hour)
			lv.Observe([]Sample{NewSample("m", 1, tc.first, L("i", "x"))}, true)
			lv.Observe([]Sample{NewSample("m", 2, now.Add(-2*time.Minute), L("i", "x"))}, true)
			if got := lv.Reemit(now, 5*time.Minute); len(got) != 1 || got[0].Value != tc.want {
				t.Fatalf("got %+v, want value %v", got, tc.want)
			}
		})
	}
}

func gunzip(t *testing.T, r io.Reader) io.Reader {
	t.Helper()
	zr, err := gzip.NewReader(r)
	if err != nil {
		t.Fatal(err)
	}
	return zr
}
