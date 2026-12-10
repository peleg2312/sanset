package mds

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A slow switch (joined calls time out, each single inventory command takes
// a while) gives counters every cycle and reads the inventory over several
// cycles, inside the cycle deadline, not failing.
func TestSlowSwitchInventoryOverCycles(t *testing.T) {
	fs := &fakeSwitch{t: t}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(b))
		in := string(b)
		switch {
		case strings.Contains(in, " ;"): // joined: far over the answer wait
			time.Sleep(700 * time.Millisecond)
		case !strings.Contains(in, "show interface"): // one inventory command
			time.Sleep(120 * time.Millisecond)
		}
		fs.ServeHTTP(w, r)
	}))
	defer srv.Close()
	src := testSource(t, srv.URL)
	src.Budget.MaxCallsPerSecond = 1000
	src.MDS.AnswerTimeout.Duration = 300 * time.Millisecond
	src.MDS.Optics, src.MDS.Health = new(bool), new(bool)
	c, _ := New(src, nil)
	col := NewCollector(c, "")
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	sawPartial := false
	for k := 0; k < 12 && col.inv == nil; k++ {
		ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
		t0 := time.Now()
		r, err := col.Cycle(ctx, now.Add(time.Duration(k)*5*time.Minute))
		cancel()
		if time.Since(t0) > 900*time.Millisecond {
			t.Errorf("cycle %d took %v: past its deadline", k, time.Since(t0))
		}
		ports := 0
		for _, s := range r.Samples {
			if s.Name == "sanset_mds_port_up" {
				ports++
			}
		}
		if err != nil || !r.Pull.OK || ports == 0 {
			t.Fatalf("cycle %d: err %v ok %v ports %d reason %q", k, err, r.Pull.OK, ports, r.Pull.Reason)
		}
		if !strings.Contains(r.Pull.Reason, "slow switch: inventory read over several cycles") {
			t.Errorf("cycle %d reason %q", k, r.Pull.Reason)
		}
		if col.round != nil {
			sawPartial = true
		}
	}
	if !sawPartial || col.inv == nil || len(col.inv.Logins) != 3 || len(col.inv.Zones) != 3 {
		t.Fatalf("partial %v inventory %+v", sawPartial, col.inv)
	}
}

type timeoutDial struct{ n atomic.Int32 }

type dialTimeout struct{}

func (dialTimeout) Error() string   { return "i/o timeout" }
func (dialTimeout) Timeout() bool   { return true }
func (dialTimeout) Temporary() bool { return true }

func (d *timeoutDial) RoundTrip(*http.Request) (*http.Response, error) {
	d.n.Add(1)
	return nil, &net.OpError{Op: "dial", Net: "tcp", Err: dialTimeout{}}
}

// A switch nobody can connect to stays failing with the checks in its
// hint, and its next cycles make no call (backoff).
func TestDeadSwitchBacksOff(t *testing.T) {
	src := testSource(t, "https://10.0.0.1:8443")
	src.Budget.MaxCallsPerSecond = 1000
	tr := &timeoutDial{}
	c, _ := New(src, tr)
	col := NewCollector(c, "")
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	r, err := col.Cycle(context.Background(), now)
	if err == nil || r.Pull.OK {
		t.Fatalf("err %v ok %v", err, r.Pull.OK)
	}
	for _, want := range []string{"feature nxapi", "https port", "use-vrf", "ACL", "443"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("hint lacks %q: %v", want, err)
		}
	}
	first := tr.n.Load()
	if first != 1 {
		t.Fatalf("a dead switch cost %d calls in its first cycle, want 1 (no split into one call per command)", first)
	}
	// Skips: 1, then 2, then 4 cycles after successive failures.
	wantSkips := []int{1, 2, 4, 6, 6}
	at := 1
	for _, skip := range wantSkips {
		for k := 0; k < skip; k++ {
			before := tr.n.Load()
			r, err := col.Cycle(context.Background(), now.Add(time.Duration(at)*5*time.Minute))
			at++
			if err == nil || tr.n.Load() != before || r.Pull.Reason == "" {
				t.Fatalf("skipped cycle %d made a call or did not fail: %v", at, err)
			}
		}
		before := tr.n.Load()
		_, err := col.Cycle(context.Background(), now.Add(time.Duration(at)*5*time.Minute))
		at++
		if err == nil || tr.n.Load() == before {
			t.Fatalf("cycle %d after %d skips: err %v calls %d", at, skip, err, tr.n.Load()-before)
		}
	}
}
