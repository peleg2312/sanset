package gameday

import (
	"math"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// A counter rule is per 15 minutes: the port chart's 5-minute increase gets a
// third, a rate gets per second, a gauge is left alone.
func TestCounterScale(t *testing.T) {
	for _, c := range []struct {
		q, m string
		want float64
	}{
		{`max by (instance, port) (increase(sanset_mds_port_txwait_total{instance="a",port="fc1/1"}[300s]) <= 5)`, "sanset_mds_port_txwait_total", 1.0 / 3},
		{`increase(sanset_mds_port_crc_errors_total[15m])`, "sanset_mds_port_crc_errors_total", 1},
		{`rate(sanset_mds_port_txwait_total{port="x"}[5m])`, "sanset_mds_port_txwait_total", 1.0 / 900},
		{`sum(increase(sanset_mds_port_crc_errors_total[1w]))`, "sanset_mds_port_crc_errors_total", 1},
		{`avg_over_time(sanset_mds_port_utilization_ratio{port="x"}[300s])`, "sanset_mds_port_utilization_ratio", 1},
	} {
		if got := counterScale(c.q, c.m); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("%s: %g, want %g", c.q, got, c.want)
		}
	}
	st := time.Unix(1000, 0)
	o := &Overlay{Rules: []Rule{port("sanset_mds_port_txwait_total", "mds-a-01", "fc2/26", txwaitTicks(18))}, Start: st}
	q := `max by (instance, port) (increase(sanset_mds_port_txwait_total{instance="mds-a-01",port="fc2/26"}[300s]) <= 1e9)`
	ser := o.Apply(q, []metrics.Series{{Labels: map[string]string{"instance": "mds-a-01", "port": "fc2/26"}, Points: [][2]float64{{1300, 0}}}}, st, st, 300*time.Second)
	if pct := ser[0].Points[0][1] * 2.5e-6 / 300 * 100; math.Abs(pct-18) > 0.01 {
		t.Fatalf("5-minute TxWait reads %.1f%%, want the game's 18%%", pct)
	}
}
