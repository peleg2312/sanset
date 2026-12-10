package collector

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/ontap"
)

type harvestVM struct {
	luns []metrics.Series
	perf bool // lun_total_ops per cluster of luns
}

func (h *harvestVM) QueryRange(_ context.Context, q string, _, _ time.Time, _ time.Duration) ([]metrics.Series, error) {
	if strings.Contains(q, "lun_labels") {
		return h.luns, nil
	}
	if h.perf && strings.Contains(q, "lun_total_ops") {
		var out []metrics.Series
		for _, l := range h.luns {
			out = append(out, metrics.Series{Labels: map[string]string{"cluster": l.Labels["cluster"]}, Points: [][2]float64{{0, 1}}})
		}
		return out, nil
	}
	return nil, nil
}

// The ONTAP inventory is saved when Harvest has one, and a Harvest outage
// (empty answer) keeps the last file rather than emptying the topology.
func TestOntapJob(t *testing.T) {
	dir := t.TempDir()
	vm := &harvestVM{luns: []metrics.Series{{Labels: map[string]string{"cluster": "ntap-01", "svm": "s", "volume": "v", "lun": "l", "serial_hex": "38304b733030313530303030"}, Points: [][2]float64{{0, 1}}}}}
	job := ontapJob(vm, dir)
	if err := job(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	inv, err := ontap.Load(dir)
	if err != nil || inv == nil || len(inv.LUNs) != 1 {
		t.Fatalf("saved %+v %v", inv, err)
	}
	vm.luns = nil
	if err := job(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if inv, _ := ontap.Load(dir); inv == nil || len(inv.LUNs) != 1 {
		t.Errorf("an empty answer replaced the inventory: %+v", inv)
	}
}

type emsVM struct{ ss []metrics.Series }

func (h *emsVM) QueryRange(_ context.Context, q string, _, _ time.Time, _ time.Duration) ([]metrics.Series, error) {
	if strings.Contains(q, "ems_events") {
		return h.ss, nil
	}
	return nil, nil
}

// EMS events are saved, and a later read that no longer sees them keeps them.
func TestEmsJob(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().Truncate(time.Minute)
	at := float64(now.Add(-time.Hour).Unix())
	vm := &emsVM{ss: []metrics.Series{{Labels: map[string]string{"message": "LUN.offline", "cluster": "ntap-01", "volume": "v", "lun_path": "/vol/v/l"},
		Points: [][2]float64{{at, 1}, {at + 300, 0}}}}}
	job := emsJob(vm, dir)
	if err := job(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	f, err := ontap.LoadEvents(dir)
	if err != nil || f == nil || len(f.Events) != 1 || f.Events[0].Cleared.IsZero() {
		t.Fatalf("saved %+v %v", f, err)
	}
	vm.ss = nil
	if err := job(context.Background(), now.Add(15*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if f, _ := ontap.LoadEvents(dir); f == nil || len(f.Events) != 1 {
		t.Errorf("lost saved events: %+v", f)
	}
}

// While Harvest showed nothing the recheck re-reads (every 10 min); once it
// is back the recheck is idle and the hourly read alone runs.
func TestOntapRecheckWhileDown(t *testing.T) {
	dir := t.TempDir()
	vm := &harvestVM{}
	calls := 0
	inner := ontapJob(vm, dir)
	oj := func(ctx context.Context, now time.Time) error { calls++; return inner(ctx, now) }
	re := ontapRecheck(oj)
	_ = oj(context.Background(), time.Now()) // read at start: Harvest import not done, empty
	_ = re(context.Background(), time.Now())
	if calls != 2 {
		t.Fatalf("recheck while down: %d reads, want 2", calls)
	}
	vm.luns = []metrics.Series{{Labels: map[string]string{"cluster": "ntap-01", "svm": "s", "volume": "v", "lun": "l", "serial_hex": "38304b733030313530303030"}, Points: [][2]float64{{0, 1}}}}
	_ = re(context.Background(), time.Now()) // LUNs back, performance not yet: still rechecks
	if calls != 3 {
		t.Fatalf("recheck with LUNs back: %d reads, want 3", calls)
	}
	vm.perf = true
	_ = re(context.Background(), time.Now())
	_ = re(context.Background(), time.Now())
	if calls != 4 {
		t.Errorf("recheck after Harvest is fully back: %d reads, want 4", calls)
	}
	if inv, _ := ontap.Load(dir); inv == nil || len(inv.LUNs) != 1 {
		t.Errorf("recheck did not save: %+v", inv)
	}
}
