package mds

import (
	"context"
	"math"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestUtilizationAgainstFCDataRate(t *testing.T) {
	for _, c := range []struct {
		name, port, speed string
		rx, tx            float64
		want              float64
		ok                bool
	}{
		// 32GFC carries 3200 MB/s: a full link is 100%, not 80%.
		{"full 32G", "fc1/1", "32 Gbps", 3.2e9, 1e8, 1, true},
		{"half 16G", "fc1/2", "16 Gbps", 1e8, 0.8e9, 0.5, true},
		{"8G as Mbps", "fc1/3", "8000", 0.4e9, 0, 0.5, true},
		{"bare Gbps number", "fc1/4", "32", 1.6e9, 0, 0.5, true},
		{"over nominal clamps", "fc1/5", "8 Gbps", 0.85e9, 0, 1, true},
		{"port-channel 4x32G", "port-channel1", "128 Gbps", 6.4e9, 0, 0.5, true},
		{"FCoE vfc is Ethernet", "vfc5", "10 Gbps", 0.625e9, 0, 0.5, true},
		{"speed auto", "fc1/6", "auto", 1e9, 1e9, 0, false},
		{"no speed", "fc1/7", "", 1e9, 1e9, 0, false},
		{"dashes", "fc1/8", "--", 1e9, 1e9, 0, false},
		{"NaN rate ignored", "fc1/9", "16 Gbps", math.NaN(), 0.4e9, 0.25, true},
		{"negative rate", "fc1/10", "16 Gbps", -5, 0, 0, true},
	} {
		got, ok := utilization(c.rx, c.tx, true, true, Port{Name: c.port, Speed: c.speed})
		if ok != c.ok || math.Abs(got-c.want) > 1e-9 {
			t.Errorf("%s: %v %v, want %v %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestCountersLeaveOutWindowsAndPercentages(t *testing.T) {
	f := &Iface{Fields: map[string]any{
		"tx_wait_cnt":                         4000.0,
		"tx_wait_pct_1s":                      37.0, // gauges: never part of the tick count
		"txwait_1m":                           12.0,
		"tx_wait_unavbl_72hr":                 5.0,
		"txwait_avg":                          9.0,
		"rx_wait_cnt":                         "100",
		"rxwait_percentage_last_1h":           "50",
		"rx_wait_1hr":                         "3",
		"timeout_discards":                    7.0,
		"tx_credit_loss":                      1.0,
		"rx_credit_loss":                      2.0,
		"tx_b2b_credit_to_zero":               11.0, // other spellings of the same counter
		"tx_b2b_credit_transitions_from_zero": 4.0,  // the older wording (CSCug35184)
		"rx_b2b_credit_transitions_to_zero":   99.0, // receive side: not ours
		"rx_bytes":                            "NaN",
		"tx_bytes":                            -5.0,
		"rx_frames":                           "+Inf",
		"rx_rate_bytes_ps":                    100.0,
	}}
	vals, matched := f.Counters()
	want := map[string]float64{
		"sanset_mds_port_txwait_total":           4000,
		"sanset_mds_port_rxwait_total":           100,
		"sanset_mds_port_timeout_discards_total": 7,
		"sanset_mds_port_credit_loss_total":      3,
		"sanset_mds_port_tx_credit_zero_total":   11, // two spellings of one counter: the larger, never the sum
		"sanset_mds_port_rx_bytes_per_second":    100,
	}
	for m, w := range want {
		if vals[m] != w {
			t.Errorf("%s = %v (keys %s), want %v", m, vals[m], matched[m], w)
		}
	}
	for _, m := range []string{"sanset_mds_port_rx_bytes_total", "sanset_mds_port_tx_bytes_total", "sanset_mds_port_rx_frames_total"} {
		if v, ok := vals[m]; ok {
			t.Errorf("%s = %v: NaN, Inf and negative counters must be left out", m, v)
		}
	}
}

func TestWindowField(t *testing.T) {
	for k, want := range map[string]bool{
		"tx_wait_cnt": false, "txwait": false, "timeout_discards": false, "tx_credit_loss": false,
		"tx_b2b_credit_transitions_to_zero": false, "rx_wait_cnt": false,
		"tx_wait_pct_1s": true, "txwait_1m": true, "rxwait_72h": true, "tx_wait_unavbl_1hr": true,
		"rx_wait_last_1s_percent": true, "txwait_hist": true, "txwait_threshold": true, "txwait_15min": true,
	} {
		if got := windowField(k); got != want {
			t.Errorf("%s: %v, want %v", k, got, want)
		}
	}
}

// A counter repeated in per-class groups must always read the row's own
// (total) value, whatever order Go walks the map in.
func TestFlattenKeepsTheTotal(t *testing.T) {
	for i := 0; i < 50; i++ {
		body := map[string]any{"TABLE_interface": map[string]any{"ROW_interface": []any{
			map[string]any{"interface": "fc1/1", "rx_bytes": 1000.0,
				"TABLE_unicast": map[string]any{"ROW_unicast": map[string]any{"rx_bytes": 7.0}},
				"TABLE_class3":  map[string]any{"ROW_class3": map[string]any{"rx_bytes": 5.0}}},
			map[string]any{"interface": "fc1/2",
				"TABLE_unicast": map[string]any{"ROW_unicast": map[string]any{"tx_wait_cnt": 7.0}},
				"TABLE_total":   map[string]any{"ROW_total": map[string]any{"tx_wait_cnt": 70.0}},
				"TABLE_mcast":   map[string]any{"ROW_mcast": map[string]any{"tx_wait_cnt": 1.0}}},
			map[string]any{"interface": "port-channel1", "rx_bytes": 9.0,
				"TABLE_member": map[string]any{"ROW_member": map[string]any{"interface": "fc1/3",
					"TABLE_x": map[string]any{"ROW_x": map[string]any{"tx_bytes": 123.0}}}}},
		}}}
		ifs := ParseInterfaces(body)
		if v := ifs["fc1/1"].Fields["rx_bytes"]; v != 1000.0 {
			t.Fatalf("run %d: fc1/1 rx_bytes %v, want the row's 1000", i, v)
		}
		if v := ifs["fc1/2"].Fields["tx_wait_cnt"]; v != 70.0 {
			t.Fatalf("run %d: fc1/2 tx_wait_cnt %v, want the total group's 70", i, v)
		}
		if _, ok := ifs["port-channel1"].Fields["tx_bytes"]; ok {
			t.Fatalf("run %d: a member's nested counters leaked into the port-channel", i)
		}
	}
	// A later command repeating a counter only deep down does not replace
	// the earlier command's top-level value.
	a := map[string]any{"TABLE_interface": map[string]any{"ROW_interface": map[string]any{"interface": "fc1/1", "rx_bytes": 1000.0}}}
	b := map[string]any{"TABLE_interface": map[string]any{"ROW_interface": map[string]any{"interface": "fc1/1",
		"TABLE_unicast": map[string]any{"ROW_unicast": map[string]any{"rx_bytes": 7.0}}}}}
	if v := ParseInterfaces(a, b)["fc1/1"].Fields["rx_bytes"]; v != 1000.0 {
		t.Errorf("rx_bytes %v after counters detailed, want 1000", v)
	}
}

func TestFillPortChannelSpeed(t *testing.T) {
	ifs := map[string]*Iface{
		"port-channel1": {Port: Port{Name: "port-channel1", State: "trunking"}},
		"port-channel2": {Port: Port{Name: "port-channel2", State: "trunking", Speed: "64 Gbps"}},
		"fc1/1":         {Port: Port{Name: "fc1/1", State: "trunking", Speed: "32 Gbps"}},
		"fc1/2":         {Port: Port{Name: "fc1/2", State: "up", Speed: "16 Gbps"}},
		"fc1/3":         {Port: Port{Name: "fc1/3", State: "down", Speed: "32 Gbps"}},
	}
	fillPortChannelSpeed(ifs, []PortChannel{
		{Name: "port-channel1", Members: []PCMember{{Port: "fc1/1"}, {Port: "fc1/2"}, {Port: "fc1/3"}, {Port: "fc9/9"}}},
		{Name: "port-channel2", Members: []PCMember{{Port: "fc1/1"}}},
	})
	if s := ifs["port-channel1"].Port.Speed; s != "48 Gbps" {
		t.Errorf("port-channel1 speed %q, want the up members' 48 Gbps", s)
	}
	if s := ifs["port-channel2"].Port.Speed; s != "64 Gbps" {
		t.Errorf("port-channel2 speed %q: a reported speed must stay", s)
	}
}

func TestSamplesNeverCarryNaN(t *testing.T) {
	ifs := map[string]*Iface{"fc1/1": {Port: Port{Name: "fc1/1", State: "up", Speed: "auto"},
		Fields: map[string]any{"rx_rate_bytes_ps": "NaN", "tx_rate_bytes_ps": "Infinity", "rx_bytes": 10.0}}}
	for _, s := range Samples("sw", "A", ifs, time.Now()) {
		if math.IsNaN(s.Value) || math.IsInf(s.Value, 0) {
			t.Errorf("%s = %v", s.Name, s.Value)
		}
		if s.Name == "sanset_mds_port_utilization_ratio" {
			t.Errorf("utilisation %v with speed auto", s.Value)
		}
	}
}

func TestDBmUnits(t *testing.T) {
	for _, c := range []struct {
		in   any
		want float64
		ok   bool
	}{
		{"-2.53 dBm", -2.53, true}, {-2.53, -2.53, true}, {"-2.53", -2.53, true},
		{"0.5 mW", -3.01, true}, {"500 uW", -3.01, true}, {"1.0 mW", 0, true},
		{"0 mW", -40, true}, {"-inf", -40, true}, {"-Inf dBm", -40, true}, {math.Inf(-1), -40, true},
		{"NaN", 0, false}, {"+Inf", 0, false}, {math.NaN(), 0, false}, {"N/A", 0, false}, {"--", 0, false},
	} {
		got, ok := dbm(c.in)
		if ok != c.ok || ok && math.Abs(got-c.want) > 0.01 {
			t.Errorf("%v: %v %v, want %v %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

// A dark optic prints N/A (or -inf) as its current power next to the
// thresholds: the high alarm (3.00) must not be read as the Rx power.
func TestOpticsTextCurrentNotAvailable(t *testing.T) {
	txt := strings.Join([]string{
		"fc1/1 sfp is present",
		"  Temperature   38.25 C        75.00 C     -5.00 C     70.00 C        0.00 C",
		"  Tx Power      -2.31 dBm       1.70 dBm  -11.20 dBm   -1.30 dBm     -7.20 dBm",
		"  Rx Power      N/A             3.00 dBm  -15.00 dBm    0.00 dBm    -11.00 dBm",
		"fc1/2 sfp is present",
		"  Tx Power      -2.31 dBm       1.70 dBm  -11.20 dBm   -1.30 dBm     -7.20 dBm",
		"  Rx Power      -inf dBm  --    3.00 dBm  -15.00 dBm    0.00 dBm    -11.00 dBm",
		"fc1/3 sfp is present",
		"  Rx Power     -16.51 dBm --    3.00 dBm  -15.00 dBm    0.00 dBm    -11.00 dBm",
	}, "\n")
	got := ParseOpticsText(txt)
	if o := got["fc1/1"]; o == nil || !math.IsNaN(o.RxDBm) || o.RxAlarmLo != -15 || o.RxWarnLo != -11 || o.TxDBm != -2.31 {
		t.Errorf("fc1/1 %+v: Rx must be unknown, thresholds kept", o)
	}
	if o := got["fc1/2"]; o == nil || o.RxDBm != -40 || o.RxAlarmLo != -15 {
		t.Errorf("fc1/2 %+v: -inf is no light (-40 dBm)", o)
	}
	if o := got["fc1/3"]; o == nil || o.RxDBm != -16.51 || o.RxAlarmLo != -15 || o.RxWarnLo != -11 {
		t.Errorf("fc1/3 %+v: the low-alarm flag after the value must not shift the columns", o)
	}
}

func TestUptimeOneGroup(t *testing.T) {
	h := &Health{Values: map[string]float64{}, Details: map[string]string{}}
	parseUptime(map[string]any{
		"kern_uptm_days": 2.0, "kern_uptm_hrs": 1.0, "kern_uptm_mins": 0.0, "kern_uptm_secs": 5.0,
		"sys_up_days": 2.0, "sys_up_hrs": 1.0, "sys_up_mins": 0.0, "sys_up_secs": 9.0,
	}, h, &keySet{}, time.Now())
	if got := h.Values["uptime_seconds"]; got != 2*86400+3600+5 {
		t.Errorf("uptime %v, want the kernel uptime alone", got)
	}
}

func TestRateFromBits(t *testing.T) {
	f := &Iface{Fields: map[string]any{"rx_rate_bits_ps": 8000.0, "tx_rate_bits_ps": "800", "tx_rate_bytes_ps": 50.0}}
	vals, _ := f.Counters()
	if vals["sanset_mds_port_rx_bytes_per_second"] != 1000 || vals["sanset_mds_port_tx_bytes_per_second"] != 50 {
		t.Errorf("rates %v: bits/8 only where bytes are missing", vals)
	}
}

// Health is read every 6 hours; the cycles in between write the last read
// again, stamped with the cycle's time, so the Switch health page (which
// looks back one hour) does not go blank between reads.
func TestHealthWrittenBetweenReads(t *testing.T) {
	fs := &fakeSwitch{t: t}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	c, err := New(testSource(t, srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c, "")
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	health := func(r Result) (n int, at time.Time, readAt float64) {
		for _, s := range r.State {
			if s.Name == "sanset_mds_health_check" {
				n++
				at = s.Time
			}
			if s.Name == "sanset_mds_health_value" && s.Labels[2].Value == "read_at" {
				readAt = s.Value
			}
		}
		return
	}
	// Health is read in a cycle with no other slow read (not with the
	// inventory, not with the optics): find it in the first cycles.
	start := t0
	var r Result
	for k := 0; k < 4; k++ {
		t0 = start.Add(time.Duration(k) * 5 * time.Minute)
		r, _ = col.Cycle(context.Background(), t0)
		if col.healthTried.Equal(t0) {
			break
		}
	}
	if n, _, _ := health(r); n == 0 {
		t.Fatal("no health read in the first four cycles")
	}
	for _, d := range []time.Duration{2 * time.Hour, 5 * time.Hour} {
		now := t0.Add(d)
		r, _ = col.Cycle(context.Background(), now)
		n, at, readAt := health(r)
		if n == 0 || !at.Equal(now) || readAt != float64(t0.Unix()) {
			t.Errorf("+%v: %d checks at %v read_at %v, want them at %v with read_at %v", d, n, at, readAt, now, t0.Unix())
		}
	}
	// Past twice the interval plus an hour with no new read: stale, not written.
	col.healthTried = t0.Add(14 * time.Hour)
	if n, _, _ := health(func() Result { r, _ := col.Cycle(context.Background(), t0.Add(14*time.Hour)); return r }()); n != 0 {
		t.Errorf("health 14 h old still written (%d checks)", n)
	}
}
