package sched

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A leader whose one renew hangs (one slow etcd write on a busy k3s node)
// keeps leading: it retries within the renew window instead of stepping
// down, which restarted every source job and dropped its caches.
func TestLeaderRidesOutOneSlowRenew(t *testing.T) {
	api := &fakeLeaseAPI{}
	var puts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(15 * time.Millisecond) // network + etcd commit
		if r.Method == http.MethodPut && puts.Add(1) == 3 {
			io.Copy(io.Discard, r.Body) // the server notices the client hang up only after the body
			select {                    // this one write never answers
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
			return
		}
		api.ServeHTTP(w, r)
	}))
	defer srv.Close()
	e := &Elector{APIServer: srv.URL, Namespace: "ns", Name: "l", Identity: "a", Client: srv.Client(),
		LeaseDuration: 3 * time.Second, RenewEvery: time.Second}
	var terms, stepped atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.Run(ctx, func(ctx context.Context) { terms.Add(1); <-ctx.Done(); stepped.Add(1) })
	}()
	time.Sleep(5 * time.Second)
	if puts.Load() < 4 {
		t.Fatalf("only %d renews", puts.Load())
	}
	if n := stepped.Load(); n != 0 {
		t.Errorf("leader stepped down %d times over one slow renew", n)
	}
	cancel()
	<-done
	if terms.Load() != 1 {
		t.Errorf("%d terms, want 1", terms.Load())
	}
}

// Error answers from the API server are errors with the server's reason,
// not "someone else holds it": a leader keeps leading through a short
// burst of 500/429 and steps down only at the step-down point.
func TestLeaseErrorAnswers(t *testing.T) {
	api := &fakeLeaseAPI{}
	var fail atomic.Int32 // HTTP status to answer every PUT with, 0 = normal
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c := fail.Load(); c != 0 && r.Method != http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(int(c))
			w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"etcdserver: request timed out","reason":"InternalError","code":500}`))
			return
		}
		api.ServeHTTP(w, r)
	}))
	defer srv.Close()
	e := &Elector{APIServer: srv.URL, Namespace: "ns", Name: "l", Identity: "a", Client: srv.Client(),
		LeaseDuration: 3 * time.Second, RenewEvery: 200 * time.Millisecond}
	var stepped atomic.Int64
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var failedAt atomic.Int64
	go e.Run(ctx, func(ctx context.Context) {
		<-ctx.Done()
		stepped.Store(time.Now().UnixNano() - failedAt.Load())
	})
	time.Sleep(500 * time.Millisecond)
	failedAt.Store(time.Now().UnixNano())
	fail.Store(http.StatusInternalServerError)
	time.Sleep(time.Second)
	if stepped.Load() != 0 {
		t.Fatalf("stepped down at the first 500, want to ride it out until the step-down point")
	}
	deadline := time.Now().Add(3 * time.Second)
	for stepped.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if got := time.Duration(stepped.Load()); got == 0 || got > 2500*time.Millisecond {
		t.Fatalf("stepped down after %v, want by ~2s (2/3 of a 3s lease)", got)
	}

	// The error says why (RBAC without "create" on a fresh install was silent).
	e2 := &Elector{APIServer: srv.URL, Namespace: "ns", Name: "other", Identity: "b", Client: srv.Client(), now: time.Now}
	fail.Store(http.StatusForbidden)
	api.mu.Lock()
	api.l = nil
	api.mu.Unlock()
	ok, err := e2.tryAcquireOrRenew(context.Background(), false)
	if ok || err == nil || !strings.Contains(err.Error(), "HTTP 403") || !strings.Contains(err.Error(), "etcdserver: request timed out") {
		t.Fatalf("create answered 403: ok=%v err=%v, want an error with the status and message", ok, err)
	}
}

// On shutdown the leader hands the lease back after its jobs have ended,
// so the standby takes over at its next check, not after the lease runs out.
func TestReleaseOnShutdown(t *testing.T) {
	api := &fakeLeaseAPI{}
	srv := httptest.NewServer(api)
	defer srv.Close()
	newE := func(id string) *Elector {
		return &Elector{APIServer: srv.URL, Namespace: "ns", Name: "l", Identity: id, Client: srv.Client(),
			LeaseDuration: 5 * time.Second, RenewEvery: 100 * time.Millisecond}
	}
	var aEnded, bStarted atomic.Int64
	actx, acancel := context.WithCancel(context.Background())
	adone := make(chan struct{})
	go func() {
		defer close(adone)
		newE("a").Run(actx, func(ctx context.Context) {
			<-ctx.Done()
			time.Sleep(200 * time.Millisecond) // a job finishing its call
			aEnded.Store(time.Now().UnixNano())
		})
	}()
	time.Sleep(300 * time.Millisecond)
	bctx, bcancel := context.WithCancel(context.Background())
	defer bcancel()
	go newE("b").Run(bctx, func(ctx context.Context) { bStarted.Store(time.Now().UnixNano()); <-ctx.Done() })
	time.Sleep(300 * time.Millisecond)
	if bStarted.Load() != 0 {
		t.Fatal("standby leads while the leader holds the lease")
	}
	shut := time.Now()
	acancel()
	<-adone
	deadline := time.Now().Add(3 * time.Second)
	for bStarted.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if bStarted.Load() == 0 {
		t.Fatalf("standby did not take over within 3s of the leader's shutdown (lease is 5s): lease not released")
	}
	if bStarted.Load() < aEnded.Load() {
		t.Fatal("standby started before the old leader's jobs ended")
	}
	t.Logf("takeover %v after shutdown", time.Duration(bStarted.Load())-time.Duration(shut.UnixNano()))
}
