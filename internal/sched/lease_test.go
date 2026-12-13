package sched

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeLeaseAPI is a tiny in-memory Kubernetes Lease endpoint with resourceVersion checks.
type fakeLeaseAPI struct {
	mu  sync.Mutex
	l   *lease
	ver int
}

func (f *fakeLeaseAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.Method {
	case http.MethodGet:
		if f.l == nil {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(f.l)
	case http.MethodPost:
		if f.l != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		f.store(r, w)
	case http.MethodPut:
		var in lease
		json.NewDecoder(r.Body).Decode(&in)
		if in.Metadata.ResourceVersion != strconv.Itoa(f.ver) {
			w.WriteHeader(http.StatusConflict)
			return
		}
		f.ver++
		in.Metadata.ResourceVersion = strconv.Itoa(f.ver)
		f.l = &in
	}
}

func (f *fakeLeaseAPI) store(r *http.Request, w http.ResponseWriter) {
	var in lease
	json.NewDecoder(r.Body).Decode(&in)
	f.ver++
	in.Metadata.ResourceVersion = strconv.Itoa(f.ver)
	f.l = &in
	w.WriteHeader(http.StatusCreated)
}

func TestElectionOneLeaderAndFailover(t *testing.T) {
	api := &fakeLeaseAPI{}
	srv := httptest.NewServer(api)
	defer srv.Close()

	var leaders atomic.Int32
	var maxLeaders atomic.Int32
	newElector := func(id string) *Elector {
		return &Elector{APIServer: srv.URL, Namespace: "ns", Name: "sanset-collector", Identity: id,
			Client: srv.Client(), LeaseDuration: time.Second, RenewEvery: 100 * time.Millisecond}
	}
	lead := func(ctx context.Context) {
		n := leaders.Add(1)
		for {
			m := maxLeaders.Load()
			if n <= m || maxLeaders.CompareAndSwap(m, n) {
				break
			}
		}
		<-ctx.Done()
		leaders.Add(-1)
	}

	ctxA, stopA := context.WithCancel(context.Background())
	ctxB, stopB := context.WithCancel(context.Background())
	defer stopB()
	var wg sync.WaitGroup
	wg.Add(2)
	ea, eb := newElector("a"), newElector("b")
	go func() { defer wg.Done(); ea.Run(ctxA, lead) }()
	time.Sleep(200 * time.Millisecond)
	go func() { defer wg.Done(); eb.Run(ctxB, lead) }()
	time.Sleep(1500 * time.Millisecond) // longer than the lease: b must still not take it

	api.mu.Lock()
	holder := api.l.Spec.HolderIdentity
	api.mu.Unlock()
	if holder != "a" || leaders.Load() != 1 {
		t.Fatalf("holder %q, leaders %d; want a, 1", holder, leaders.Load())
	}
	if ea.Holder() != "a" || eb.Holder() != "a" {
		t.Fatalf("Holder() a=%q b=%q; want a, a", ea.Holder(), eb.Holder())
	}

	stopA() // a dies; b must take over once the lease expires
	time.Sleep(1500 * time.Millisecond)
	api.mu.Lock()
	holder = api.l.Spec.HolderIdentity
	api.mu.Unlock()
	if holder != "b" || leaders.Load() != 1 {
		t.Fatalf("after failover holder %q, leaders %d; want b, 1", holder, leaders.Load())
	}
	if eb.Holder() != "b" {
		t.Fatalf("b.Holder() = %q after failover", eb.Holder())
	}
	stopB()
	wg.Wait()
	if maxLeaders.Load() != 1 {
		t.Fatalf("saw %d leaders at once", maxLeaders.Load())
	}
}

// Clocks an hour apart must not give two leaders: a standby judges expiry
// by when it saw the Lease change, on its own clock.
func TestElectionClockSkew(t *testing.T) {
	tests := []struct {
		name         string
		skewA, skewB time.Duration
	}{
		{"standby clock ahead", 0, time.Hour},
		{"leader clock behind", -time.Hour, 0},
		{"standby clock behind", 0, -time.Hour},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			api := &fakeLeaseAPI{}
			srv := httptest.NewServer(api)
			defer srv.Close()
			var leaders, maxLeaders atomic.Int32
			lead := func(ctx context.Context) {
				n := leaders.Add(1)
				for m := maxLeaders.Load(); n > m && !maxLeaders.CompareAndSwap(m, n); m = maxLeaders.Load() {
				}
				<-ctx.Done()
				leaders.Add(-1)
			}
			newElector := func(id string, skew time.Duration) *Elector {
				return &Elector{APIServer: srv.URL, Namespace: "ns", Name: "l", Identity: id, Client: srv.Client(),
					LeaseDuration: time.Second, RenewEvery: 100 * time.Millisecond,
					now: func() time.Time { return time.Now().Add(skew) }}
			}
			ctxA, stopA := context.WithCancel(context.Background())
			ctxB, stopB := context.WithCancel(context.Background())
			var wg sync.WaitGroup
			wg.Add(2)
			go func() { defer wg.Done(); newElector("a", tc.skewA).Run(ctxA, lead) }()
			time.Sleep(200 * time.Millisecond)
			go func() { defer wg.Done(); newElector("b", tc.skewB).Run(ctxB, lead) }()
			time.Sleep(1500 * time.Millisecond)
			api.mu.Lock()
			holder := api.l.Spec.HolderIdentity
			api.mu.Unlock()
			if holder != "a" || maxLeaders.Load() != 1 {
				t.Errorf("holder %q, max leaders %d; want a, 1", holder, maxLeaders.Load())
			}
			stopA()
			time.Sleep(1600 * time.Millisecond)
			api.mu.Lock()
			holder = api.l.Spec.HolderIdentity
			api.mu.Unlock()
			if holder != "b" {
				t.Errorf("after a stopped: holder %q, want b", holder)
			}
			stopB()
			wg.Wait()
			if maxLeaders.Load() != 1 {
				t.Errorf("saw %d leaders at once", maxLeaders.Load())
			}
		})
	}
}

