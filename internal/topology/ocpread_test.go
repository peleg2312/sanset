package topology

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/ocp"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

// A PowerFlex volume mapped nowhere is safe only when every configured
// OpenShift cluster was read, and recently: a cluster not read may have a PV
// on it. The device page's delete check says the same.
func TestOpenShiftPartlyReadIsCheckFirst(t *testing.T) {
	const pfSys = "7b2f7c3a000000aa"
	orphan := "eui." + pfSys + "4a1b000100000009" // mapped to no SDC, no host sees it
	now := time.Now()
	four := []string{"ocp-a", "ocp-b", "ocp-c", "ocp-d"}
	inv := func(at time.Time, names ...string) []*ocp.Inventory {
		var out []*ocp.Inventory
		for _, n := range names {
			out = append(out, &ocp.Inventory{Cluster: n, Collected: at})
		}
		return out
	}
	for _, c := range []struct {
		name     string
		expected []string
		read     []*ocp.Inventory
		safe     bool
		note     string // in the reason and the delete check when not safe
	}{
		{"4 expected, 4 read", four, inv(now, four...), true, ""},
		{"4 expected, 3 read", four, inv(now, "ocp-a", "ocp-b", "ocp-c"), false, "OpenShift cluster ocp-d (not read) was not read"},
		{"4 expected, none read", four, nil, false, "OpenShift clusters ocp-a (not read), ocp-b (not read), ocp-c (not read), ocp-d (not read) were not read"},
		{"one read too long ago", four, append(inv(now, "ocp-a", "ocp-b", "ocp-c"), inv(now.Add(-OCPMaxAge-time.Hour), "ocp-d")...), false, "OpenShift cluster ocp-d (last read"},
		{"none configured, one read (CLI build)", nil, inv(now, "ocp-a"), true, ""},
		{"none configured, none read", nil, nil, false, "SANset reads no OpenShift cluster"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ex := []*kuparashit.Export{{VC: "vc-a",
				ESX: map[string]kuparashit.Host{"esx-a1": {PWWNs: []string{"20:00:00:25:b5:00:00:01"}, Cluster: "CL-A", VC: "vc-a"}},
				VMs: map[string]kuparashit.VM{}, DS: map[string]kuparashit.Datastore{}}}
			pf := &powerflex.Inventory{Name: "pflex-09", SystemID: pfSys, System: "pflex-09", Pools: []powerflex.Pool{{ID: "p1", Name: "SP1"}},
				Volumes: []powerflex.Volume{{ID: "4a1b000100000009", Name: "pf09-orphan", PoolID: "p1", SizeInKb: 1 << 20}}}
			path := filepath.Join(t.TempDir(), "topology.db")
			in := Inputs{PowerFlex: []*powerflex.Inventory{pf}, OpenShift: c.read, OCPExpected: c.expected}
			if _, err := Build(context.Background(), path, ex, in); err != nil {
				t.Fatal(err)
			}
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			ctx := context.Background()
			rc, err := s.Reclaim(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var it *ReclaimItem
			for i := range rc.Items {
				if rc.Items[i].Name == "pf09-orphan" {
					it = &rc.Items[i]
				}
			}
			if it == nil {
				t.Fatalf("orphan volume not in reclaim: %+v", rc.Items)
			}
			if it.Safe != c.safe || !strings.Contains(it.Reason, c.note) {
				t.Errorf("reclaim safe %v reason %q, want safe %v with %q", it.Safe, it.Reason, c.safe, c.note)
			}
			l, err := s.LUN(ctx, orphan)
			if err != nil || l == nil {
				t.Fatalf("LUN %v %v", l, err)
			}
			wantVerdict := "safe_to_unmask"
			if !c.safe {
				wantVerdict = "check_first"
			}
			if l.Delete.Verdict != wantVerdict || (c.note != "" && !strings.Contains(strings.Join(append(l.Delete.Hold, l.Delete.Reason), " "), c.note)) {
				t.Errorf("delete check %+v, want %s with %q", l.Delete, wantVerdict, c.note)
			}
		})
	}
}
