package collector

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/ontap"
)

type harvestVM struct{ luns []metrics.Series }

func (h *harvestVM) QueryRange(_ context.Context, q string, _, _ time.Time, _ time.Duration) ([]metrics.Series, error) {
	if strings.Contains(q, "lun_labels") {
		return h.luns, nil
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
