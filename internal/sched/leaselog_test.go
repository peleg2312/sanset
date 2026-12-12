package sched

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestLeaseLogRecord(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	type step struct {
		to, reason string
	}
	cases := []struct {
		name    string
		steps   []step
		want    []string // newest first: from>to:reason
		holder  string
		counted int
	}{
		{"acquire", []step{{"a", ReasonAcquired}}, []string{">a:acquired"}, "a", 1},
		{"same holder seen again is not a transition", []step{{"b", ReasonNewHolder}, {"b", ReasonNewHolder}}, []string{">b:new holder"}, "b", 1},
		{"stall then reacquire", []step{{"a", ReasonAcquired}, {"", ReasonEtcdStall}, {"a", ReasonAcquired}},
			[]string{">a:acquired", "a>:etcd stall", ">a:acquired"}, "a", 3},
		{"shutdown", []step{{"a", ReasonAcquired}, {"", ReasonShutdown}}, []string{"a>:release on shutdown", ">a:acquired"}, "", 2},
		{"lost to b", []step{{"a", ReasonAcquired}, {"b", ReasonLeaseLost}}, []string{"a>b:lease lost", ">a:acquired"}, "b", 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var l leaseLog
			n := 0
			l.on = func(Transition) { n++ }
			for i, s := range c.steps {
				l.record(t0.Add(time.Duration(i)*time.Second), s.to, s.reason, nil)
			}
			h, _, ts := l.status()
			var got []string
			for _, tr := range ts {
				got = append(got, tr.From+">"+tr.To+":"+tr.Reason)
			}
			if fmt.Sprint(got) != fmt.Sprint(c.want) || h != c.holder || n != c.counted {
				t.Fatalf("got %v holder %q counted %d; want %v %q %d", got, h, n, c.want, c.holder, c.counted)
			}
		})
	}
}

func TestLeaseLogKeepsLastTen(t *testing.T) {
	var l leaseLog
	t0 := time.Now()
	for i := range 25 {
		l.record(t0.Add(time.Duration(i)*time.Second), fmt.Sprint("pod-", i), ReasonNewHolder, nil)
	}
	_, since, ts := l.status()
	if len(ts) != LeaseHistoryMax || ts[0].To != "pod-24" || ts[9].To != "pod-15" || !since.Equal(t0.Add(24*time.Second)) {
		t.Fatalf("kept %d, newest %q, oldest %q", len(ts), ts[0].To, ts[len(ts)-1].To)
	}
}

func TestStallReason(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{nil, ReasonStepDown},
		{context.DeadlineExceeded, ReasonEtcdStall},
		{statusError("update lease", 500, []byte(`{"message":"etcdserver: request timed out"}`)), ReasonEtcdStall},
		{statusError("update lease", 503, nil), ReasonEtcdStall},
		{statusError("update lease", 403, []byte(`{"reason":"Forbidden","message":"cannot update"}`)), ReasonStepDown},
		{errors.New("connection refused"), ReasonStepDown},
	}
	for _, c := range cases {
		if got := stallReason(c.err); got != c.want {
			t.Errorf("stallReason(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}

// A leader that shuts down records the release; the standby records the new holder.
func TestElectorTransitionHistory(t *testing.T) {
	srv := httptest.NewServer(&fakeLeaseAPI{})
	defer srv.Close()
	mk := func(id string) *Elector {
		return &Elector{APIServer: srv.URL, Namespace: "ns", Name: "sanset-collector", Identity: id,
			Client: srv.Client(), LeaseDuration: 5 * time.Second, RenewEvery: 50 * time.Millisecond}
	}
	a, b := mk("a"), mk("b")
	var mu sync.Mutex
	var counted []string
	b.OnTransition(func(tr Transition) { mu.Lock(); counted = append(counted, tr.Reason); mu.Unlock() })
	ctxA, stopA := context.WithCancel(context.Background())
	ctxB, stopB := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); a.Run(ctxA, func(ctx context.Context) { <-ctx.Done() }) }()
	time.Sleep(150 * time.Millisecond)
	go func() { defer wg.Done(); b.Run(ctxB, func(ctx context.Context) { <-ctx.Done() }) }()
	time.Sleep(200 * time.Millisecond)
	if st := b.Status(); st.Holder != "a" || st.Leading {
		t.Fatalf("standby sees %+v", st)
	}
	stopA()
	deadline := time.Now().Add(3 * time.Second)
	for !b.Status().Leading && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	stopB()
	wg.Wait()
	as := a.Status()
	if len(as.Transitions) != 2 || as.Transitions[0].Reason != ReasonShutdown || as.Transitions[1].Reason != ReasonAcquired {
		t.Fatalf("leader history %+v", as.Transitions)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{ReasonNewHolder, ReasonAcquired, ReasonShutdown}
	if fmt.Sprint(counted) != fmt.Sprint(want) {
		t.Fatalf("standby transitions %v, want %v", counted, want)
	}
}
