package demo

import (
	"testing"

	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// Bug: the storage group page showed a device with more IOPS than its group.
// A group's devices share its I/O: their sum is the group's, none above it.
func TestPmaxDevicesAddUpToGroup(t *testing.T) {
	e := Build(Scale{VCenters: 2, Hosts: 200, VMs: 1000})
	m := &Metrics{E: e}
	ts := m.now()
	grp := map[string]float64{}
	for _, g := range m.series("sanset_powermax_storage_group_host_ios", "sanset_powermax_storage_group_host_ios") {
		grp[g.labels["array"]+"/"+g.labels["id"]] = g.f(ts)
	}
	sum := map[string]float64{}
	first := map[string]string{} // device -> its first group
	for _, inv := range e.Inputs.PowerMax {
		for _, a := range inv.Arrays {
			for _, v := range a.Volumes {
				if len(v.SGs) > 0 {
					first[a.Array+"/"+v.ID] = a.Array + "/" + v.SGs[0]
				}
			}
		}
	}
	n := 0
	for _, d := range m.deviceSeries("sanset_powermax_device_io_rate") {
		k := first[d.labels["array"]+"/"+d.labels["device"]]
		g, ok := grp[k]
		if !ok {
			continue
		}
		v := d.f(ts)
		if v > g*1.0001 {
			t.Fatalf("device %s: %.0f IOPS over its group %s's %.0f", d.labels["device"], v, k, g)
		}
		sum[k] += v
		n++
	}
	if n == 0 {
		t.Fatal("no device series")
	}
	for k, s := range sum {
		if g := grp[k]; s < g*0.999 || s > g*1.001 {
			t.Fatalf("group %s: devices add up to %.0f, group %.0f", k, s, g)
		}
	}
}

// Bug: device 014D6 showed NAA ...13d6: the demo's NAA did not carry the
// device id as PowerMax's does. Every demo device's NAA is the derived one.
func TestPmaxNAACarriesDeviceID(t *testing.T) {
	e := Build(Scale{VCenters: 2, Hosts: 200, VMs: 1000})
	n := 0
	for _, inv := range e.Inputs.PowerMax {
		for _, a := range inv.Arrays {
			for _, v := range a.Volumes {
				if want := unisphere.DeriveNAA(a.Array, v.ID); want != "" && v.NAA != want {
					t.Fatalf("device %s of %s: NAA %s, want %s", v.ID, a.Array, v.NAA, want)
				}
				n++
			}
		}
	}
	if n == 0 {
		t.Fatal("no devices")
	}
}
