package ontap

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// harvestAndDirect answers Harvest queries from h and direct-only ones from d.
type harvestAndDirect struct{ h, d map[string][]metrics.Series }

func pick(m map[string][]metrics.Series, q string) []metrics.Series {
	for k, v := range m {
		if strings.Contains(q, k) {
			return v
		}
	}
	return nil
}
func (f harvestAndDirect) QueryRange(_ context.Context, q string, _, _ time.Time, _ time.Duration) ([]metrics.Series, error) {
	return pick(f.h, q), nil
}
func (f harvestAndDirect) QueryNetAppDirect(_ context.Context, q string, _, _ time.Time, _ time.Duration) ([]metrics.Series, error) {
	return pick(f.d, q), nil
}

func lbl(kv ...string) metrics.Series {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return metrics.Series{Labels: m, Points: [][2]float64{{0, 1}}}
}

// TestCrossFillTakesOnlyWhatHarvestLacks: Harvest's LUNs keep their own
// serial; a LUN Harvest has without one takes the direct reader's; LUN maps
// and LIFs come from the direct reader only for a cluster Harvest has none for.
func TestCrossFillTakesOnlyWhatHarvestLacks(t *testing.T) {
	f := harvestAndDirect{
		h: map[string][]metrics.Series{
			"lun_labels": {
				lbl("cluster", "c1", "svm", "s", "volume", "v", "lun", "a", "serial_hex", "11112222333344445555aaaa"),
				lbl("cluster", "c1", "svm", "s", "volume", "v", "lun", "b"),
				lbl("cluster", "c2", "svm", "s", "volume", "v", "lun", "c"),
			},
			"lun_map_labels": {lbl("cluster", "c1", "svm", "s", "volume", "v", "lun", "a", "reporting_nodes", "n1")},
			"fc_lif_labels":  {lbl("cluster", "c1", "svm", "s", "lif", "l1", "wwpn", "20:00:00:00:00:00:00:01")},
		},
		d: map[string][]metrics.Series{
			"lun_labels": {
				lbl("cluster", "c1", "svm", "s", "volume", "v", "lun", "a", "serial_hex", "ffffffffffffffffffffffff"),
				lbl("cluster", "c1", "svm", "s", "volume", "v", "lun", "b", "serial_hex", "bbbbbbbbbbbbbbbbbbbbbbbb"),
				lbl("cluster", "c2", "svm", "s", "volume", "v", "lun", "c", "serial_hex", "cccccccccccccccccccccccc"),
			},
			"lun_map_labels": {
				lbl("cluster", "c1", "svm", "s", "volume", "v", "lun", "b", "reporting_nodes", "n9"),
				lbl("cluster", "c2", "svm", "s", "volume", "v", "lun", "c", "reporting_nodes", "n2"),
			},
			"fc_lif_labels": {
				lbl("cluster", "c1", "svm", "s", "lif", "l9", "wwpn", "20:00:00:00:00:00:00:09"),
				lbl("cluster", "c2", "svm", "s", "lif", "l2", "wwpn", "20:00:00:00:00:00:00:02"),
			},
		},
	}
	inv, err := FromHarvest(context.Background(), f, time.Unix(1_800_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	ser := map[string]string{}
	for _, l := range inv.LUNs {
		ser[l.Name] = l.SerialHex
	}
	if ser["a"] != "11112222333344445555aaaa" || ser["b"] != "bbbbbbbbbbbbbbbbbbbbbbbb" || ser["c"] != "cccccccccccccccccccccccc" {
		t.Errorf("serials %v: Harvest's kept, the missing ones filled", ser)
	}
	if inv.Read.NoSerial != 0 {
		t.Errorf("NoSerial %d after the fill", inv.Read.NoSerial)
	}
	maps := map[string]bool{}
	for _, m := range inv.LunMaps {
		maps[m.Cluster+"/"+m.LUN] = true
	}
	if !maps["c1/a"] || maps["c1/b"] || !maps["c2/c"] {
		t.Errorf("maps %v: c1 Harvest's only, c2 from the direct reader", maps)
	}
	lifs := map[string]bool{}
	for _, l := range inv.LIFs {
		lifs[l.Cluster+"/"+l.Name] = true
	}
	if !lifs["c1/l1"] || lifs["c1/l9"] || !lifs["c2/l2"] {
		t.Errorf("lifs %v: c1 Harvest's only, c2 from the direct reader", lifs)
	}
}
