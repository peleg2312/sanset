package powerflex

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/sim"
)

func TestIsMissing(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want bool
	}{
		{"404", &httpx.StatusError{Code: 404, Body: "Not found"}, true},
		{"405", &httpx.StatusError{Code: 405}, true},
		{"501", &httpx.StatusError{Code: 501}, true},
		{"303 no location", &httpx.StatusError{Code: 303}, true},
		{"302", &httpx.StatusError{Code: 302}, true},
		{"400 no route", &httpx.StatusError{Code: 400, Body: `{"message":"no route handled","httpStatusCode":400}`}, true},
		{"400 other", &httpx.StatusError{Code: 400, Body: `{"message":"Invalid property"}`}, false},
		{"404 deleted volume", &httpx.StatusError{Code: 404, Body: `{"message":"Volume not found","httpStatusCode":404,"errorCode":79}`}, false},
		{"500", &httpx.StatusError{Code: 500}, false},
		{"401", &httpx.StatusError{Code: 401}, false},
		{"html", errors.New("decode: invalid character '<' looking for beginning of value"), true},
		{"nil", nil, false},
	} {
		if got := isMissing(c.err); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// counting wraps a handler: GETs and sign-ins per path.
type counting struct {
	h      http.Handler
	mu     sync.Mutex
	n      map[string]int
	logins atomic.Int32
}

func (c *counting) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	if c.n == nil {
		c.n = map[string]int{}
	}
	c.n[r.Method+" "+r.URL.Path]++
	c.mu.Unlock()
	if strings.HasSuffix(r.URL.Path, "/login") {
		c.logins.Add(1)
	}
	c.h.ServeHTTP(w, r)
}

func (c *counting) count(k string) int { c.mu.Lock(); defer c.mu.Unlock(); return c.n[k] }

// pflex-old-paths (404, 405, 501, 303 with no Location, HTML, 400 "no route
// handled" on the type lists; bulk statistics 405): every list is read the
// other way, nothing is reported as unreadable, and the second inventory goes
// straight to the way that worked (no repeated 404s), with no extra sign-in.
func TestOldPathsSim(t *testing.T) {
	for _, gen := range []string{"", "all"} {
		e := sim.New(sim.Small, 1)
		e.PFGen2 = gen
		plain, err := New(source(t, "http://x"), nil)
		_ = plain
		if err != nil {
			t.Fatal(err)
		}
		// the same system without the fault: the reference
		ref := httptest.NewServer(e.PowerFlex(0))
		cr, _ := New(source(t, ref.URL), nil)
		want, err := cr.ReadInventory(context.Background(), time.Now())
		ref.Close()
		if err != nil {
			t.Fatal(err)
		}
		if err := e.SetFaults(sim.FaultPFOldPaths); err != nil {
			t.Fatal(err)
		}
		cnt := &counting{h: e.PowerFlex(0)}
		srv := httptest.NewServer(cnt)
		c, _ := New(source(t, srv.URL), nil)
		got, err := c.ReadInventory(context.Background(), time.Now())
		if err != nil {
			t.Fatalf("gen2=%q: %v", gen, err)
		}
		if gen == "" {
			if len(got.Problems) != 0 {
				t.Errorf("problems %q", got.Problems)
			}
			if len(got.Volumes) != len(want.Volumes) || len(got.SDCs) != len(want.SDCs) || len(got.Pools) != len(want.Pools) ||
				len(got.PDs) != len(want.PDs) || len(got.SDSs) != len(want.SDSs) || len(got.Devices) != len(want.Devices) {
				t.Errorf("counts: vol %d/%d sdc %d/%d pool %d/%d pd %d/%d sds %d/%d dev %d/%d", len(got.Volumes), len(want.Volumes),
					len(got.SDCs), len(want.SDCs), len(got.Pools), len(want.Pools), len(got.PDs), len(want.PDs),
					len(got.SDSs), len(want.SDSs), len(got.Devices), len(want.Devices))
			}
		} else if len(got.Volumes) != len(want.Volumes) || len(got.SDCs) != len(want.SDCs) {
			t.Errorf("gen2: vol %d/%d sdc %d/%d", len(got.Volumes), len(want.Volumes), len(got.SDCs), len(want.SDCs))
		}
		if len(got.Volumes) == 0 || len(got.SDCs) == 0 {
			t.Fatal("nothing read")
		}
		logins := cnt.logins.Load()
		if _, err := c.ReadInventory(context.Background(), time.Now()); err != nil {
			t.Fatal(err)
		}
		if n := cnt.count("GET /api/types/Sdc/instances"); n != 1 {
			t.Errorf("gen2=%q: the refused Sdc path was asked %d times, want 1 (remembered)", gen, n)
		}
		if n := cnt.count("GET /api/types/Volume/instances"); n != 1 {
			t.Errorf("gen2=%q: the refused Volume path was asked %d times, want 1", gen, n)
		}
		if cnt.logins.Load() != logins {
			t.Errorf("gen2=%q: missing paths caused %d extra sign-ins", gen, cnt.logins.Load()-logins)
		}
		srv.Close()
	}
}

