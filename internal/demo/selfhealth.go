package demo

// The demo collector's answer on /status/self (Settings > System, own
// health strip): two replicas, a lease held for a while, and a short history
// with a rolling upgrade and an etcd stall. The volumes are not known in the
// browser (no statfs), so the strip says so.

import (
	"time"

	"github.com/peleg2312/sanset/internal/sched"
)

type demoSelf struct {
	Pod      string              `json:"pod"`
	Election bool                `json:"election"`
	Leases   []sched.LeaseStatus `json:"leases"`
	Volumes  []any               `json:"volumes"`
}

func selfStatus(now float64) demoSelf {
	t := time.Unix(int64(now), 0).UTC()
	a, b := "sanset-collector-7d9f6c5b8-k2xqp", "sanset-collector-7d9f6c5b8-wm4tz"
	// The leader's own view, newest first: it came up as a standby during a
	// rolling upgrade, took over when the old pod released, and rode out an
	// etcd stall this morning.
	since := t.Add(-3*time.Hour + 8*time.Second)
	ts := []sched.Transition{
		{At: since, From: "", To: a, Reason: sched.ReasonAcquired},
		{At: t.Add(-3 * time.Hour), From: a, To: "", Reason: sched.ReasonEtcdStall, Detail: "update lease: HTTP 500: etcdserver: request timed out"},
		{At: t.Add(-26 * time.Hour), From: b, To: a, Reason: sched.ReasonAcquired},
		{At: t.Add(-26*time.Hour - 2*time.Minute), From: "", To: b, Reason: sched.ReasonNewHolder},
	}
	return demoSelf{Pod: a, Election: true, Volumes: []any{}, Leases: []sched.LeaseStatus{{
		Lease: "sanset-collector", Identity: a, Holder: a, Since: since, Leading: true, Transitions: ts,
	}}}
}
