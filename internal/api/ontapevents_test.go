package api

import (
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestEmsWhy(t *testing.T) {
	l := &topology.NALUN{Cluster: "c1", SVM: "s1", Volume: "v1", LUN: "l1", Node: "n1", Aggr: "a1"}
	for _, c := range []struct {
		e    ontap.Event
		want string
	}{
		{ontap.Event{Cluster: "c1", Volume: "v1", LUN: "/vol/v1/l1"}, "this LUN"},
		{ontap.Event{Cluster: "c1", Volume: "v1", LUN: "/vol/v1/l2"}, ""},
		{ontap.Event{Cluster: "c1", Volume: "v1"}, "its volume"},
		{ontap.Event{Cluster: "c2", Volume: "v1"}, ""}, // names repeat across clusters
		{ontap.Event{Cluster: "c1", Volume: "v2"}, ""},
		{ontap.Event{Cluster: "c1", Aggr: "a1", Category: "aggregate"}, "its aggregate"},
		{ontap.Event{Cluster: "c1", Node: "n1", Port: "0e", Category: "port"}, "its node"},
		{ontap.Event{Cluster: "c1", Node: "n1", Category: "replication"}, ""},
	} {
		if got := emsWhy(c.e, l); got != c.want {
			t.Errorf("%+v: %q, want %q", c.e, got, c.want)
		}
	}
}

func TestBriefEvents(t *testing.T) {
	now := time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC)
	in := &briefIn{from: now.Add(-12 * time.Hour), to: now, ems: []ontap.Event{
		{Name: "wafl.vol.full", Category: "space", Severity: "alert", Cluster: "c1", Volume: "v1", At: now.Add(-time.Hour), Active: true, NAAs: []string{"naa.600a0980aa"}},
		{Name: "LUN.offline", Category: "lun", Severity: "error", Cluster: "c1", Volume: "v2", At: now.Add(-5 * time.Hour), Cleared: now.Add(-299 * time.Minute)},
		{Name: "sms.status.out.of.sync", Category: "replication", Severity: "notice", Cluster: "c1", At: now.Add(-2 * time.Hour)},                    // notice, not a LUN: left out
		{Name: "fcp.link.down", Category: "port", Severity: "error", Cluster: "c1", At: now.Add(-20 * time.Hour), Cleared: now.Add(-19 * time.Hour)}, // before the window
	}}
	items, n := briefEvents(in)
	if n != 2 || items[0].Level != "crit" || items[0].Link != "/luns/naa.600a0980aa" || !items[0].Open || items[1].Level != "warn" || items[1].End == nil {
		t.Fatalf("%d %+v", n, items)
	}
	b := buildBrief(in, 12, now)
	if len(b.Todo) == 0 || b.Todo[0].Link != "/luns/naa.600a0980aa" {
		t.Errorf("todo: %+v", b.Todo)
	}
}
