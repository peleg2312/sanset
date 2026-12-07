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
