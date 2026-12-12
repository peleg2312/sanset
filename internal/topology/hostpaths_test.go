package topology

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

// TestHostPaths: the host list's path state, by the host page's rules (an HBA
// works when logged in and zoned; a host needs one on each fabric).
func TestHostPaths(t *testing.T) {
	ctx := context.Background()
	e := smallEstate()
	// wwpn -> host name, to pick the hosts to break.
	owner := map[string]string{}
	for _, x := range e.ex {
		for hn, h := range x.ESX {
			for _, w := range h.PWWNs {
				owner[w] = hn
			}
		}
	}
	// esx-r07-15's fault: its fabric B HBA logged out. Another host loses both logins,
	// a third keeps its B login but its zone is gone.
	var oneFab, noPath, unzoned string
	for _, f := range e.in.Fabric {
		if f.Fabric != "B" {
			continue
		}
		var keep []string
		for i := len(f.Logins) - 1; i >= 0; i-- {
			l := f.Logins[i]
			hn, ok := owner[l.WWPN]
			if !ok {
				continue
			}
			switch {
			case oneFab == "":
				oneFab = hn
			case noPath == "" && hn != oneFab:
				noPath = hn
			case unzoned == "" && hn != oneFab && hn != noPath:
				unzoned, keep = hn, append(keep, l.WWPN)
				continue
			default:
				continue
			}
			f.Logins = slices.Delete(f.Logins, i, i+1)
		}
		f.Zones = slices.DeleteFunc(f.Zones, func(z mds.Zone) bool { return slices.Contains(keep, z.Members[0]) })
		break
	}
	for _, f := range e.in.Fabric { // noPath loses its fabric A login too
		if f.Fabric == "A" {
			f.Logins = slices.DeleteFunc(f.Logins, func(l mds.Login) bool { return owner[l.WWPN] == noPath })
		}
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
	state := func(name string) HostPaths {
		rows, _, err := s.ListHostsFilter(ctx, HostFilter{Q: name}, Page{})
		if err != nil || len(rows) == 0 {
			t.Fatalf("%s: %v %v", name, rows, err)
		}
		for _, r := range rows {
			if r.Name == name {
				return r.Paths
			}
		}
		t.Fatalf("%s not listed", name)
		return HostPaths{}
	}
	if p := state(oneFab); p.State != PathsOne || p.LoggedIn != 1 || p.Up != 1 || !slices.Equal(p.Fabrics, []string{"A"}) {
		t.Errorf("fabric B HBA logged out (%s): %+v", oneFab, p)
	}
	// The host page says the same in one line, naming the logged-out HBA.
	for _, r := range []struct{ name, state, want string }{{oneFab, PathsOne, "not logged in"}, {noPath, PathsNone, "not logged in"}, {unzoned, PathsOne, "in no zone"}} {
		rows, _, _ := s.ListHostsFilter(ctx, HostFilter{Q: r.name}, Page{})
		for _, h := range rows {
			if h.Name != r.name {
				continue
			}
			hd, err := s.Host(ctx, h.VC, h.Name)
			if err != nil || hd.Degraded == nil || hd.Degraded.State != r.state || len(hd.Degraded.Down) == 0 || !strings.Contains(hd.Degraded.Line, r.want) {
				t.Errorf("%s degraded: %+v %v", r.name, hd.Degraded, err)
			}
		}
	}
	if p := state(noPath); p.State != PathsNone || p.LoggedIn != 0 || len(p.Fabrics) != 0 {
		t.Errorf("no HBA logged in (%s): %+v", noPath, p)
	}
	if p := state(unzoned); p.State != PathsOne || p.LoggedIn != 2 || p.Up != 1 {
		t.Errorf("fabric B HBA in no zone (%s): %+v", unzoned, p)
	}

	all, total, err := s.ListHostsFilter(ctx, HostFilter{}, Page{Sort: "paths", Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	healthy := all[len(all)-1]
	if p := healthy.Paths; p.State != PathsOK || p.Up != healthy.HBAs || !slices.Equal(p.Fabrics, []string{"A", "B"}) {
		t.Errorf("healthy host %s: %+v (HBAs %d)", healthy.Name, p, healthy.HBAs)
	}
	if all[0].Name != noPath || all[0].Paths.State != PathsNone {
		t.Errorf("paths sort: first %s %+v, want %s", all[0].Name, all[0].Paths, noPath)
	}
	probs, n, err := s.ListHostsFilter(ctx, HostFilter{Paths: "problem"}, Page{Sort: "name"})
	if err != nil || n != 3 || len(probs) != 3 || n >= total {
		t.Errorf("paths=problem: %d of %d %+v %v", n, total, probs, err)
	}

	// No switch polled: the state is not known, not ok.
	e2 := smallEstate()
	e2.in.Fabric = nil
	path2 := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(ctx, path2, e2.ex, e2.in); err != nil {
		t.Fatal(err)
	}
	s2, _ := Open(path2)
	defer s2.Close()
	rows, _, err := s2.ListHostsFilter(ctx, HostFilter{}, Page{Limit: 1})
	if err != nil || len(rows) != 1 || rows[0].Paths.State != PathsUnknown {
		t.Errorf("no fabric data: %+v %v", rows, err)
	}
	if _, n, _ := s2.ListHostsFilter(ctx, HostFilter{Paths: "problem"}, Page{}); n != 0 {
		t.Errorf("no fabric data: %d path problems, want 0", n)
	}
}
