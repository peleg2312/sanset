package topology

import (
	"strings"
	"testing"
)

// TestDegradedOf: the one-line reason a host already runs with a path down.
// An HBA whose login is not known (switch unread, NPV through a UCS FI) is
// never called down, and a host the list calls ok or unknown gets no line.
func TestDegradedOf(t *testing.T) {
	a1 := HBAPathState{Hop: HBAHop{WWPN: "wa1", Fabric: "A", Switch: "mds-a-01", Port: "fc1/5", Zones: 1}, LoggedIn: true, Up: true}
	a2 := HBAPathState{Hop: HBAHop{WWPN: "wa2", Fabric: "A", Switch: "mds-a-01", Port: "fc1/6", Zones: 1}, LoggedIn: true, Up: true}
	bOut := HBAPathState{Hop: HBAHop{WWPN: "wb1", FISide: "B", UCSDomain: "ucs-dc1"}}
	bUnk := HBAPathState{Hop: HBAHop{WWPN: "wb1", FISide: "B", LoginUnknown: "NPV login through the FI"}, Unknown: true}
	bNoZone := HBAPathState{Hop: HBAHop{WWPN: "wb2", Fabric: "B", Switch: "mds-b-01", Port: "fc2/1"}, LoggedIn: true}
	bTgt := HBAPathState{Hop: HBAHop{WWPN: "wb3", Fabric: "B", Switch: "mds-b-01", Port: "fc2/2", Zones: 2}, LoggedIn: true}
	b1 := HBAPathState{Hop: HBAHop{WWPN: "wb4", Fabric: "B", Switch: "mds-b-01", Zones: 1}, LoggedIn: true, Up: true}
	aOut := HBAPathState{Hop: HBAHop{WWPN: "wa9", FISide: "A"}}
	for _, c := range []struct {
		name  string
		p     HostPaths
		hbas  []HBAPathState
		nil_  bool
		line  []string // substrings of the line
		down  int
		first DownHBA
	}{
		{name: "ok", p: HostPaths{State: PathsOK, Fabrics: []string{"A", "B"}}, hbas: []HBAPathState{a1, b1}, nil_: true},
		{name: "unknown login: not degraded", p: HostPaths{State: PathsUnknown, Fabrics: []string{"A"}}, hbas: []HBAPathState{a1, bUnk}, nil_: true},
		{name: "no fabric data", p: HostPaths{State: PathsUnknown}, nil_: true},
		{name: "fabric B HBA logged out", p: HostPaths{State: PathsOne, Fabrics: []string{"A"}}, hbas: []HBAPathState{a1, a2, bOut},
			line: []string{"Already on one fabric (A)", "fabric B HBA wb1 not logged in", "One more failure on fabric A"}, down: 1,
			first: DownHBA{WWPN: "wb1", Fabric: "B", Why: "not logged in", UCSDomain: "ucs-dc1", FISide: "B"}},
		{name: "fabric B HBA in no zone", p: HostPaths{State: PathsOne, Fabrics: []string{"A"}}, hbas: []HBAPathState{a1, bNoZone},
			line: []string{"fabric B HBA wb2 in no zone"}, down: 1, first: DownHBA{WWPN: "wb2", Fabric: "B", Why: "in no zone", Switch: "mds-b-01", Port: "fc2/1"}},
		{name: "fabric B array ports down", p: HostPaths{State: PathsOne, Fabrics: []string{"A"}}, hbas: []HBAPathState{a1, bTgt},
			line: []string{"fabric B HBA wb3 array ports down"}, down: 1},
		{name: "one fabric, named from the list alone", p: HostPaths{State: PathsOne, Fabrics: []string{"B"}},
			line: []string{"Already on one fabric (B): no working HBA on the other fabric"}},
		{name: "one fabric: the lost fabric's HBAs first", p: HostPaths{State: PathsOne, Fabrics: []string{"B"}}, hbas: []HBAPathState{aOut, b1, bNoZone},
			line: []string{"(B): fabric A HBA wa9 not logged in."}, down: 2},
		{name: "no path", p: HostPaths{State: PathsNone}, hbas: []HBAPathState{aOut, bOut},
			line: []string{"No working storage path: fabric A HBA wa9 not logged in, fabric B HBA wb1 not logged in."}, down: 2},
		{name: "no path, unknown HBA not named", p: HostPaths{State: PathsNone}, hbas: []HBAPathState{aOut, bUnk},
			line: []string{"No working storage path: fabric A HBA wa9 not logged in."}, down: 1},
		{name: "both fabrics, an HBA down", p: HostPaths{State: PathsDegraded, Fabrics: []string{"A", "B"}}, hbas: []HBAPathState{a1, aOut, b1},
			line: []string{"both fabrics still work", "fabric A HBA wa9 not logged in"}, down: 1},
		{name: "many down", p: HostPaths{State: PathsNone}, hbas: []HBAPathState{aOut, bOut, bNoZone, bTgt},
			line: []string{"2 more HBAs down"}, down: 4},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := DegradedOf(c.p, c.hbas)
			if c.nil_ {
				if d != nil {
					t.Fatalf("want nil, got %+v", d)
				}
				return
			}
			if d == nil {
				t.Fatal("nil")
			}
			if d.State != c.p.State || len(d.Down) != c.down {
				t.Errorf("state %s down %+v, want %s %d", d.State, d.Down, c.p.State, c.down)
			}
			for _, s := range c.line {
				if !strings.Contains(d.Line, s) {
					t.Errorf("line %q lacks %q", d.Line, s)
				}
			}
			if c.first.WWPN != "" && (len(d.Down) == 0 || d.Down[0] != c.first) {
				t.Errorf("first down %+v, want %+v", d.Down, c.first)
			}
		})
	}
}
