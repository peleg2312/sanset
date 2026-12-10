package sim

import (
	"strings"
	"testing"
)

// The inside-the-node series are served everywhere, normal, and each
// ontap-deep-* mode plants its fault on ntap-01-01 / aggr1_01 only.
func TestONTAPDeepFaultModes(t *testing.T) {
	clean := harvestBody(t, New(Small, 1), 0)
	for _, n := range []string{`node_cpu_busy{`, `node_cpu_domain_busy{`, `metric="kahuna"`, `wafl_cp_count{`, `metric="back_to_back_CP"`,
		`wafl_total_cp_util{`, `wafl_cp_phase_times{`, `aggr_disk_busy{`, `aggr_disk_max_busy{`, `fcp_invalid_crc{`, `fcp_link_failure{`, `volume_total_ops{`} {
		if !strings.Contains(clean, n) {
			t.Errorf("clean exporter has no %s", n)
		}
	}
	if strings.Contains(clean, `relationship_status="transferring"`) {
		t.Error("clean exporter has a transfer running")
	}
	for _, c := range []struct{ mode, want string }{
		{FaultONTAPDeepFcpErrors, `fcp_link_failure{cluster="ntap-01",datacenter="sim",node="ntap-01-01",port="0e"} 1`},
		{FaultONTAPDeepSlowDisk, `aggr_disk_max_busy{aggr="aggr1_01",cluster="ntap-01",datacenter="sim",node="ntap-01-01"} 95`},
		{FaultONTAPDeepSnapMirror, `relationship_status="transferring"`},
		{FaultONTAPDeepNeighbour, `} 12000`},
		{FaultONTAPDeepB2B, `wafl_total_cp_util{cluster="ntap-01",datacenter="sim",node="ntap-01-01"} 98`},
		{FaultONTAPDeepDisksBusy, `aggr_disk_max_busy{aggr="aggr1_01",cluster="ntap-01",datacenter="sim",node="ntap-01-01"} 92`},
	} {
		t.Run(c.mode, func(t *testing.T) {
			e := New(Small, 1)
			if err := e.SetFaults(c.mode); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(harvestBody(t, e, 0), c.want) {
				t.Errorf("no %q", c.want)
			}
			if strings.Contains(clean, c.want) {
				t.Errorf("clean has %q", c.want)
			}
		})
	}
}
