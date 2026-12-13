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
		// a window longer than the game holds the game's part only: an hour on is 4 x 15 minutes
		{`sum(increase(sanset_mds_port_crc_errors_total[1w]))`, "sanset_mds_port_crc_errors_total", 4},
		{`sum(increase(sanset_mds_port_crc_errors_total[24h]))`, "sanset_mds_port_crc_errors_total", 4},
		{`sum(increase(sanset_mds_port_crc_errors_total[1h]))`, "sanset_mds_port_crc_errors_total", 4},
		{`sum(increase(sanset_mds_port_crc_errors_total[30m]))`, "sanset_mds_port_crc_errors_total", 2},
		{`rate(sanset_mds_port_crc_errors_total[2h])`, "sanset_mds_port_crc_errors_total", 0.5 / 900},
		{`avg_over_time(sanset_mds_port_utilization_ratio{port="x"}[300s])`, "sanset_mds_port_utilization_ratio", 1},
	} {
		if got := counterScale(c.q, c.m, time.Hour); math.Abs(got-c.want) > 1e-9 {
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

// A counter read over 24 hours is never less than the same counter over 1
// hour (dirty-fibre: 640 CRC errors in 24 h, 2,773 on the hour chart).
func TestCounterLongWindow(t *testing.T) {
	st := time.Unix(100_000, 0)
	o := &Overlay{Rules: []Rule{port("sanset_mds_port_crc_errors_total", "mds-a-01", "fc1/1", 300)}, Start: st}
	now := st.Add(90 * time.Minute)
	read := func(w string) float64 {
		q := `sum(increase(sanset_mds_port_crc_errors_total{instance="mds-a-01",port="fc1/1"}[` + w + `]))`
		ser := o.Apply(q, []metrics.Series{{Labels: map[string]string{"instance": "mds-a-01", "port": "fc1/1"}, Points: [][2]float64{{float64(now.Unix()), 0}}}}, now, now, time.Minute)
		return ser[0].Points[0][1]
	}
	h1, d1, m5 := read("1h"), read("24h"), read("5m")
	if d1 < h1 || h1 < m5 || math.Abs(d1-1800) > 1e-6 || math.Abs(h1-1200) > 1e-6 || math.Abs(m5-100) > 1e-6 {
		t.Fatalf("5m %g, 1h %g, 24h %g: want 100, 1200, 1800", m5, h1, d1)
	}
}

// The top ports' TxWait over 1h or 24h is a sum of 15-minute steps
// (sum_over_time(...[1h:15m])): it holds as many steps as the game has run
// in the window, so 1h reads the game's 18% like the Congestion page.
func TestCounterScaleSubquery(t *testing.T) {
	st := time.Unix(100_000, 0)
	o := &Overlay{Rules: []Rule{port("sanset_mds_port_txwait_total", "mds-a01", "fc9/40", txwaitTicks(18))}, Start: st}
	for _, c := range []struct {
		win     string
		d       time.Duration
		ran     time.Duration
		wantPct float64
	}{
		{"1h", time.Hour, 2 * time.Hour, 18},
		{"1h", time.Hour, 30 * time.Minute, 9},
		{"24h", 24 * time.Hour, 2 * time.Hour, 18.0 * 2 / 24},
		{"1d", 24 * time.Hour, 2 * time.Hour, 18.0 * 2 / 24},
	} {
		// with and without the new-series guard of api counterStep (its own [1h] range)
		for _, guard := range []string{"", " and tfirst_over_time(sanset_mds_port_txwait_total[1h]) <= time() - 900"} {
			q := `max by (instance, port) (sum_over_time((increase(sanset_mds_port_txwait_total[15m]) <= 1e9` + guard + `)[` + c.win + `:15m]))`
			at := st.Add(c.ran)
			ser := o.Apply(q, []metrics.Series{{Labels: map[string]string{"instance": "mds-a01", "port": "fc9/40"}, Points: [][2]float64{{float64(at.Unix()), 0}}}}, at, at, time.Minute)
			if pct := ser[0].Points[0][1] * 2.5e-6 / c.d.Seconds() * 100; math.Abs(pct-c.wantPct) > 0.01 {
				t.Errorf("%s after %s (guard %q): %.2f%%, want %.2f%%", c.win, c.ran, guard, pct, c.wantPct)
			}
		}
	}
	// a 24-hour worst 15 minutes is one step
	q := `max by (instance, port) (max_over_time((increase(sanset_mds_port_txwait_total[15m]) <= 1e9)[24h:15m]))`
	at := st.Add(2 * time.Hour)
	ser := o.Apply(q, []metrics.Series{{Labels: map[string]string{"instance": "mds-a01", "port": "fc9/40"}, Points: [][2]float64{{float64(at.Unix()), 0}}}}, at, at, time.Minute)
	if pct := ser[0].Points[0][1] * 2.5e-6 / 900 * 100; math.Abs(pct-18) > 0.01 {
		t.Errorf("peak: %.2f%%, want 18%%", pct)
	}
}
