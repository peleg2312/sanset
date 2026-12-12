package gameday

import "testing"

// A load rule laid on top (Plus) must never add to an I/O-weighted latency:
// the SRP page read 5201 ms in a practice view when it did.
func TestLatencyMetric(t *testing.T) {
	for m, want := range map[string]bool{
		"sanset_powermax_storage_group_read_response_time": true,
		"sanset_powerflex_sds_disk_write_latency_ms":       true,
		"sanset_powermax_storage_group_host_ios":           false,
		"sanset_powermax_storage_group_host_mbs":           false,
	} {
		if got := latencyMetric(m); got != want {
			t.Errorf("%s: got %v, want %v", m, got, want)
		}
	}
}
