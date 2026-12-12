package sim

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/mds"
)

// The link faults show in the samples the MDS collector makes of sansim's
// answers, for each release spelling; DIRL is asked once the switch's
// config copy says DIRL is on, and named on the planted port.
func TestFaultMDSLink(t *testing.T) {
	for _, rel := range []string{"", "9.4", "8.4"} {
		e := New(Small, 1)
		e.MDSReleases = rel
		if err := e.SetFaults(FaultFabLinkReset + "," + FaultFabFECDegrading + "," + FaultFabDIRLActive); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(e.MDS(0))
		col := mdsCollector(t, srv.URL)
		col.Dir = t.TempDir()
		at := time.Now()
		val := func(ss []metrics.Sample, name, port string) (float64, bool) {
			for _, s := range ss {
				if s.Name == name && (port == "" || labelOf(s, "port") == port) {
					return s.Value, true
				}
			}
			return 0, false
		}
		var first, last mds.Result
		_ = first
		dirl := false
		for k := 0; k < 8; k++ {
			r, err := col.Cycle(context.Background(), at.Add(time.Duration(k)*5*time.Minute))
			if err != nil {
				t.Fatalf("%s cycle %d: %v", rel, k, err)
			}
			if k == 0 {
				first = r
			}
			last = r
			if v, ok := val(r.State, "sanset_mds_port_dirl_rate_percent", e.FabLinkFaultPort(FaultFabDIRLActive)); ok && v == 40 {
				dirl = true
			}
		}
		srv.Close()
		if want := rel != "8.4"; dirl != want {
			t.Errorf("%q: DIRL read %v, want %v", rel, dirl, want)
		}
		if _, ok := val(last.State, "sanset_mds_dirl_limited_ports", ""); ok != (rel != "8.4") {
			t.Errorf("%q: DIRL count sample %v", rel, ok)
		}
		other := e.fiUplinkNth(0, 1)
		for _, c := range []struct {
			metric, port string
		}{
			{"sanset_mds_port_link_resets_total", e.FabLinkFaultPort(FaultFabLinkReset)},
			{"sanset_mds_port_fec_corrected_total", e.FabLinkFaultPort(FaultFabFECDegrading)},
			{"sanset_mds_port_fec_uncorrected_total", e.FabLinkFaultPort(FaultFabFECDegrading)},
		} {
			// The counters follow the wall clock: the planted port is far ahead of a healthy one.
			bad, ok1 := val(last.Samples, c.metric, c.port)
			good, ok0 := val(last.Samples, c.metric, other)
			if !ok0 || !ok1 || bad <= 100*good+1 {
				t.Errorf("%q %s: planted %s %v, healthy %s %v (%v %v)", rel, c.metric, c.port, bad, other, good, ok1, ok0)
			}
		}
		if v0, _ := val(first.Samples, "sanset_mds_port_link_resets_total", other); v0 > 4 {
			t.Errorf("%q: resets on a healthy port %v", rel, v0)
		}
		if _, ok := val(first.Samples, "sanset_mds_port_link_failures_total", other); !ok {
			t.Errorf("%q: no link failures series", rel)
		}
	}
}
