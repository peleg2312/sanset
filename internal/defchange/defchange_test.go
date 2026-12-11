package defchange

import (
	"math"
	"testing"
	"time"
)

var at = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

// series makes 5-minute points from at-3h to at+3h: level before, level after,
// noise (deterministic, +-noise), and an optional shape.
func series(before, after, noise float64, shape func(dt float64) (float64, bool)) [][2]float64 {
	var out [][2]float64
	t0 := float64(at.Unix())
	for i := -36; i <= 36; i++ {
		dt := float64(i * 300)
		v := before
		if dt > 0 {
			v = after
		}
		if shape != nil {
			if x, ok := shape(dt); ok {
				v = x
			}
		}
		// a fixed pseudo-noise in [-noise, noise]
		v += noise * math.Sin(float64(i)*1.7+0.3)
		out = append(out, [2]float64{t0 + dt, v})
	}
	return out
}

func TestDetectStep(t *testing.T) {
	c := DefaultStep()
	cases := []struct {
		name string
		pts  [][2]float64
		want bool
	}{
		{"flat noise", series(1, 1, 0.1, nil), false},
		{"heavy noise, small move", series(1, 1.1, 0.3, nil), false},
		{"clean step up 40%", series(1, 1.4, 0.03, nil), true},
		{"step down 30%", series(10, 7, 0.2, nil), true},
		{"step under min share", series(10, 10.8, 0.01, nil), false},
		{"one spike after", series(1, 1, 0.02, func(dt float64) (float64, bool) {
			return 5, dt > 900 && dt <= 1200
		}), false},
		{"slow ramp", series(1, 1, 0.01, func(dt float64) (float64, bool) {
			return 1 + 0.5*(dt+10800)/21600, true
		}), false},
		{"step an hour early", series(1, 1, 0.02, func(dt float64) (float64, bool) {
			return 1.6, dt > -3600
		}), false},
		{"too few samples", series(1, 1.5, 0, func(dt float64) (float64, bool) {
			return math.NaN(), dt < -1800
		}), false},
	}
	for _, tc := range cases {
		s := DetectStep(tc.pts, at, c)
		if s.Step != tc.want {
			t.Errorf("%s: step=%v (before %.3f after %.3f noise %.3f), want %v", tc.name, s.Step, s.Before, s.After, s.Noise, tc.want)
		}
	}
}

func TestJudge(t *testing.T) {
	c := DefaultStep()
	lat := DetectStep(series(1, 1.6, 0.03, nil), at, c)
	driver := func(name string, b, a float64) Driver {
		s, ok := Steady(series(b, a, b*0.05, nil), at, c)
		return Driver{Name: name, Before: s.Before, After: s.After, Steady: ok}
	}
	k := &Builtin[0]
	cases := []struct {
		name    string
		num     Step
		drivers []Driver
		known   *Known
		want    string
	}{
		{"step, workload steady: marked", lat, []Driver{driver("IOPS", 5000, 5100), driver("MB/s", 300, 290)}, nil, Marked},
		// The real workload change must NOT be marked.
		{"step, IOPS doubled: real", lat, []Driver{driver("IOPS", 5000, 10000), driver("MB/s", 300, 310)}, nil, Real},
		{"step, MB/s stepped: real", lat, []Driver{driver("IOPS", 5000, 5000), driver("MB/s", 300, 450)}, nil, Real},
		{"step, no drivers, not known: real", lat, nil, nil, Real},
		{"step, no drivers, known: marked", lat, nil, k, Marked},
		{"no step, known: expected", DetectStep(series(1, 1, 0.02, nil), at, c), []Driver{driver("IOPS", 1, 1)}, k, Expected},
		{"no step, not known: nothing", DetectStep(series(1, 1, 0.02, nil), at, c), nil, nil, ""},
	}
	for _, tc := range cases {
		m := Marker{Component: "PowerMaxOS", From: "6079.175.0", To: "6079.225.0", Metric: "latency"}
		Judge(&m, tc.num, tc.drivers, tc.known)
		if m.Status != tc.want {
			t.Errorf("%s: status %q (%s), want %q", tc.name, m.Status, m.Why, tc.want)
		}
		if (m.Status == Marked || m.Status == Expected) && m.Text == "" {
			t.Errorf("%s: no text", tc.name)
		}
	}
}

