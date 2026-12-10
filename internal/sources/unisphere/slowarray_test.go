package unisphere

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Site bug 2026-12-10: "read timeout after 41s with only newest interval KPI
// metrics ... Unisphere is too slow for this array". One array's whole
// StorageGroup read takes longer than any call may wait. The key learns a
// longer call time (up to what the cycle has left), then reads its groups in
// smaller batches, a few per cycle in turn: the cycle is not a failure, every
// group is read within a few cycles, and the window is not refilled by id.
func TestSlowArrayReadInSmallerSteps(t *testing.T) {
	for _, tc := range []struct {
		name      string
		perGroup  time.Duration
		deadline  time.Duration
		wantSplit bool
	}{
		{"whole read longer than any call: split", 1600 * time.Millisecond, 3 * time.Second, true},
		{"fits a longer call: timeout learned, no split", 1250 * time.Millisecond, 7 * time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) { slowArray(t, tc.perGroup, tc.deadline, tc.wantSplit) })
	}
}

func slowArray(t *testing.T, perGroup, deadline time.Duration, wantSplit bool) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	shrinkTimeouts(t)
	inner := fakeUnisphere(t, "version.json")
	defer inner.Close()
	u, _ := url.Parse(inner.URL)
	proxy := httputil.NewSingleHostReverseProxy(u)
	var srcNow atomic.Int64
	var wholeCalls, byID atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/systems/000120000001/performance-categories/StorageGroup") {
			proxy.ServeHTTP(w, r)
			return
		}
		n, ids := 2, ""
		if f := r.URL.Query().Get("filter"); strings.Contains(f, "id in (") {
			ids = f[strings.Index(f, "id in (")+7 : strings.LastIndex(f, ")")]
			n = strings.Count(ids, ";") + 1
			byID.Add(1)
		} else {
			wholeCalls.Add(1)
		}
		select {
		case <-time.After(time.Duration(n) * perGroup):
		case <-r.Context().Done():
			return
		}
		last := time.UnixMilli(srcNow.Load()).Add(-time.Minute).Truncate(5 * time.Minute)
		var inst []string
		for _, id := range []string{"SG_APP01", "SG_DB01"} {
			if ids == "" || strings.Contains(ids, id) {
				inst = append(inst, fmt.Sprintf(`{"id":%q,"metrics":[{"Timestamp":%d,"HostIOs":7}]}`, id, last.UnixMilli()))
			}
		}
		fmt.Fprintf(w, `{"id":"StorageGroup","metric_instances":[%s]}`, strings.Join(inst, ","))
	}))
	defer srv.Close()
	src := testSource(srv.URL)
	src.Budget.Retries = new(int)
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	now := time.UnixMilli(1765087560000)
	seen := map[string]bool{}
	var errs []error
	for i := range 6 {
		at := now.Add(time.Duration(i) * 5 * time.Minute)
		srcNow.Store(at.UnixMilli())
		r, err, took := cycle(col, at, deadline)
		r.Commit()
		errs = append(errs, err)
		for _, s := range r.Samples {
			for _, l := range s.Labels {
				if strings.HasPrefix(l.Value, "SG_") {
					seen[l.Value] = true
				}
			}
		}
		t.Logf("cycle %d: took %v err %v parts %d callTO %v", i+1, took.Round(10*time.Millisecond), err, func() int {
			if s := col.slow["000120000001/StorageGroup"]; s != nil {
				return s.parts
			}
			return 0
		}(), func() time.Duration {
			if s := col.slow["000120000001/StorageGroup"]; s != nil {
				return s.callTO
			}
			return 0
		}())
		if took > deadline+200*time.Millisecond {
			t.Errorf("cycle %d took %v, over the deadline", i+1, took)
		}
	}
	s := col.slow["000120000001/StorageGroup"]
	if s == nil {
		t.Fatalf("no slow state")
	}
	if wantSplit != (s.parts > 1) {
		t.Fatalf("parts %d, want split %v", s.parts, wantSplit)
	}
	if !wantSplit {
		if s.callTO <= 2*perGroup-perGroup/4 || byID.Load() != 0 {
			t.Errorf("callTO %v, by-id calls %d: want a longer call and no split", s.callTO, byID.Load())
		}
		if wholeCalls.Load() < 3 {
			t.Errorf("whole reads %d", wholeCalls.Load())
		}
		return
	}
	for _, e := range errs[2:] {
		if e != nil {
			t.Errorf("a later cycle still failed: %v", e)
		}
	}
	if !seen["SG_APP01"] || !seen["SG_DB01"] {
		t.Errorf("groups read %v: both must be read in turn", seen)
	}
	if byID.Load() < 2 {
		t.Errorf("%d batch calls, want the groups read one batch at a time", byID.Load())
	}
	// After a day without a time out the learned state is dropped.
	col.lastEnd["000120000001/StorageGroup"] = now
	col.window("000120000001/StorageGroup", now.Add(48*time.Hour))
	if col.slow["000120000001/StorageGroup"] != nil {
		t.Errorf("slow state kept after 24 h")
	}
}
