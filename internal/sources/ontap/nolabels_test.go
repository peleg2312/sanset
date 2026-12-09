package ontap

import (
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// A LUN Harvest sizes but gives no lun_labels for is still listed, without a
// serial; one with labels keeps its serial and is not listed twice.
func TestLUNsFromSizeWithoutLabels(t *testing.T) {
	ll := []metrics.Series{{Labels: map[string]string{"cluster": "c1", "svm": "s", "volume": "v", "lun": "a", "serial_hex": "38304b733030313530303030"}}}
	ls := []metrics.Series{
		{Labels: map[string]string{"cluster": "c1", "svm": "s", "volume": "v", "lun": "a"}, Points: [][2]float64{{0, 10}}},
		{Labels: map[string]string{"cluster": "c1", "svm": "s", "volume": "v", "lun": "b"}, Points: [][2]float64{{0, 20}}},
	}
	inv := fromSeries(ll, ls, nil, nil, time.Unix(0, 0))
	if len(inv.LUNs) != 2 || inv.LUNs[0].SerialHex == "" || inv.LUNs[1].Name != "b" || inv.LUNs[1].SerialHex != "" || inv.LUNs[1].SizeBytes != 20 {
		t.Fatalf("%+v", inv.LUNs)
	}
}