// The remembered way is forgotten after an hour.
func TestLearnedWayExpires(t *testing.T) {
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	c := &Client{clock: func() time.Time { return now }}
	c.learnSet("Sdc", 2)
	if got := c.learnOrder("Sdc", 3); got[0] != 2 {
		t.Fatalf("order %v", got)
	}
	now = now.Add(61 * time.Minute)
	if got := c.learnOrder("Sdc", 3); got[0] != 0 {
		t.Fatalf("after an hour: order %v", got)
	}
}

// A full cycle of the sim under pflex-old-paths delivers samples and no error.
func TestOldPathsCycle(t *testing.T) {
	e := sim.New(sim.Small, 1)
	e.SetFaults(sim.FaultPFOldPaths)
	srv := httptest.NewServer(e.PowerFlex(0))
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	col := NewCollector(c, t.TempDir())
	r, err := col.Cycle(context.Background(), time.Now())
	if err != nil || len(r.Samples) == 0 {
		t.Fatalf("samples %d: %v", len(r.Samples), err)
	}
}

// Every statistics query refused except the per-pool GET: pool numbers still
// arrive (and only pools: volumes are not read one by one).
func TestPerPoolStatisticsFallback(t *testing.T) {
	var perPool atomic.Int32
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/rest/auth/login":
			w.Write([]byte(`{"access_token":"t"}`))
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/"):
			w.WriteHeader(http.StatusSeeOther)
		case strings.HasSuffix(r.URL.Path, "/relationships/Statistics"):
			perPool.Add(1)
			w.Write([]byte(`{"maxCapacityInKb":1000,"degradedHealthyCapacityInKb":0,"failedCapacityInKb":0,"degradedFailedCapacityInKb":0}`))
		}
	})
	srv := httptest.NewServer(h)
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	pools := []Pool{{ID: "p1"}}
	c.readPoolHealth(context.Background(), pools)
	if pools[0].Health == nil || pools[0].Health.RawBytes != 1000*1024 || perPool.Load() != 1 {
		t.Fatalf("health %+v, per-pool GETs %d", pools[0].Health, perPool.Load())
	}
	c.readPoolHealth(context.Background(), pools)
	if perPool.Load() != 2 {
		t.Fatalf("second read: %d per-pool GETs", perPool.Load())
	}
	var out Stats
	if err := c.query(context.Background(), []selected{{"Volume", []string{"v1"}, volumeProps}}, &out); err == nil {
		t.Fatal("volumes cannot be read one by one: want an error")
	}
}

// 5.x system whose /dtapi is not on this server: the Gen1 query is used, and
// /dtapi is not asked again within the hour.
func TestDtapiMissingFallsBack(t *testing.T) {
	g := &fakeGateway{t: t, version: "DellEMC PowerFlex Version: R5_0.0.0"}
	cnt := &counting{h: &noDtapi{g}}
	srv := httptest.NewServer(cnt)
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	col := NewCollector(c, "")
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	var r Result
	for i := range 2 {
		r, _ = col.Cycle(context.Background(), now.Add(time.Duration(i)*5*time.Minute))
		if !c.gen2 {
			t.Fatal("not read as 5.x: test does not test")
		}
		if len(r.Samples) == 0 {
			t.Fatalf("cycle %d: no samples", i)
		}
	}
	if n := cnt.count("POST " + pathMetrics); n > 3 {
		t.Errorf("/dtapi asked %d times over 2 cycles: not remembered", n)
	}
}

// noDtapi answers 404 to /dtapi (a 5.x server whose metrics service is not exposed).
type noDtapi struct{ *fakeGateway }

func (n *noDtapi) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/dtapi/") {
		http.NotFound(w, r)
		return
	}
	n.fakeGateway.ServeHTTP(w, r)
}