func TestUpgrades(t *testing.T) {
	ts := func(from, to int) []float64 {
		var out []float64
		for i := from; i <= to; i++ {
			out = append(out, float64(i*600))
		}
		return out
	}
	// Two ONTAP nodes, upgraded one after the other; the lookback overlaps both versions.
	ss := []VersionSeries{
		{System: "na1", Member: "n1", Version: "NetApp Release 9.15.1P2: Tue Oct", Times: ts(0, 12)},
		{System: "na1", Member: "n1", Version: "NetApp Release 9.18.1: Mon Dec", Times: ts(11, 30)},
		{System: "na1", Member: "n2", Version: "NetApp Release 9.15.1P2: Tue Oct", Times: ts(0, 20)},
		{System: "na1", Member: "n2", Version: "NetApp Release 9.18.1: Mon Dec", Times: ts(19, 30)},
		{System: "na2", Member: "n1", Version: "9.15.1P2", Times: ts(0, 30)},
	}
	ups := Upgrades(PlatONTAP, ss)
	if len(ups) != 1 {
		t.Fatalf("upgrades %+v, want 1", ups)
	}
	u := ups[0]
	if u.System != "na1" || u.From != "9.15.1P2" || u.To != "9.18.1" || u.At.Unix() != 19*600 {
		t.Fatalf("got %+v", u)
	}
	if KnownFor(Builtin, u, FamCapacity) == nil {
		t.Fatal("9.15.1P2 -> 9.18.1 should cross the known ONTAP 9.18.1 row")
	}
	if KnownFor(Builtin, Upgrade{Platform: PlatONTAP, From: "9.18.1", To: "9.18.1P1"}, FamCapacity) != nil {
		t.Fatal("9.18.1 -> 9.18.1P1 does not cross 9.18.1")
	}
}

func TestSetFactor(t *testing.T) {
	s := NewSet([]Marker{
		{Platform: PlatPowerMax, System: "A1", Family: FamLatency, Status: Marked, At: at, Before: 1, After: 1.5},
		{Platform: PlatONTAP, System: "na1", Family: FamCapacity, Status: Expected, At: at},
		{Platform: PlatPowerMax, System: "A2", Family: FamLatency, Status: Marked, At: at, Before: 1, After: 2, Dismissed: true},
	})
	if f, ok := s.Factor(PlatPowerMax, "A1", FamLatency, at.Add(-time.Hour), at.Add(time.Hour)); !ok || f != 1.5 {
		t.Fatalf("factor %v %v", f, ok)
	}
	if _, ok := s.Factor(PlatONTAP, "na1", FamCapacity, at.Add(-time.Hour), at); ok {
		t.Fatal("an expected marker has no factor")
	}
	if len(s.In("", "A2", FamLatency, at.Add(-time.Hour), at)) != 0 {
		t.Fatal("a dismissed marker is not active")
	}
	if s.First("", "A1", FamLatency, at, at.Add(time.Hour)) != nil {
		t.Fatal("the change at 'from' is outside (from, to]")
	}
}

func TestMetricFamily(t *testing.T) {
	cases := map[string][2]string{
		"sanset_powermax_storage_group_write_response_time": {PlatPowerMax, FamLatency},
		"aggr_space_used":                        {PlatONTAP, FamCapacity},
		"lun_avg_write_latency":                  {PlatONTAP, FamLatency},
		"sanset_powerflex_pool_used_bytes":       {PlatPowerFlex, FamCapacity},
		"sanset_powermax_storage_group_host_ios": {PlatPowerMax, FamWorkload},
		"sanset_vm_write_latency_ms":             {"", ""},
	}
	for n, want := range cases {
		p, f, _ := MetricFamily(n)
		if p != want[0] || f != want[1] {
			t.Errorf("%s: %s %s, want %v", n, p, f, want)
		}
	}
}
