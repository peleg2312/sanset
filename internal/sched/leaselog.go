package sched

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"time"
)

// Why a lease changed hands, as this replica saw it (Settings health strip,
// sanset_leader_transitions_total{reason}).
const (
	ReasonAcquired  = "acquired"            // this replica took the lease
	ReasonNewHolder = "new holder"          // another replica took it (seen by a standby)
	ReasonLeaseLost = "lease lost"          // someone else holds it now (409 or their valid lease)
	ReasonStepDown  = "step-down"           // renew too old after failed calls (403, 429, network)
	ReasonEtcdStall = "etcd stall"          // renew too old after timeouts or 5xx from the API server
	ReasonShutdown  = "release on shutdown" // pod stopping: lease handed back
)

// LeaseHistoryMax is how many transitions an Elector keeps in memory.
const LeaseHistoryMax = 10

// Transition is one change of leadership seen by this replica.
type Transition struct {
	At     time.Time `json:"at"`
	From   string    `json:"from,omitempty"` // holder before ("" none known)
	To     string    `json:"to,omitempty"`   // holder after ("" none)
	Reason string    `json:"reason"`
	Detail string    `json:"detail,omitempty"` // the last lease call error, if any
}

// LeaseStatus is what one replica knows about one Lease now.
type LeaseStatus struct {
	Lease       string       `json:"lease"`
	Identity    string       `json:"identity"` // this replica
	Holder      string       `json:"holder"`   // "" none known
	Since       time.Time    `json:"since,omitzero"`
	Leading     bool         `json:"leading"`
	Transitions []Transition `json:"transitions"` // newest first
}

// leaseLog keeps the holder seen last and the last LeaseHistoryMax transitions.
type leaseLog struct {
	mu     sync.Mutex
	holder string
	since  time.Time
	ring   []Transition // oldest first
	on     func(Transition)
}

// record notes a holder change. Nothing is recorded when the holder is the
// same and the reason is not a shutdown or a step-down (those end a term of
// ours even when no one else holds the lease yet).
func (l *leaseLog) record(at time.Time, to, reason string, err error) {
	l.mu.Lock()
	if to == l.holder && reason != ReasonShutdown && reason != ReasonStepDown && reason != ReasonEtcdStall && reason != ReasonLeaseLost {
		l.mu.Unlock()
		return
	}
	t := Transition{At: at, From: l.holder, To: to, Reason: reason}
	if err != nil {
		t.Detail = err.Error()
		if len(t.Detail) > 200 {
			t.Detail = t.Detail[:200]
		}
	}
	l.holder, l.since = to, at
	l.ring = append(l.ring, t)
	if len(l.ring) > LeaseHistoryMax {
		l.ring = append(l.ring[:0:0], l.ring[len(l.ring)-LeaseHistoryMax:]...)
	}
	on := l.on
	l.mu.Unlock()
	if on != nil {
		on(t)
	}
}

func (l *leaseLog) status() (holder string, since time.Time, ts []Transition) {
	l.mu.Lock()
	defer l.mu.Unlock()
	ts = make([]Transition, 0, len(l.ring))
	for i := len(l.ring) - 1; i >= 0; i-- {
		ts = append(ts, l.ring[i])
	}
	return l.holder, l.since, ts
}

// stallReason tells an etcd or API server stall (timeouts, 5xx) from other
// failed renews, for the step-down reason.
func stallReason(err error) string {
	if err == nil {
		return ReasonStepDown
	}
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return ReasonEtcdStall
	}
	s := err.Error()
	for _, k := range []string{"etcdserver", "HTTP 500", "HTTP 503", "HTTP 504", "Timeout", "timed out"} {
		if strings.Contains(s, k) {
			return ReasonEtcdStall
		}
	}
	return ReasonStepDown
}

// Status is what this replica knows about the Lease: holder, since when
// (by this replica's clock) and the last transitions it saw, newest first.
func (e *Elector) Status() LeaseStatus {
	h, since, ts := e.log.status()
	if cur := e.Holder(); cur != "" {
		h = cur
	}
	return LeaseStatus{Lease: e.Name, Identity: e.Identity, Holder: h, Since: since, Leading: e.leading.Load(), Transitions: ts}
}

// OnTransition sets a function called after each recorded transition (the
// collector counts them in sanset_leader_transitions_total). Set before Run.
func (e *Elector) OnTransition(f func(Transition)) {
	e.log.mu.Lock()
	e.log.on = f
	e.log.mu.Unlock()
}
