package demo

import (
	"math"
	"strings"
	"testing"
	"time"
)

// Every combined case finds a VM of its own at site scale, with its truth set.
func TestComboCases(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the full estate")
	}
	e := Build(Full)
	n := 0
	for _, sc := range e.Scenarios {
		if !sc.Combo || !strings.HasPrefix(sc.Key, "combo-") {
			continue
		}
		n++
		if sc.Cause == "" || len(sc.Also)+len(sc.SideEffects)+len(sc.Decoys) == 0 {
			t.Errorf("%s: cause %q, no also, side effects or decoys", sc.VM, sc.Cause)
		}
		t.Logf("%s: cause %s also %v side %v decoys %v", sc.VM, sc.Cause, sc.Also, sc.SideEffects, sc.Decoys)
	}
	if n < 12 {
		t.Errorf("%d combined cases, want 12", n)
	}
}

// The off-path decoy has a busy front-end port on its array that its own paths do not reach.
func TestComboDecoyPort(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the full estate")
	}
	e := Build(Full)
	vc, vm := e.ScenarioVM("combo-decoy-offpath")
	for _, v := range e.VMs {
		if v.VC != vc || v.Name != vm {
			continue
		}
		for _, f := range e.FE {
			if f.Array == v.Array && f.Hot > 0 {
				return
			}
		}
		t.Fatalf("no busy front-end port on %s", v.Array)
	}
	t.Fatal("no combo-decoy-offpath VM")
}

// combo-iolimit-drain is "host I/O limit (most of it), slow drain (some)":
// the diagnosis splits the VM's latency into the limit's delay (Unisphere
// AvgQOSDelayPerIO) and what the array does not account for (host and
// fabric, where the drain sits), and calls a tie when the two are within
// 80% of each other. The planted numbers must keep the limit clearly the
// larger and the drain a real share at every moment of the day and week:
// their noise follows the sample time, so a near tie made the verdict
// depend on the hour the tests ran.
func TestComboIOLimitDrainShares(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the full estate")
	}
	e := Build(Full)
	vc, vmName := e.ScenarioVM("combo-iolimit-drain")
	var v *VMInfo
	for i := range e.VMs {
		if e.VMs[i].VC == vc && e.VMs[i].Name == vmName {
			v = &e.VMs[i]
		}
	}
	if v == nil {
		t.Fatal("no combo-iolimit-drain VM")
	}
	m := &Metrics{E: e, Incident: time.Unix(1, 0)} // every sample after the incident's ramp
	one := func(name string, labels map[string]string) func(float64) float64 {
		for _, g := range m.series(name, `{vm="`+vmName+`"}`) {
			ok := true
			for k, x := range labels {
				ok = ok && g.labels[k] == x
			}
			if ok {
				return g.f
			}
		}
		t.Fatalf("%s %v: no series", name, labels)
		return nil
	}
	vmLat := one("sanset_vm_write_latency_ms", map[string]string{"vc": vc, "vm": vmName})
	grp := map[string]string{"array": v.Array, "id": v.Group}
	arr := one("sanset_powermax_storage_group_write_response_time", grp)
	lim := one("sanset_powermax_storage_group_qos_delay_per_io", grp)
	start := float64(time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC).Unix()) // a Monday, 00:00
	worst, least := 0.0, 1.0
	for s := 0.0; s < 7*86400; s += 150 {
		tt := start + s
		w, a, l := vmLat(tt), arr(tt), lim(tt)
		l = math.Min(l, a) // the budget gives the limit at most the array's time
		d := w - a         // host and fabric: the drain's share
		worst, least = math.Max(worst, d/l), math.Min(least, d/w)
		at := time.Unix(int64(tt), 0).UTC().Format("Mon 15:04")
		if d >= 0.7*l { // the diagnosis ties within 80%; 70% leaves room for the 15-minute averages
			t.Fatalf("%s: drain share %.2f ms over 70%% of the limit's %.2f ms (VM %.2f, array %.2f): near a tie", at, d, l, w, a)
		}
		if d < 0.25*w {
			t.Fatalf("%s: drain share %.2f ms is under 25%% of the VM's %.2f ms: not a contributor", at, d, w)
		}
	}
	t.Logf("over the week: drain/limit at most %.2f, drain at least %.0f%% of the VM's latency", worst, 100*least)
}
