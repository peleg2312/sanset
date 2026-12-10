package mds

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
)

// Why names the cause an operator can act on, not the Go error.
func TestWhy(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&httpx.StatusError{Method: "POST", Path: "/ins", Code: 401}, "login refused"},
		{&httpx.StatusError{Method: "POST", Path: "/ins", Code: 403}, "role may not use NX-API"},
		{&httpx.StatusError{Method: "POST", Path: "/ins", Code: 404, Body: "404 page not found"}, "no NX-API at this URL"},
		{&httpx.StatusError{Method: "POST", Path: "/ins", Code: 503}, "switch busy"},
		{&httpx.StatusError{Method: "POST", Path: "/ins", Code: 500, Body: "Internal error"}, "NX-API error (HTTP 500)"},
		{errors.New(`Post "https://10.1.1.1:8443/ins": dial tcp 10.1.1.1:8443: connect: connection refused`), "NX-API not listening"},
		{errors.New(`Post "https://mds/ins": dial tcp: lookup mds: no such host`), "DNS"},
		{errors.New(`Post "https://10.1.1.1/ins": tls: failed to verify certificate: x509: certificate signed by unknown authority`), "set ca_file"},
		{errors.New(`x509: cannot validate certificate for 10.1.1.1 because it doesn't contain any IP SANs`), "tls_server_name"},
		{errors.New(`Post "https://10.1.1.1/ins": net/http: timeout awaiting response headers`), "did not answer in time"},
		{fmt.Errorf("x: %w", context.DeadlineExceeded), "cycle deadline"},
		{errors.New(`dial tcp 10.1.1.1:443: connect: no route to host`), "unreachable"},
		{errors.New(`read tcp 1.2.3.4:5->6.7.8.9:443: read: connection reset by peer`), "connection cut"},
		{errors.New(`mds: "show zoneset active": 400 Input CLI command error % Permission denied`), "permission denied"},
		{fmt.Errorf("%w: x", errNoJSON), "no JSON on this release"},
		{errors.New("mds: answer: invalid character 'T' looking for beginning of value"), "unreadable answer"},
		{errors.New("something else"), "something else"},
	} {
		if got := Why(tc.err); !strings.Contains(got, tc.want) {
			t.Errorf("Why(%v) = %q, want %q in it", tc.err, got, tc.want)
		}
	}
	if Why(nil) != "" {
		t.Error("Why(nil)")
	}
}

// The status a switch reports in Pull: OK only when counters came, and a
// specific Reason for the Sources page.
func TestCycleStatus(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	var logins atomic.Int32
	for _, tc := range []struct {
		name   string
		srv    http.Handler
		closed bool
		fs     *fakeSwitch
		ok     bool
		reason string // "" = no reason
	}{
		{name: "healthy", fs: &fakeSwitch{}, ok: true},
		{name: "login refused", srv: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			logins.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
		}), reason: "login refused"},
		{name: "nxapi off", closed: true, reason: "NX-API not listening"},
		{name: "not nxapi", srv: http.NotFoundHandler(), reason: "no NX-API at this URL"},
		// A FLOGI refused: counters flow (OK, last success moves); ports and
		// zones are read and kept, and the reason says no login is known.
		{name: "flogi refused", fs: &fakeSwitch{fail: map[string]bool{cmdFLOGI: true}}, ok: true, reason: "no logins yet: show flogi database: command refused"},
		{name: "zones refused", fs: &fakeSwitch{fail: map[string]bool{cmdZoneset: true}}, ok: true, reason: "zones not read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var h http.Handler = tc.srv
			if tc.fs != nil {
				tc.fs.t = t
				h = tc.fs
			}
			if h == nil {
				h = http.NotFoundHandler()
			}
			srv := httptest.NewServer(h)
			defer srv.Close()
			src := testSource(t, srv.URL)
			src.Budget.MaxCallsPerSecond = 1000
			src.Budget.Retries = new(int) // no retries: the test is about the answer
			if tc.closed {
				srv.Close()
			}
			c, _ := New(src, nil)
			r, _ := NewCollector(c, "").Cycle(context.Background(), now)
			if r.Pull.OK != tc.ok {
				t.Errorf("OK %v, want %v (reason %q)", r.Pull.OK, tc.ok, r.Pull.Reason)
			}
			if tc.reason == "" && r.Pull.Reason != "" || !strings.Contains(r.Pull.Reason, tc.reason) {
				t.Errorf("reason %q, want %q", r.Pull.Reason, tc.reason)
			}
			if tc.name == "login refused" && logins.Load() != 1 {
				// Every Basic-auth try counts towards a TACACS lockout: no split, no retry.
				t.Errorf("%d login attempts in one cycle, want 1", logins.Load())
			}
			if tc.ok && (r.Pull.Progress != 1 || r.Pull.Lag <= 0 || r.Pull.Lag > time.Minute) {
				t.Errorf("progress %v lag %v", r.Pull.Progress, r.Pull.Lag)
			}
		})
	}
}

