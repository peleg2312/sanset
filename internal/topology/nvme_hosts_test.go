package topology

import (
	"context"
	"testing"
)

// esx-a1 has two controllers for every namespace (redundant, a
// non-optimized path still counts); esx-t1 reaches its one namespace through
// one controller only, so it is listed as set up without redundancy.
func TestNVMeHosts(t *testing.T) {
	s, _ := nvmeEstate(t)
	hs, err := s.NVMeHosts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(hs) != 1 {
		t.Fatalf("hosts %+v", hs)
	}
	h := hs[0]
	if h.Host != "esx-t1" || h.VC != "vc-a" || h.Namespaces != 1 || h.OneCtrl != 1 || h.NoCtrl != 0 || h.Lost != 0 || len(h.LostTargets) != 0 ||
		len(h.Transports) != 1 || h.Transports[0] != "tcp" {
		t.Errorf("host %+v", h)
	}
}
