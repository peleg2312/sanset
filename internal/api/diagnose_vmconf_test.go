package api

import (
	"strings"
	"testing"
)

// TestVMConfVerdict: each VM configuration cause from the numbers the vcenter
// source exports, and none without them (an Aria-only vCenter) or while the
// array is not measured.
func TestVMConfVerdict(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	one := func(v float64) map[string]float64 { return map[string]float64{"": v} }
	base := func() *vmConfData {
		return &vmConfData{vc: "vc01", datastores: []string{"DS01"}, marker: one(2700),
			free: map[string]float64{"DS01": 400 << 30}, capac: map[string]float64{"DS01": 2 << 40}}
	}
	for _, c := range []struct {
		name, want, title string
		conf              func(*vmConfData)
		iops              float64
		arrayRead         bool
	}{
		{"healthy: host-guest", "host-guest", "", func(*vmConfData) {}, 800, true},
		{"swapping 4 MB/s", "host-vm-swap", "reads it back from disk at 4.0 MB/s", func(c *vmConfData) {
			c.swapIn, c.swapped, c.balloon = one(4), one(6144), one(2048)
		}, 800, true},
		{"swapped long ago, nothing read back now", "host-guest", "", func(c *vmConfData) { c.swapped = one(6144) }, 800, true},
		{"snapshot 3 deep", "host-vm-snapshot", "3 delta disks deep", func(c *vmConfData) { c.depth, c.snapN = one(3), one(12) }, 800, true},
		{"one snapshot, 9 days old", "host-vm-snapshot", "1 delta disk deep", func(c *vmConfData) { c.depth, c.snapN = one(1), one(2016) }, 800, true},
		{"every disk capped, IOPS at the cap", "host-vm-iops-limit", "IOPS limit", func(c *vmConfData) {
			c.limits = map[string]float64{"scsi0:0": 250, "scsi0:1": 250}
		}, 496, true},
		{"capped, far under the cap", "host-guest", "", func(c *vmConfData) { c.limits = map[string]float64{"scsi0:0": 5000} }, 496, true},
		{"one disk capped, per-disk IOPS at its cap", "host-vm-iops-limit", "", func(c *vmConfData) {
			c.limits, c.diskIOPS = map[string]float64{"scsi0:0": -1, "scsi0:1": 300}, map[string]float64{"scsi0:0": 900, "scsi0:1": 298}
		}, 1198, true},
		{"one disk capped, no per-disk IOPS: not known", "host-guest", "", func(c *vmConfData) {
			c.limits = map[string]float64{"scsi0:0": -1, "scsi0:1": 300}
		}, 1198, true},
		{"datastore 98% full", "host-ds-full", "Datastore DS01 is 98% full", func(c *vmConfData) { c.free = map[string]float64{"DS01": 40 << 30} }, 800, true},
		{"datastore 92% full: a warning, no cause", "host-guest", "", func(c *vmConfData) { c.free = map[string]float64{"DS01": 160 << 30} }, 800, true},
		{"snapshot filled the datastore: the snapshot", "host-vm-snapshot", "", func(c *vmConfData) {
			c.depth, c.snapN, c.free = one(4), one(300), map[string]float64{"DS01": 20 << 30}
		}, 800, true},
		{"Aria-only vCenter: no data, no verdict", "host-guest", "", func(c *vmConfData) {
			c.marker, c.depth, c.swapIn = nil, one(5), one(9)
		}, 800, true},
		{"array not measured: no guess", "", "", func(c *vmConfData) { c.depth = one(5) }, 800, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			conf := base()
			c.conf(conf)
			grp := Check{Label: "Write response time", Unit: "ms", Now: f(0.6), Normal: f(0.5), State: "ok"}
			if !c.arrayRead {
				grp = Check{Label: "Write response time", Unit: "ms", State: "nodata"}
			}
			d := &Diagnosis{VM: DiagVM{WriteNow: f(9), WriteNormal: f(1), IOPSNow: f(c.iops), Slow: true}}
			d.Hops = append([]DiagHop{
				{Key: "vm", Items: []DiagItem{{Name: "app01", Checks: []Check{{Label: "VM minus array (guest, ESXi queue, fabric)", Unit: "ms", Now: f(8.4), State: "bad"}}}}},
				{Key: "host-port", Items: []DiagItem{{Name: "mds-a1 fc1/1", Status: "ok", Checks: []Check{{Label: "Utilisation", Unit: "%", Now: f(20), State: "ok"}}}}},
				{Key: "group", Items: []DiagItem{{Name: "SG_APP01", Status: grp.State, Checks: []Check{grp}}}},
			}, conf.hops(d, "app01")...)
			for i := range d.Hops {
				for j := range d.Hops[i].Items {
					d.Hops[i].Items[j].Status = worst(d.Hops[i].Items[j].Checks)
				}
			}
			if conf.marker == nil && (len(conf.hops(d, "app01")) > 0 || !strings.Contains(strings.Join(d.NotCollected, " "), "vcenter source")) {
				t.Errorf("Aria-only: hop shown or not-collected line missing: %v", d.NotCollected)
			}
			v := diagVerdict(d)
			if v.Case != c.want || !strings.Contains(v.Title, c.title) {
				t.Errorf("got %s %q (%s), want %s %q", v.Case, v.Title, v.Detail, c.want, c.title)
			}
			if c.want != "" && c.want != "host-guest" && caseWhere[c.want] != whereHost {
				t.Errorf("%s has no place", c.want)
			}
		})
	}
}

// The datastore check warns as a risk on a VM that is not slow.
func TestVMConfDatastoreRisk(t *testing.T) {
	c := &vmConfData{vc: "vc01", datastores: []string{"DS01"}, marker: map[string]float64{"": 1},
		free: map[string]float64{"DS01": 150 << 20}, capac: map[string]float64{"DS01": 1 << 40}}
	hs := c.hops(&Diagnosis{}, "app01")
	if len(hs) != 1 || hs[0].Items[1].Status != "bad" || !strings.Contains(hs[0].Items[1].Checks[0].Note, "stop the VMs") {
		t.Fatalf("hop %+v", hs)
	}
}