// A leader whose calls hang steps down at 2/3 of the lease, before anyone may take it.
func TestLeaderStepsDownWhenCallsHang(t *testing.T) {
	api := &fakeLeaseAPI{}
	var hang atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hang.Load() {
			select {
			case <-r.Context().Done():
			case <-time.After(3 * time.Second):
			}
			return
		}
		api.ServeHTTP(w, r)
	}))
	defer srv.Close()
	e := &Elector{APIServer: srv.URL, Namespace: "ns", Name: "l", Identity: "a", Client: srv.Client(),
		LeaseDuration: 3 * time.Second, RenewEvery: 100 * time.Millisecond}
	var stepped atomic.Int64
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var hungAt atomic.Int64
	go e.Run(ctx, func(ctx context.Context) {
		<-ctx.Done()
		stepped.Store(time.Now().UnixNano() - hungAt.Load())
	})
	time.Sleep(300 * time.Millisecond)
	hungAt.Store(time.Now().UnixNano())
	hang.Store(true)
	deadline := time.Now().Add(4 * time.Second)
	for stepped.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	got := time.Duration(stepped.Load())
	if got == 0 || got > 2500*time.Millisecond {
		t.Fatalf("stepped down after %v, want by 2s (2/3 of 3s lease)", got)
	}
}

// The Kubernetes API goes away for longer than a lease: the leader steps
// down (nobody polls, which SansetNoCollectorLeader reports) and never two
// lead at once; when the API is back, exactly one leads again.
func TestElectionAPIDown(t *testing.T) {
	api := &fakeLeaseAPI{}
	var down atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			http.Error(w, "etcd unavailable", http.StatusServiceUnavailable)
			return
		}
		api.ServeHTTP(w, r)
	}))
	defer srv.Close()
	var leaders, maxLeaders atomic.Int32
	lead := func(ctx context.Context) {
		n := leaders.Add(1)
		for m := maxLeaders.Load(); n > m && !maxLeaders.CompareAndSwap(m, n); m = maxLeaders.Load() {
		}
		<-ctx.Done()
		leaders.Add(-1)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for _, id := range []string{"a", "b"} {
		e := &Elector{APIServer: srv.URL, Namespace: "ns", Name: "sanset-collector", Identity: id,
			Client: srv.Client(), LeaseDuration: time.Second, RenewEvery: 100 * time.Millisecond}
		wg.Add(1)
		go func() { defer wg.Done(); e.Run(ctx, lead) }()
		time.Sleep(200 * time.Millisecond)
	}
	if leaders.Load() != 1 {
		t.Fatalf("%d leaders before the outage", leaders.Load())
	}
	down.Store(true)
	time.Sleep(2 * time.Second) // two leases
	if n := leaders.Load(); n != 0 {
		t.Errorf("%d leaders while the API is down, want 0 (the leader steps down)", n)
	}
	down.Store(false)
	time.Sleep(1500 * time.Millisecond)
	if n := leaders.Load(); n != 1 {
		t.Errorf("%d leaders after the API came back, want 1", n)
	}
	cancel()
	wg.Wait()
	if maxLeaders.Load() != 1 {
		t.Fatalf("saw %d leaders at once", maxLeaders.Load())
	}
}

