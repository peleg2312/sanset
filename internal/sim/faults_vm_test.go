package sim

import (
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// fakeVM answers every query with one series of three points and counts
// imported lines.
type fakeVM struct {
	mu    sync.Mutex
	lines int
	posts int
}

func (f *fakeVM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.Contains(r.URL.Path, "/import") {
		var rd io.Reader = r.Body
		if r.Header.Get("Content-Encoding") == "gzip" {
			zr, err := gzip.NewReader(r.Body)
			if err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			rd = zr
		}
		b, _ := io.ReadAll(rd)
		f.mu.Lock()
		f.lines += strings.Count(string(b), "\n")
		f.posts++
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	io.WriteString(w, `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"vm":"a"},"values":[[60,"1"],[120,"2"],[180,"3"]]}]}}`)
}

func vmProxy(t *testing.T, faults string) (*httptest.Server, *fakeVM) {
	t.Helper()
	up := &fakeVM{}
	us := httptest.NewServer(up)
	t.Cleanup(us.Close)
	e := &Estate{}
	if err := e.SetFaults(faults); err != nil {
		t.Fatal(err)
	}
	h, err := e.VMFaults(us.URL)
	if err != nil {
		t.Fatal(err)
	}
	ps := httptest.NewServer(h)
	t.Cleanup(ps.Close)
	return ps, up
}

func TestVMFaultModes(t *testing.T) {
	ctx := context.Background()
	query := func(url string) ([]metrics.Series, error) {
		return (&metrics.VMClient{URL: url}).QueryRange(ctx, "x", time.Unix(60, 0), time.Unix(180, 0), time.Minute)
	}
	for _, tc := range []struct {
		fault   string
		wantErr string
		points  int
	}{
		{"", "", 3},
		{FaultVMPartial, "part of the data", 0},
		{FaultVMInf, "", 1}, // +Inf and NaN left out
	} {
		t.Run("query "+tc.fault, func(t *testing.T) {
			ps, _ := vmProxy(t, tc.fault)
			s, err := query(ps.URL)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || len(s) != 1 || len(s[0].Points) != tc.points {
				t.Fatalf("series %+v err %v, want %d points", s, err, tc.points)
			}
		})
	}
	t.Run("raw answers", func(t *testing.T) {
		in := []byte(`{"status":"success","data":{"result":[{"metric":{},"values":[[1,"1"],[2,"2"]]}]}}`)
		if out := string(MangleVMAnswer(in, true, false)); !strings.Contains(out, `"isPartial":true`) {
			t.Errorf("vm-partial: %s", out)
		}
		if out := string(MangleVMAnswer(in, false, true)); !strings.Contains(out, `"+Inf"`) || !strings.Contains(out, `"NaN"`) {
			t.Errorf("vm-inf: %s", out)
		}
	})
	t.Run("write "+FaultVMWrite413, func(t *testing.T) {
		ps, up := vmProxy(t, FaultVMWrite413)
		n := 20000
		samples := make([]metrics.Sample, n)
		for i := range samples {
			samples[i] = metrics.NewSample("sanset_vm_write_latency_ms", float64(i), time.Unix(1_700_000_000+int64(i), 0),
				metrics.L("vm", strings.Repeat("v", 20)+string(rune('a'+i%26))), metrics.L("i", strings.Repeat("x", i%7)))
		}
		w := &metrics.Writer{URL: ps.URL + "/api/v1/import/prometheus"}
		if err := w.Write(ctx, samples); err != nil {
			t.Fatal(err)
		}
		if up.lines != n || up.posts < 2 {
			t.Fatalf("stored %d lines in %d posts, want %d in several", up.lines, up.posts, n)
		}
		// Without the fault one post takes it all.
		ps2, up2 := vmProxy(t, "")
		if err := (&metrics.Writer{URL: ps2.URL + "/api/v1/import/prometheus"}).Write(ctx, samples); err != nil || up2.posts != 1 {
			t.Fatalf("no fault: %v, %d posts", err, up2.posts)
		}
	})
}
