package ontap

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// FC LIF label variants a site's own Harvest template may export (site bug
// 2026-12-09: "netapp not show frontend ports").
func TestLIFsFromLabelVariants(t *testing.T) {
	for _, tc := range []struct {
		name string
		s    metrics.Series
		want LIF
	}{
		{"sanset template", ser(1, "cluster", "c1", "svm", "s1", "lif", "l1", "wwpn", "20:01:00:a0:98:5a:00:40", "home_node", "n1", "home_port", "0e", "state", "up"),
			LIF{Cluster: "c1", SVM: "s1", Name: "l1", WWPN: "20:01:00:a0:98:5a:00:40", HomeNode: "n1", HomePort: "0e", State: "up"}},
		{"vserver and port_address", ser(1, "cluster", "c1", "vserver", "s1", "name", "l1", "port_address", "2001.00a0.985a.0040", "node", "n1", "port", "0e", "status", "UP"),
			LIF{Cluster: "c1", SVM: "s1", Name: "l1", WWPN: "20:01:00:a0:98:5a:00:40", HomeNode: "n1", HomePort: "0e", State: "up"}},
		{"other wwpn label, wwnn ignored", ser(1, "cluster", "c1", "svm", "s1", "lif", "l1", "node_wwnn", "20:00:00:a0:98:5a:00:00", "fc_wwpn", "20:01:00:a0:98:5a:00:40"),
			LIF{Cluster: "c1", SVM: "s1", Name: "l1", WWPN: "20:01:00:a0:98:5a:00:40"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := lifsFrom([]metrics.Series{tc.s})
			if len(got) != 1 || got[0] != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// No FC LIF template in the site's Harvest: the read says so, with the
// LIFs Harvest's default FcpLif perf object names.
func TestLIFNoteOwnHarvest(t *testing.T) {
	vm := &fakeVM{answers: map[string][]metrics.Series{
		"lun_labels":        {ser(1, "cluster", "ntap-11", "svm", "s1", "volume", "v", "lun", "l", "serial_hex", "38304B733030313530303030")},
		"fcp_lif_total_ops": {ser(1, "cluster", "ntap-11", "svm", "svm_san1", "lif", "lif_fc_a1", "node", "ntap-11-01", "port", "0e"), ser(1, "cluster", "ntap-11", "svm", "svm_san1", "lif", "lif_fc_b1", "node", "ntap-11-01", "port", "0f")},
	}}
	inv, err := FromHarvest(context.Background(), vm, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.LIFs) != 0 {
		t.Fatalf("lifs %+v", inv.LIFs)
	}
	for _, w := range []string{"0 FC LIFs with a WWPN", "no fc_lif_labels", "names 2 FC LIFs", "ntap-11 svm_san1/lif_fc_a1 on ntap-11-01 0e"} {
		if !strings.Contains(inv.Read.LIFs, w) {
			t.Errorf("note %q lacks %q", inv.Read.LIFs, w)
		}
	}
}
