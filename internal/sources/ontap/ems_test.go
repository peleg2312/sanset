package ontap

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

func emsSer(pts [][2]float64, kv ...string) metrics.Series {
	s := ser(0, kv...)
	s.Points = pts
	return s
}

func TestCategory(t *testing.T) {
	for _, c := range []struct{ name, want string }{
		{"LUN.offline", "lun"},
		{"wafl.vol.full", "space"},
		{"wafl.vol.offline", "volume"},
		{"monitor.volume.nearlyFull", "space"},
		{"wafl.aggr.full", "aggregate"},
		{"raid.disk.missing", "disk"},
		{"disk.outOfService", "disk"},
		{"fcp.link.down", "port"},
		{"scsitarget.fct.port.full", "port"},
		{"vifmgr.lifdown.noports", "port"},
		{"arw.volume.state", "ransomware"},
		{"callhome.arw.activity.seen", "ransomware"},
		{"sms.status.out.of.sync", "replication"},
		{"snapmirror.src.pend.lst", "replication"},
		{"nvmf.graceperiod.active", "nvme"},
		{"Nblade.vscanVirusDetected", ""},
		{"callhome.battery.low", ""},
		{"sk.panic", ""},
	} {
		if got := Category(c.name); got != c.want {
			t.Errorf("Category(%q) = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestEventsFromSeries(t *testing.T) {
	from := time.Unix(1_700_000_000, 0).UTC()
	to := from.Add(2 * time.Hour)
	step := 5 * time.Minute
	at := func(m int) float64 { return float64(from.Add(time.Duration(m) * time.Minute).Unix()) }
	ss := []metrics.Series{
		// LUN offline for 15 minutes, cleared by LUN.online (0).
		emsSer([][2]float64{{at(30), 1}, {at(35), 1}, {at(40), 1}, {at(45), 0}, {at(50), 0}},
			"message", "LUN.offline", "cluster", "ntap-11", "node", "ntap-11-01", "svm", "svm_san1", "lun_path", "/vol/vol_esx_01/lun_db01", "severity", "Error"),
		// Volume full, still active at the end.
		emsSer([][2]float64{{at(100), 1}, {at(105), 1}, {at(115), 1}, {at(120), 1}},
			"message", "wafl.vol.full", "cluster", "ntap-11", "node", "ntap-11-02", "volume", "vol_esx_02", "severity", "alert"),
		// Raised before the window, two occurrences (a hole in between).
		emsSer([][2]float64{{at(0), 1}, {at(5), 1}, {at(60), 1}},
			"message", "fcp.link.down", "cluster", "ntap-12", "node", "ntap-12-01", "port", "0e"),
		// Not a storage event.
		emsSer([][2]float64{{at(10), 1}}, "message", "Nblade.vscanVirusDetected", "cluster", "ntap-11"),
		// No cluster: dropped.
		emsSer([][2]float64{{at(10), 1}}, "message", "LUN.offline"),
	}
	es := EventsFromSeries(ss, from, to, step)
	if len(es) != 4 {
		t.Fatalf("got %d events: %+v", len(es), es)
	}
	// newest first
	full := es[0]
	if full.Name != "wafl.vol.full" || full.Category != "space" || !full.Active || !full.Cleared.IsZero() {
		t.Errorf("full: %+v", full)
	}
	if es[1].Name != "fcp.link.down" || es[1].Before || es[1].Active {
		t.Errorf("second fcp: %+v", es[1])
	}
	lun := es[2]
	if lun.Name != "LUN.offline" || lun.Volume != "vol_esx_01" || lun.Severity != "error" || lun.Cleared.Sub(lun.At) != 15*time.Minute || lun.Active {
		t.Errorf("lun: %+v", lun)
	}
	if !strings.Contains(lun.Text(), "cleared after 15 min") {
		t.Errorf("text: %s", lun.Text())
	}
	if !es[3].Before || es[3].Port != "0e" {
		t.Errorf("first fcp: %+v", es[3])
	}
}

func TestResolveAndMerge(t *testing.T) {
	inv := &Inventory{LUNs: []LUN{
		{Cluster: "ntap-11", SVM: "svm_san1", Volume: "vol_esx_01", Name: "lun_db01", SerialHex: "38304b733030313530303030"},
		{Cluster: "ntap-11", SVM: "svm_san1", Volume: "vol_esx_01", Name: "lun_db02", SerialHex: "38304b733030313530303031"},
		{Cluster: "ntap-12", SVM: "svm_san1", Volume: "vol_esx_01", Name: "lun_db01", SerialHex: "38304b733030313530303032"},
	}}
	t0 := time.Unix(1_700_000_000, 0).UTC()
	es := []Event{
		{Name: "LUN.offline", Category: "lun", Cluster: "ntap-11", Volume: "vol_esx_01", LUN: "/vol/vol_esx_01/lun_db01", At: t0},
		{Name: "wafl.vol.full", Category: "space", Cluster: "ntap-11", Volume: "vol_esx_01", At: t0},
	}
	Resolve(es, inv)
	if len(es[0].NAAs) != 1 || es[0].NAAs[0] != "naa.600a098038304b733030313530303030" {
		t.Errorf("lun naas: %v", es[0].NAAs)
	}
	if len(es[1].NAAs) != 2 {
		t.Errorf("volume naas (same cluster only): %v", es[1].NAAs)
	}
	// Merge: the later read sees the LUN event cleared, from a window that
	// starts after it was raised (Before).
	later := es[0]
	later.At, later.Before, later.Cleared = t0.Add(time.Hour), true, t0.Add(90*time.Minute)
	m := MergeEvents(es, []Event{later}, t0.Add(2*time.Hour))
	if len(m) != 2 {
		t.Fatalf("merged: %+v", m)
	}
	for _, e := range m {
		if e.Name == "LUN.offline" && (!e.At.Equal(t0) || e.Cleared.IsZero()) {
			t.Errorf("merged lun: %+v", e)
		}
	}
	// Old events go.
	if m := MergeEvents(es, nil, t0.Add(EMSKeep+time.Hour)); len(m) != 0 {
		t.Errorf("kept old: %+v", m)
	}
	if !(EventFilter{NAA: "naa.600a098038304b733030313530303031"}).Match(es[1]) || (EventFilter{NAA: "naa.600a098038304b733030313530303031"}).Match(es[0]) {
		t.Error("filter by NAA")
	}
	if !(EventFilter{Severity: "error"}).Match(Event{Severity: "alert"}) || (EventFilter{Severity: "error"}).Match(Event{Severity: "notice"}) {
		t.Error("filter by severity")
	}
}

func TestReadEventsQuery(t *testing.T) {
	vm := &fakeVM{}
	now := time.Now()
	if _, err := ReadEvents(context.Background(), vm, now.Add(-30*24*time.Hour), now); err != nil {
		t.Fatal(err)
	}
	if len(vm.asked) != 1 || !strings.Contains(vm.asked[0], "max_over_time(ems_events{") || !strings.Contains(vm.asked[0], "[900s])") {
		t.Errorf("query: %v", vm.asked)
	}
	if !metrics.IsHarvestQuery(vm.asked[0]) {
		t.Error("ems_events must route to Harvest's database")
	}
}

// Two Harvest pollers for one cluster export each EMS event twice (another
// datacenter label): one event, not two; active if either copy is
// (sansim -fault ontap-two-pollers).
func TestEventsTwoPollers(t *testing.T) {
	from := time.Unix(1_800_000_000, 0).UTC()
	to := from.Add(time.Hour)
	step := 5 * time.Minute
	at := func(min int) float64 { return float64(from.Add(time.Duration(min) * time.Minute).Unix()) }
	kv := func(dc string) []string {
		return []string{"cluster", "c1", "message", "LUN.offline", "severity", "error", "volume", "v1", "lun", "/vol/v1/l1", "datacenter", dc}
	}
	ss := []metrics.Series{
		emsSer([][2]float64{{at(10), 1}, {at(15), 1}, {at(20), 0}}, kv("dc1")...), // cleared
		emsSer(nil, kv("dc2")...), // the copy that has not seen the clear: still active
	}
	for m := 10; m <= 60; m += 5 {
		ss[1].Points = append(ss[1].Points, [2]float64{at(m), 1})
	}
	got := EventsFromSeries(ss, from, to, step)
	if len(got) != 1 {
		t.Fatalf("%d events: %+v", len(got), got)
	}
	if !got[0].Active || !got[0].Cleared.IsZero() {
		t.Errorf("%+v", got[0])
	}
	// Two identical copies: one event, cleared.
	ss[1] = emsSer([][2]float64{{at(10), 1}, {at(15), 1}, {at(20), 0}}, kv("dc2")...)
	if got := EventsFromSeries(ss, from, to, step); len(got) != 1 || got[0].Active || got[0].Cleared.IsZero() {
		t.Errorf("%+v", got)
	}
}
