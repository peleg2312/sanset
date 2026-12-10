package sim

import (
	"context"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"
)

// A release that names the show interface key differently, or refuses its
// JSON, gives the same ports and counters as one that does not.
func TestFaultMDSIface(t *testing.T) {
	read := func(fault string, sw int) (ports []string, samples int, textMode bool) {
		e := New(Small, 1)
		if fault != "" {
			if err := e.SetFaults(fault); err != nil {
				t.Fatal(err)
			}
		}
		srv := httptest.NewServer(e.MDS(sw))
		defer srv.Close()
		col := mdsCollector(t, srv.URL)
		r, err := col.Cycle(context.Background(), time.Now())
		if err != nil || r.Inventory == nil {
			t.Fatalf("%s switch %d: err %v reason %q", fault, sw, err, r.Pull.Reason)
		}
		for _, p := range r.Inventory.Ports {
			ports = append(ports, p.Name+" "+p.State+" "+p.Mode)
		}
		sort.Strings(ports)
		for _, s := range r.Samples {
			if strings.HasPrefix(s.Name, "sanset_mds_port_") {
				samples++
			}
		}
		// The next cycle asks no JSON for show interface on a text switch.
		r, err = col.Cycle(context.Background(), time.Now().Add(5*time.Minute))
		if err != nil || r.Pull.Objects != len(ports) {
			t.Fatalf("%s switch %d second cycle: err %v ports %d", fault, sw, err, r.Pull.Objects)
		}
		return ports, samples, strings.Contains(r.Pull.Reason, "text")
	}
	for _, tc := range []struct {
		fault string
		sw    int
	}{{FaultMDSIfaceKeys, 1}, {FaultMDSIfaceText, 2}} {
		want, wantN, _ := read("", tc.sw)
		got, gotN, _ := read(tc.fault, tc.sw)
		if strings.Join(got, ",") != strings.Join(want, ",") || gotN < wantN-2*len(want) || len(got) == 0 {
			t.Errorf("%s: ports %v samples %d, want %v samples ~%d", tc.fault, got, gotN, want, wantN)
		}
	}
}
