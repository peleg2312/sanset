package api

import (
	"strings"
	"testing"
	"time"
)

func TestVMMaxFill(t *testing.T) {
	m := vmMax{
		read:  map[string]float64{"p": 300, "a": 30, "h": 5},
		write: map[string]float64{"p": 100, "a": 10},
		peak:  map[string]float64{"p": 1},
	}
	var st VMStat
	m.fill(&st, "p", true)
	if st.IOPSMax == nil || *st.IOPSMax != 400 || st.IOPSMaxKind != maxPeak || st.BpsMax != nil {
		t.Errorf("peaks: %+v", st)
	}
	st = VMStat{}
	m.fill(&st, "a", false)
	if st.BpsMax == nil || *st.BpsMax != 40 || st.BpsMaxKind != maxAvg5 {
		t.Errorf("no peak key: the highest 5-min average, called so: %+v", st)
	}
	st = VMStat{}
	m.fill(&st, "h", true)
	if st.IOPSMax != nil || st.ReadIOPSMax == nil || st.IOPSMaxKind != maxAvg5 {
		t.Errorf("one side: no total from half: %+v", st)
	}
	st = VMStat{}
	m.fill(&st, "none", true)
	if st.IOPSMaxKind != "" {
		t.Errorf("nothing known: no kind: %+v", st)
	}
	if tot := m.total(); tot["p"] != 400 || tot["a"] != 40 {
		t.Errorf("total: %v", tot)
	}
}

func TestFillArrayMax(t *testing.T) {
	m := func(v float64) map[string]float64 { return map[string]float64{"k": v} }
	var st VMStat
	// PowerFlex: two IOPS metrics added up, read and write bytes.
	fillArrayMax(&st, "k", arrayMaxKind("powerflex"), []map[string]float64{m(10), m(20)}, [5]map[string]float64{m(10), m(20), m(1), m(2), nil}, 1)
	if *st.IOPSMax != 30 || *st.BpsMax != 3 || st.IOPSMaxKind != maxArray5 || st.BpsMaxKind != maxArray5 {
		t.Errorf("powerflex: %+v", st)
	}
	// PowerMax device: totals only, MB -> bytes.
	st = VMStat{}
	fillArrayMax(&st, "k", arrayMaxKind("powermax"), []map[string]float64{m(400)}, [5]map[string]float64{nil, nil, nil, nil, m(2)}, 1<<20)
	if *st.IOPSMax != 400 || *st.BpsMax != 2<<20 || st.ReadIOPSMax != nil {
		t.Errorf("powermax: %+v", st)
	}
	// Half of PowerFlex's IOPS: no total.
	st = VMStat{}
	fillArrayMax(&st, "k", maxArray, []map[string]float64{m(10), nil}, [5]map[string]float64{}, 1)
	if st.IOPSMax != nil || st.IOPSMaxKind != "" {
		t.Errorf("half: %+v", st)
	}
	if arrayMaxKind("netapp") != maxArray {
		t.Error("Harvest keeps its own samples")
	}
}

func TestMaxQueries(t *testing.T) {
	q := "max by (a) (avg_over_time(lun_read_ops{x=\"1\"}[15m]) + avg_over_time(lun_write_ops[15m]))"
	if got := maxOf(q); strings.Contains(got, "avg_over_time") || strings.Count(got, "max_over_time(") != 2 {
		t.Errorf("maxOf: %s", got)
	}
	sel := `{vm="a"}`
	for _, tc := range []struct {
		m    string
		step time.Duration
		want string
	}{
		// Every sample of the step counts, none from before it (no lookback).
		{"sanset_vm_read_iops", 30 * time.Minute, `max(avg_over_time(sanset_vm_read_iops{vm="a"}[30m0s]))`},
		{"sanset_vm_cpu_ready_pct", 5 * time.Minute, `max(avg_over_time(sanset_vm_cpu_ready_pct{vm="a"}[5m0s]))`},
		{"sanset_vm_read_kbps_peak", 5 * time.Minute, `max(max_over_time(sanset_vm_read_kbps_peak{vm="a"}[5m0s]))`},
		{"sanset_vm_read_kbps_peak", 30 * time.Minute, `max(max_over_time(sanset_vm_read_kbps_peak{vm="a"}[30m0s]))`},
		{"sanset_vm_write_latency_peak_ms", 30 * time.Minute, `max(max_over_time(sanset_vm_write_latency_peak_ms{vm="a"}[30m0s]))`},
		{"sanset_vm_write_iops_max5", 30 * time.Minute, `max(max_over_time(sanset_vm_write_iops{vm="a"}[30m0s]))`},
	} {
		if got := vmSeriesQuery(tc.m, sel, tc.step); got != tc.want {
			t.Errorf("%s at %s: %s, want %s", tc.m, tc.step, got, tc.want)
		}
	}
	if n := len(vmChartNames([]string{"x"}, 5*time.Minute)); n != 1 {
		t.Errorf("at 5 min the highest 5-min average is the average: %d names", n)
	}
	if n := len(vmChartNames([]string{"x"}, 30*time.Minute)); n != 1+len(vmMax5Series) {
		t.Errorf("over 5 min: %d names", n)
	}
	if _, ok := vmMetricSorts["iopsmax"]; !ok {
		t.Error("iopsmax is not a VM sort")
	}
}
