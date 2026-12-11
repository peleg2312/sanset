package api

import (
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// An array is judged by its own newest sample (review F5): one that streams
// its numbers, pushed within the limit, is not stale because its Unisphere
// is late; one read from that Unisphere (poll, or a stream past the limit) is.
func TestStaleSetStreamsPerArray(t *testing.T) {
	now := time.Date(2026, 12, 11, 17, 30, 0, 0, time.Local)
	ts := func(ago time.Duration) *int64 { v := now.Add(-ago).Unix(); return &v }
	lag := 240.0
	src := &sourcesResp{Sources: []SourceStatus{
		{Name: "unis04", Type: "unisphere", Interval: "5m", LastSuccess: ts(21 * time.Minute), LagSeconds: &lag},
		{Name: "unis05", Type: "unisphere", Interval: "5m", LastSuccess: ts(21 * time.Minute), LagSeconds: &lag},
	}}
	objs := &topology.SourceObjects{Arrays: map[string]string{
		"000197900523": "unis04", "000197900708": "unis04", "000197900893": "unis04", "000197901078": "unis04",
		"000197900900": "unis05",
	}}
	f := buildFreshness(src, objs, func(string) time.Duration { return 5 * time.Minute }, now)
	f.setStreams(map[string]float64{
		"unis04/000197900523": 40,      // streams: fresh
		"unis04/000197900893": 74,      // streams: fresh
		"unis04/000197901078": 20 * 60, // stream past the 10-min limit: as old as Unisphere's
		"unis05/000197900900": 30,      // every array of unis05 streams
		"unis09/000197900708": 10,      // another instance's row: not this array's source
	})
	by := map[string]SourceAge{}
	for _, a := range f.Sources {
		by[a.Name] = a
	}
	u4 := by["unis04"]
	if !u4.Stale || strings.Join(u4.Covers, ",") != "000197900708,000197901078" {
		t.Fatalf("unis04 stale %v covers %v", u4.Stale, u4.Covers)
	}
	if strings.Contains(u4.Note, "523") || strings.Contains(u4.Note, "893") || !strings.Contains(u4.Note, "PowerMax 000197900708, 000197901078 numbers are 25 min old") {
		t.Errorf("unis04 note: %q", u4.Note)
	}
	if f.Streams["000197900523"] != 40 || f.Streams["000197900893"] != 74 || len(f.Streams) != 3 {
		t.Errorf("streams: %v", f.Streams)
	}
	// unis05: still stale for its inventory and capacity, no array named.
	u5 := by["unis05"]
	if !u5.Stale || len(u5.Covers) != 0 || !strings.Contains(u5.Note, "inventory and capacity") {
		t.Errorf("unis05: %+v", u5)
	}
	// The inventory hold (past 3 h) still names every array of a late Unisphere: a stream carries no inventory.
	for i := range f.Sources {
		old := 4 * 3600.0
		f.Sources[i].AgeSeconds = &old
	}
	inv := f.inventoryAge()
	if _, ok := inv.object["000197900523"]; !ok {
		t.Errorf("inventory hold lost a streaming array: %v", inv.object)
	}
}

// A VM on a stale array: its PowerMax steps carry the age; on a streaming
// array, or with every source fresh, nothing changes (review F27).
func TestDiagStaleMarksArraySteps(t *testing.T) {
	age := 25 * 60.0
	last := int64(1)
	f := &freshnessResp{
		Sources: []SourceAge{{Type: "unisphere", Name: "unis04", Label: "Unisphere", Stale: true, AgeSeconds: &age, LastSuccess: &last}},
		Arrays:  map[string]string{"000197900523": "unis04", "000197900708": "unis04"},
		Streams: map[string]float64{"000197900708": 40},
	}
	d := &Diagnosis{systems: []string{"000197900523"}, Hops: []DiagHop{
		{Key: "vm", Status: "ok"}, {Key: "group", Status: "ok"}, {Key: "pool", Status: "ok"}, {Key: "pmax-rdf", Status: "ok"},
	}}
	got := f.diagStale(d)
	if got == d || len(got.Stale) != 1 || !strings.Contains(got.Stale[0], "PowerMax 000197900523, numbers 25 min old (Unisphere unis04") {
		t.Fatalf("stale: %v", got.Stale)
	}
	for _, h := range got.Hops {
		if (h.Key == "vm") != (h.Stale == "") {
			t.Errorf("hop %s stale %q", h.Key, h.Stale)
		}
	}
	if d.Hops[1].Stale != "" {
		t.Error("the cached diagnosis was changed")
	}
	if g := f.diagStale(&Diagnosis{systems: []string{"000197900708"}, Hops: d.Hops}); len(g.Stale) != 0 {
		t.Errorf("a streaming array is fresh: %v", g.Stale)
	}
}
