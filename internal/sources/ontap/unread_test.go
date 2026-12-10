package ontap

import (
	"context"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// harvest-gap: Harvest sends node_labels (and LUN performance) for a
// cluster but no LUN or volume labels, and there is no earlier inventory.
// The cluster used to be nowhere; now it is listed unread, keeps its
// first-seen time, and goes when its labels arrive.
func TestUnreadCluster(t *testing.T) {
	good := ser(1, "cluster", "ok", "svm", "s", "volume", "v", "lun", "l1", "serial_hex", "38304b733030313530303030")
	vm := &fakeVM{answers: map[string][]metrics.Series{
		"lun_labels":    {good},
		"node_labels":   {ser(1, "cluster", "ok"), ser(1, "cluster", "ntap-gap")},
		"lun_total_ops": {ser(5, "cluster", "ok"), ser(3, "cluster", "perf-only")},
	}}
	t0 := time.Unix(1_800_000_000, 0)
	inv, err := FromHarvest(context.Background(), vm, t0)
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Unread) != 2 || inv.Unread[0].Cluster != "ntap-gap" || inv.Unread[1].Cluster != "perf-only" || inv.Unread[0].State != UnreadNoInventory || inv.Unread[0].Reason == "" {
		t.Fatalf("unread %+v", inv.Unread)
	}
	// An hour later still unread: first-seen time kept.
	t1 := t0.Add(time.Hour)
	next, _ := FromHarvest(context.Background(), vm, t1)
	next = Merge(inv, next, t1)
	if len(next.Unread) != 2 || !next.Unread[0].Since.Equal(t0.UTC()) {
		t.Fatalf("since not kept: %+v", next.Unread)
	}
	// Its labels arrive: no longer unread.
	vm.answers["lun_labels"] = []metrics.Series{good, ser(1, "cluster", "ntap-gap", "svm", "s", "volume", "v", "lun", "l9", "serial_hex", "38304b733030313530303039")}
	t2 := t1.Add(time.Hour)
	last, _ := FromHarvest(context.Background(), vm, t2)
	last = Merge(next, last, t2)
	if len(last.Unread) != 1 || last.Unread[0].Cluster != "perf-only" {
		t.Fatalf("unread after labels: %+v", last.Unread)
	}
}
