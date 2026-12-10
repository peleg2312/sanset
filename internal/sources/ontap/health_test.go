package ontap

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// TestClusterHealth: a cluster Harvest stopped exporting (labels only in
// the 6 h window), a cluster with LUN labels but no LUN performance, and a
// cluster missing from the read altogether are each said, per cluster;
// before, all three read as healthy and their LUNs as current (and idle).
func TestClusterHealth(t *testing.T) {
	lun := func(c, sh string) metrics.Series {
		return ser(1, "cluster", c, "svm", "s", "volume", "v", "lun", "l1", "serial_hex", sh)
	}
	ok, late, noperf := lun("ok", "38304b733030313530303030"), lun("late", "38304b733030313530303031"), lun("noperf", "")
	vm := &fakeVM{
		answers: map[string][]metrics.Series{
			"lun_labels":    {ok, late, noperf},
			"lun_total_ops": {ser(12, "cluster", "ok"), ser(3, "cluster", "late")},
		},
		recent: map[string][]metrics.Series{"lun_labels": {ok, noperf}},
	}
	now := time.Unix(1_800_000_000, 0)
	inv, err := FromHarvest(context.Background(), vm, now)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(inv.Read.Late, ",") != "late" || strings.Join(inv.Read.NoPerf, ",") != "noperf" {
		t.Fatalf("late %v noperf %v", inv.Read.Late, inv.Read.NoPerf)
	}
	lines := strings.Join(inv.Read.Lines(), "\n")
	for _, want := range []string{"cluster late for over 2 hours", "cluster noperf's LUN list but no LUN performance"} {
		if !strings.Contains(lines, want) {
			t.Errorf("lines lack %q:\n%s", want, lines)
		}
	}
	prev := &Inventory{Collected: now.Add(-3 * time.Hour), LUNs: []LUN{{Cluster: "gone", SVM: "s", Volume: "v", Name: "x"}},
		Volumes: []Volume{{Cluster: "gone", SVM: "s", Name: "v"}}}
	st := inv.Status(prev, now)
	got := map[string]ClusterStatus{}
	for _, s := range st {
		got[s.Cluster] = s
	}
	tests := []struct {
		cluster string
		down    bool
		note    string
	}{
		{"ok", false, ""},
		{"late", true, "for over 2 hours"},
		{"noperf", false, "no LUN performance"},
		{"gone", true, "Harvest reports nothing for NetApp cluster gone"},
	}
	for _, tc := range tests {
		s, found := got[tc.cluster]
		if !found || s.Down != tc.down || (tc.note == "") != (s.Note == "") || !strings.Contains(s.Note, tc.note) {
			t.Errorf("%s: %+v", tc.cluster, s)
		}
	}
	if !strings.Contains(got["noperf"].Note, "1 LUNs without a serial") || got["gone"].Objects != 2 {
		t.Errorf("noperf %+v gone %+v", got["noperf"], got["gone"])
	}
}

// TestClusterHealthPerfReadFails: a failed perf read is said once and
// judges no cluster.
func TestClusterHealthPerfReadFails(t *testing.T) {
	vm := &failVM{fakeVM: fakeVM{answers: map[string][]metrics.Series{"lun_labels": {ser(1, "cluster", "c1", "lun", "a", "volume", "v")}}},
		fail: []string{"lun_total_ops"}}
	inv, err := FromHarvest(context.Background(), vm, time.Unix(1_800_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Read.NoPerf) != 0 || inv.Read.PerfErr == "" {
		t.Fatalf("%+v", inv.Read)
	}
}

// Harvest before 25.11 has no lun_total_ops but sends lun_read_ops: the
// perf check counts both, so such a cluster is not "no LUN performance".
func TestPerfQueryAcceptsReadOps(t *testing.T) {
	for _, m := range []string{"lun_total_ops", "lun_read_ops"} {
		if !strings.Contains(qPerfByCluster, "last_over_time("+m+"[15m])") {
			t.Errorf("qPerfByCluster lacks %s: %s", m, qPerfByCluster)
		}
	}
}

// ZapiPerf-only Harvest (and older RestPerf): any one LUN perf name counts as
// performance, so no "no LUN performance" line; with none the line names the
// collector the metadata says runs (else "ZapiPerf or RestPerf").
func TestPerfNameVariantsAndCollectorName(t *testing.T) {
	for _, m := range perfMetrics {
		if !strings.Contains(qPerfByCluster, "last_over_time("+m+"[15m])") {
			t.Errorf("qPerfByCluster lacks %s", m)
		}
	}
	lun := ser(1, "cluster", "z1", "vserver", "s", "volume", "v", "lun", "l1", "serial_hex", "38304b733030313530303030")
	tests := []struct {
		name    string
		perf    []metrics.Series
		md      []metrics.Series
		noPerf  bool
		wantSay string
	}{
		{"zapiperf read and write ops only", []metrics.Series{ser(5, "cluster", "z1")}, nil, false, ""},
		{"nothing, zapiperf poller", nil, []metrics.Series{ser(3, "collector", "ZapiPerf", "poller", "z1", "datacenter", "dc")}, true, "its ZapiPerf Lun object"},
		{"nothing, restperf datacenter", nil, []metrics.Series{ser(3, "collector", "RestPerf", "poller", "p", "datacenter", "z1")}, true, "its RestPerf Lun object"},
		{"nothing, no metadata", nil, nil, true, "its ZapiPerf, RestPerf or KeyPerf Lun object"},
		{"nothing, mixed collectors, none for z1", nil, []metrics.Series{ser(1, "collector", "ZapiPerf", "poller", "a"), ser(1, "collector", "RestPerf", "poller", "b")}, true, "its ZapiPerf, RestPerf or KeyPerf Lun object"},
	}
	for _, tc := range tests {
		vm := &fakeVM{answers: map[string][]metrics.Series{"lun_labels": {lun}, "lun_read_ops": tc.perf, "metadata_collector_instances{collector=~\".*Perf\"}": tc.md}}
		inv, err := FromHarvest(context.Background(), vm, time.Unix(1_800_000_000, 0))
		if err != nil {
			t.Fatal(err)
		}
		if got := len(inv.Read.NoPerf) > 0; got != tc.noPerf {
			t.Errorf("%s: NoPerf %v", tc.name, inv.Read.NoPerf)
		}
		if lines := strings.Join(inv.Read.Lines(), "\n"); !strings.Contains(lines, tc.wantSay) {
			t.Errorf("%s: lines %q lack %q", tc.name, lines, tc.wantSay)
		}
	}
}

// Gilad's pollers (2026-12-10): collectors Rest, RestPerf, KeyPerf, Zapi. Harvest
// gives Lun to RestPerf (the first perf collector), so the note names RestPerf,
// not KeyPerf, even though both run on the poller.
func TestPerfCollectorOwnsLun(t *testing.T) {
	md := []metrics.Series{
		{Labels: map[string]string{"collector": "RestPerf", "poller": "c1", "object": "Lun"}},
		{Labels: map[string]string{"collector": "RestPerf", "poller": "c1", "object": "Volume"}},
		{Labels: map[string]string{"collector": "KeyPerf", "poller": "c1", "object": "Qtree"}},
	}
	if got := perfCollectorsFor("c1", md); got != "RestPerf" {
		t.Errorf("got %q, want RestPerf", got)
	}
	md = md[1:] // Lun not polled at all: both run, cannot tell
	if got := perfCollectorsFor("c1", md); got != "" {
		t.Errorf("got %q, want \"\"", got)
	}
}