// A failed hourly inventory read is asked again after 15 minutes, not in
// every 5-minute cycle (FLOGI, zoneset and chunk mode are the heaviest calls),
// and the last good logins are kept and named stale with their age (the rest
// of the inventory is read and kept by each try).
func TestInventoryRetrySpaced(t *testing.T) {
	fs := &fakeSwitch{t: t}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	src := testSource(t, srv.URL)
	src.Budget.MaxCallsPerSecond = 1000
	src.MDS.Optics, src.MDS.Health = new(bool), new(bool)
	c, _ := New(src, nil)
	col := NewCollector(c, "")
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	if _, err := col.Cycle(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	fs.fail = map[string]bool{cmdFLOGI: true}
	asked := func(at time.Time) bool {
		t.Helper()
		col.Cycle(context.Background(), at)
		return col.invTried.Equal(at)
	}
	for _, step := range []struct {
		after time.Duration
		want  bool
	}{{time.Hour, true}, {time.Hour + 5*time.Minute, false}, {time.Hour + 10*time.Minute, false}, {time.Hour + 15*time.Minute, true}} {
		if got := asked(now.Add(step.after)); got != step.want {
			t.Errorf("+%v: inventory asked %v, want %v", step.after, got, step.want)
		}
	}
	r, _ := col.Cycle(context.Background(), now.Add(2*time.Hour+5*time.Minute))
	if !r.Pull.OK || !strings.Contains(r.Pull.Reason, "logins 2h05m old") || len(col.inv.Logins) != 3 {
		t.Errorf("ok %v reason %q logins %d", r.Pull.OK, r.Pull.Reason, len(col.inv.Logins))
	}
	fs.fail = nil
	r, _ = col.Cycle(context.Background(), now.Add(2*time.Hour+20*time.Minute))
	if r.Pull.Reason != "" || col.invAt != now.Add(2*time.Hour+20*time.Minute) {
		t.Errorf("after recovery: reason %q inventory from %v", r.Pull.Reason, col.invAt)
	}
}

// On a switch already split (slow), the hourly cycle reads the counters in
// their own call first: a deadline hit during a slow inventory command keeps
// them, the rest of the inventory continues next cycle (not a failure), and
// a command that never answers in time counts as failed after carryRounds.
func TestSlowInventoryKeepsCounters(t *testing.T) {
	defer func(m time.Duration) { minCmdTime = m }(minCmdTime)
	minCmdTime = 50 * time.Millisecond
	fs := &fakeSwitch{t: t, slowCmd: cmdZoneset}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	src := testSource(t, srv.URL)
	src.Budget.MaxCallsPerSecond = 1000
	src.MDS.Optics, src.MDS.Health = new(bool), new(bool)
	c, _ := New(src, nil)
	c.slow.Store(true)
	col := NewCollector(c, "")
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	for k := 0; k < carryRounds; k++ {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		r, err := col.Cycle(ctx, now.Add(time.Duration(k)*5*time.Minute))
		cancel()
		ports := 0
		for _, s := range r.Samples {
			if s.Name == "sanset_mds_port_up" {
				ports++
			}
		}
		last := k == carryRounds-1
		switch {
		case ports == 0 || !r.Pull.OK:
			t.Fatalf("cycle %d: ports %d ok %v reason %q", k, ports, r.Pull.OK, r.Pull.Reason)
		case !last && (err != nil || !strings.Contains(r.Pull.Reason, "inventory continues next cycle")):
			t.Fatalf("cycle %d: err %v reason %q", k, err, r.Pull.Reason)
		case last && (r.Inventory == nil || len(r.Inventory.Logins) != 3 || !strings.Contains(r.Pull.Reason, "zones")):
			t.Fatalf("cycle %d: inventory %v reason %q", k, r.Inventory, r.Pull.Reason)
		}
	}
}

// A switch whose counter answer has no port this parser knows (a release
// with other keys) is not "ok, 0 ports".
func TestCountersUnknownKeys(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ins_api":{"outputs":{"output":[{"code":"200","msg":"Success","body":{"TABLE_x":{"ROW_x":[{"foo":1}]}}},{"code":"200","msg":"Success","body":{}}]}}}`)
	}))
	defer srv.Close()
	src := testSource(t, srv.URL)
	src.Budget.MaxCallsPerSecond = 1000
	c, _ := New(src, nil)
	col := NewCollector(c, "")
	col.inv, col.invAt, col.invTried = &Inventory{Switch: "mds-a1"}, time.Now(), time.Now()
	r, err := col.Cycle(context.Background(), time.Now())
	if err == nil || r.Pull.OK || r.Pull.Progress != 0 || !strings.Contains(r.Pull.Reason, "no port read") || !strings.Contains(r.Pull.Reason, "TABLE_x") {
		t.Errorf("err %v ok %v progress %v reason %q", err, r.Pull.OK, r.Pull.Progress, r.Pull.Reason)
	}
}
