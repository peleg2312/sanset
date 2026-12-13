package topology

import (
	"context"
	"path/filepath"
	"testing"
)

// A host in maintenance mode (or disconnected) has its HBAs logged out on purpose: the HBA and
// one-fabric checks must not raise crit findings for it.
func TestChecksSkipHostsOutOfService(t *testing.T) {
	ctx := context.Background()
	e := smallEstate()
	var lost string
	for _, f := range e.in.Fabric {
		if f.Fabric == "B" && len(f.Logins) > 0 {
			l := f.Logins[len(f.Logins)-1]
			f.Logins = f.Logins[:len(f.Logins)-1]
			for _, x := range e.ex {
				for hn, h := range x.ESX {
					for _, w := range h.PWWNs {
						if w == l.WWPN {
							h.Down = "maintenance"
							x.ESX[hn] = h
							lost = hn
						}
					}
				}
			}
			break
		}
	}
	if lost == "" {
		t.Fatal("no host found")
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(ctx, path, e.ex, e.in); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, id := range []string{"hba_not_logged_in", "host_one_fabric"} {
		fs, err := s.Findings(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if len(fs) != 0 {
			t.Errorf("%s raised for a host in maintenance: %+v", id, fs)
		}
	}
}
