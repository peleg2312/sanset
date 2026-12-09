package sim

import (
	"strings"
	"testing"
)

// The second-pass ONTAP modes change what the fake Harvest exporter serves
// on ntap-01 only.
func TestONTAPPerfFaultModes(t *testing.T) {
	clean := New(Small, 1)
	if clean.Scale.ONTAPClusters < 2 {
		t.Skip("needs two ONTAP clusters")
	}
	cb := harvestBody(t, clean, 0)
	if strings.Contains(cb, `datacenter="sim-b"`) || strings.Contains(cb, `lun_total_ops{cluster="ntap-01",datacenter="sim",lun="/vol/`) {
		t.Fatal("clean exporter already faulted")
	}
	for _, c := range []struct {
		mode      string
		want, not []string
	}{
		{FaultONTAPPerfLUNPath, []string{`lun_total_ops{cluster="ntap-01",datacenter="sim",lun="/vol/vol_san_0000/lun_0000_0",node=`, `vserver="svm_san1"`,
			`lun_labels{cluster="ntap-01",datacenter="sim",lun="lun_0000_0"`}, []string{`lun_total_ops{cluster="ntap-01",datacenter="sim",lun="lun_0000_0"`}},
		{FaultONTAPTwoPollers, []string{`lun_total_ops{cluster="ntap-01",datacenter="sim-b"`, `lun_labels{cluster="ntap-01",datacenter="sim-b"`,
			`volume_size{aggr=`, `ems_events{cluster="ntap-01",datacenter="sim-b"`}, nil},
	} {
		t.Run(c.mode, func(t *testing.T) {
			e := New(Small, 1)
			if err := e.SetFaults(c.mode); err != nil {
				t.Fatal(err)
			}
			body := harvestBody(t, e, 0)
			for _, w := range c.want {
				if !strings.Contains(body, w) {
					t.Errorf("no %q", w)
				}
			}
			for _, n := range c.not {
				if strings.Contains(body, n) {
					t.Errorf("still %q", n)
				}
			}
			if strings.Contains(harvestBody(t, e, 1), `datacenter="sim-b"`) || strings.Contains(harvestBody(t, e, 1), `lun_total_ops{cluster="ntap-02",datacenter="sim",lun="/vol/`) {
				t.Error("cluster 2 changed")
			}
		})
	}
	// Two pollers: each LUN's lun_labels line twice.
	e := New(Small, 1)
	_ = e.SetFaults(FaultONTAPTwoPollers)
	if n := strings.Count(harvestBody(t, e, 0), `lun_labels{`); n != 2*strings.Count(cb, `lun_labels{`) {
		t.Errorf("%d lun_labels lines, clean %d", n, strings.Count(cb, `lun_labels{`))
	}
}