// A leader that shuts down (rolling upgrade, pod deleted) hands the lease
// back: the standby leads at its next check, not a whole lease later.
func TestLeaderReleasesOnShutdown(t *testing.T) {
	api := &fakeLeaseAPI{}
	srv := httptest.NewServer(api)
	defer srv.Close()
	var bLeads atomic.Int64
	newElector := func(id string) *Elector {
		return &Elector{APIServer: srv.URL, Namespace: "ns", Name: "sanset-collector", Identity: id,
			Client: srv.Client(), LeaseDuration: 5 * time.Second, RenewEvery: 100 * time.Millisecond}
	}
	ctxA, stopA := context.WithCancel(context.Background())
	ctxB, stopB := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); newElector("a").Run(ctxA, func(ctx context.Context) { <-ctx.Done() }) }()
	time.Sleep(200 * time.Millisecond)
	go func() {
		defer wg.Done()
		newElector("b").Run(ctxB, func(ctx context.Context) { bLeads.Store(time.Now().UnixNano()); <-ctx.Done() })
	}()
	time.Sleep(300 * time.Millisecond)
	stoppedAt := time.Now()
	stopA()
	deadline := time.Now().Add(6 * time.Second)
	for bLeads.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	took := time.Duration(bLeads.Load() - stoppedAt.UnixNano())
	stopB()
	wg.Wait()
	if bLeads.Load() == 0 || took > time.Second {
		t.Fatalf("standby led %v after the leader stopped; want within 1s (lease 5s)", took)
	}
}

func TestDefaultLeaseRidesOutEtcdStall(t *testing.T) {
	e := &Elector{}
	e.LeaseDuration = DefaultLeaseDuration
	if e.stepDown() < 15*time.Second {
		t.Fatalf("leader steps down after %v without a renew; an etcd stall of 10-15 s must not end the term", e.stepDown())
	}
}

// A lead() that ignores its context (a job stuck in a call with no deadline)
// must not wedge the elector: shutdown still returns, the replica reports it
// is not leading, and no second term starts while the stuck one lives.
func TestStuckTermDoesNotWedgeElector(t *testing.T) {
	api := &fakeLeaseAPI{}
	srv := httptest.NewServer(api)
	defer srv.Close()
	e := &Elector{APIServer: srv.URL, Namespace: "ns", Name: "l", Identity: "a", Client: srv.Client(),
		LeaseDuration: 3 * time.Second, RenewEvery: 50 * time.Millisecond, StopGrace: 200 * time.Millisecond}
	block := make(chan struct{})
	defer close(block)
	var started atomic.Int64
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.Run(ctx, func(ctx context.Context) { started.Add(1); <-block })
	}()
	for i := 0; started.Load() == 0 && i < 100; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if started.Load() == 0 {
		t.Fatal("never led")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after shutdown: it waits forever for a lead() that ignores ctx")
	}
	if e.leading.Load() {
		t.Fatal("still reports leading after the term was given up")
	}
}

// A stuck term at shutdown: the lease is not handed back, so no standby
// starts polling while the stuck job may still run.
func TestStuckTermKeepsLeaseOnShutdown(t *testing.T) {
	api := &fakeLeaseAPI{}
	srv := httptest.NewServer(api)
	defer srv.Close()
	e := &Elector{APIServer: srv.URL, Namespace: "ns", Name: "l", Identity: "a", Client: srv.Client(),
		LeaseDuration: 3 * time.Second, RenewEvery: 50 * time.Millisecond, StopGrace: 100 * time.Millisecond}
	block := make(chan struct{})
	defer close(block)
	var started atomic.Int64
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.Run(ctx, func(ctx context.Context) { started.Add(1); <-block })
	}()
	for i := 0; started.Load() == 0 && i < 100; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	api.mu.Lock()
	defer api.mu.Unlock()
	if api.l == nil || api.l.Spec.HolderIdentity != "a" {
		t.Fatalf("lease handed back while a stuck job may still poll: %+v", api.l)
	}
}
