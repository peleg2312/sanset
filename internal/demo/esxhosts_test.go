package demo

import (
	"testing"
)

// The demo answers the host page's Aria queries: path counts for every
// host, one in 97 with fewer active; HBAs and LUNs for the asked host.
func TestESXSeries(t *testing.T) {
	e := Build(Scale{VCenters: 2, Hosts: 200, VMs: 1000})
	m := &Metrics{E: e}
	paths, _ := m.esxSeries("sanset_esx_paths", "sanset_esx_paths")
	active, _ := m.esxSeries("sanset_esx_paths_active", "sanset_esx_paths_active")
	if len(paths) == 0 || len(paths) != len(active) {
		t.Fatalf("%d paths, %d active series", len(paths), len(active))
	}
	inactive := 0
	for i := range paths {
		if active[i].f(0) < paths[i].f(0) {
			inactive++
		}
	}
	if inactive == 0 {
		t.Error("no host with fewer active paths")
	}
	host := paths[0].labels["host"]
	hba, _ := m.esxSeries("sanset_esx_hba_read_latency_ms", `sanset_esx_hba_read_latency_ms{vc="x",host="`+host+`"}`)
	lun, _ := m.esxSeries("sanset_esx_lun_kernel_latency_ms", `sanset_esx_lun_kernel_latency_ms{vc="x",host="`+host+`"}`)
	if len(hba) == 0 || hba[0].labels["wwpn"] == "" || len(lun) == 0 {
		t.Errorf("host %s: %d HBA, %d LUN series", host, len(hba), len(lun))
	}
	if none, _ := m.esxSeries("sanset_esx_hba_read_latency_ms", "sanset_esx_hba_read_latency_ms"); len(none) != 0 {
		t.Error("HBA series without a host asked")
	}
}
