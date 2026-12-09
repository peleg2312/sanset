package sim

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/mds"
)

// transportCollector is mdsCollector with a name and password of its own
// (a refused login holds that name and password for every test after it).
func transportCollector(t *testing.T, url, name string) *mds.Collector {
	t.Helper()
	pw := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(pw, []byte("pw-"+name), 0o600)
	cfg, err := config.Parse([]byte("sources:\n  - {name: " + name + ", type: mds, url: https://sw.example, username: ro, password_file: " + pw + "}\n"))
	if err != nil {
		t.Fatal(err)
	}
	src := cfg.Sources[0]
	src.URL = url
	src.Budget.MaxCallsPerSecond = 1000
	zero := 0
	src.Budget.Retries = &zero
	resetMDSLogins(t) // one test's refused login must not hold the next one's
	c, err := mds.New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	return mds.NewCollector(c, "")
}

func TestFaultMDSTransport(t *testing.T) {
	t.Run("auth-expire", func(t *testing.T) {
		old := MDSCookieLife
		MDSCookieLife = 300 * time.Millisecond
		defer func() { MDSCookieLife = old }()
		e := New(Small, 1)
		must(t, e.SetFaults(FaultMDSAuthExpire))
		var unauthorized atomic.Int32
		h := e.MDS(0)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rec := &codeWriter{ResponseWriter: w}
			h.ServeHTTP(rec, r)
			if rec.code == http.StatusUnauthorized {
				unauthorized.Add(1)
			}
		}))
		defer srv.Close()
		col := transportCollector(t, srv.URL, "expire-sw")
		now := time.Now()
		for k := 0; k < 2; k++ {
			if _, err := col.Cycle(context.Background(), now); err != nil {
				t.Fatalf("cycle %d: %v", k, err)
			}
			time.Sleep(400 * time.Millisecond)
			now = now.Add(5 * time.Minute)
		}
		if unauthorized.Load() == 0 {
			t.Error("the session never ended: fault not on")
		}
	})
	for _, f := range []string{FaultMDSReset, FaultMDSTruncated} {
		t.Run(f, func(t *testing.T) {
			e := New(Small, 1)
			must(t, e.SetFaults(f))
			srv := httptest.NewServer(e.MDS(2))
			defer srv.Close()
			col := transportCollector(t, srv.URL, "cut-"+f)
			now := time.Now()
			for k := 0; k < 2; k++ {
				r, err := col.Cycle(context.Background(), now)
				if err != nil {
					t.Fatalf("cycle %d: %v", k, err)
				}
				if len(r.Samples) == 0 {
					t.Errorf("cycle %d: no counters", k)
				}
				now = now.Add(5 * time.Minute)
			}
		})
	}
	for _, k := range []struct{ fault, want string }{
		{FaultMDSAuthFail, "refused the login"},
		{FaultMDSNXAPIOff, "NX-API behind it does not"},
	} {
		t.Run(k.fault, func(t *testing.T) {
			e := New(Small, 1)
			must(t, e.SetFaults(k.fault))
			srv := httptest.NewServer(e.MDS(Small.Switches - 1))
			defer srv.Close()
			_, err := transportCollector(t, srv.URL, "fail-"+k.fault).Cycle(context.Background(), time.Now())
			if err == nil || !strings.Contains(err.Error(), k.want) {
				t.Errorf("error %v, want %q", err, k.want)
			}
			// The other switches answer as usual.
			srv2 := httptest.NewServer(e.MDS(1))
			defer srv2.Close()
			if _, err := transportCollector(t, srv2.URL, "ok-"+k.fault).Cycle(context.Background(), time.Now()); err != nil {
				t.Errorf("another switch: %v", err)
			}
		})
	}
}

type codeWriter struct {
	http.ResponseWriter
	code int
}

func (c *codeWriter) WriteHeader(code int) {
	c.code = code
	c.ResponseWriter.WriteHeader(code)
}

func (c *codeWriter) Flush() {
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
