package mds

import (
	"strings"
	"testing"
)

// Link resets, link failures and FEC blocks come out of the counter
// answers already read, under each release's spellings; one counter named
// twice (show interface and counters detailed) counts once.
func TestLinkCounters(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		bodies                       []string
		resets, fails, fecOK, fecBad float64 // -1: not reported
	}{
		{"9.2 counters detailed",
			[]string{`{"TABLE_interface":{"ROW_interface":{"interface":"fc1/1","TABLE_total":{"ROW_total":{"rx_ols":2,"tx_ols":1,"rx_lrr":1,"tx_lrr":0,"rx_nos":0,"tx_nos":3,"link_failures":4,"sync_loss":1,"signal_loss":0,"fec_corrected_blocks":"1200","fec_uncorrected_blocks":"2"}}}}}`},
			7, 5, 1200, 2},
		{"9.4 spellings, typo and windows ignored",
			[]string{`{"TABLE_interface":{"ROW_interface":{"interface":"fc1/1","input_ols":2,"output_lrr_cnt":2,"rx_link_faliures":"3","loss_of_sync":1,"rx_fec_corrected_blks":7,"rx_fec_uncorrected_blks":0,"rx_ols_rate_1hr":99,"fec_corrected_percent":50}}}`},
			4, 4, 7, 0},
		{"same counter in show interface and counters detailed",
			[]string{`{"TABLE_interface":{"ROW_interface":{"interface":"fc1/1","state":"up","rx_ols":5,"rx_link_faliures":2}}}`,
				`{"TABLE_interface":{"ROW_interface":{"interface":"fc1/1","TABLE_total":{"ROW_total":{"input_ols":5,"link_failures":2}}}}}`},
			5, 2, -1, -1},
		{"nothing reported", []string{`{"TABLE_interface":{"ROW_interface":{"interface":"fc1/1","state":"up","rx_bytes":5,"diagnostics":1}}}`}, -1, -1, -1, -1},
	} {
		var bs []any
		for _, b := range tc.bodies {
			bs = append(bs, jsonOf(t, b))
		}
		f := ParseInterfaces(bs...)["fc1/1"]
		if f == nil {
			t.Fatalf("%s: no port", tc.name)
		}
		vals, matched := f.Counters()
		for m, want := range map[string]float64{"sanset_mds_port_link_resets_total": tc.resets, "sanset_mds_port_link_failures_total": tc.fails,
			"sanset_mds_port_fec_corrected_total": tc.fecOK, "sanset_mds_port_fec_uncorrected_total": tc.fecBad} {
			got, ok := vals[m]
			switch {
			case want < 0 && ok:
				t.Errorf("%s: %s = %v, want none", tc.name, m, got)
			case want >= 0 && (!ok || got != want):
				t.Errorf("%s: %s = %v (%v), want %v; keys %s", tc.name, m, got, ok, want, matched[m])
			}
		}
	}
}

// The printed show interface (text mode) names OLS, LRR and NOS per direction.
func TestLinkCountersText(t *testing.T) {
	txt := "fc1/5 is up\n    Port WWN is 20:05:00:3a:9c:00:00:01\n    5 minutes input rate 100 bits/sec, 12 bytes/sec, 0 frames/sec\n" +
		"    1000 frames input, 2000 bytes\n      0 discards, 0 errors\n      0 invalid CRC/FCS, 0 unknown class\n      3 input OLS, 2 LRR, 0 NOS, 0 loop inits\n" +
		"    900 frames output, 1800 bytes\n      0 discards, 0 errors\n      1 output OLS, 0 LRR, 1 NOS, 0 loop inits\n"
	f := ParseInterfaces(ifaceTextRows(txt))["fc1/5"]
	if f == nil {
		t.Fatal("no port from text")
	}
	vals, m := f.Counters()
	if vals["sanset_mds_port_link_resets_total"] != 7 {
		t.Errorf("resets %v (keys %s)", vals["sanset_mds_port_link_resets_total"], m["sanset_mds_port_link_resets_total"])
	}
	if !strings.Contains(m["sanset_mds_port_link_resets_total"], "rx_ols") {
		t.Errorf("matched %q", m["sanset_mds_port_link_resets_total"])
	}
}
