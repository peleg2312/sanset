package topology

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/vast"
)

// TestVASTLink: ESXi lists a VAST volume as eui.<NGUID>, sometimes with the
// NGUID byte-swapped (RFC 4122 order) or in upper case. Every form links;
// a volume no host lists is "no host" when VAST maps it nowhere, "not
// known" when it is mapped to a host SANset does not see.
func TestVASTLink(t *testing.T) {
	const (
		plain   = "d1112233445566778899aabbccddeeff"
		swapped = "d2223344556677889900aabbccddeeff"
		sw      = "443322d2" + "6655" + "8877" + "9900aabbccddeeff" // as the host prints it
	)
	e, err := kuparashit.Parse([]byte(`{"vc":"vc-a",
 "esx":{"esx1":{"pwwns":["20:00:00:25:b5:00:00:01"],"luns":["eui.`+plain+`","EUI.`+sw+`"],"cluster":"CL"}},
 "vms":{"app1":{"hostname":"esx1","datastore":"VAST-DS","naas":["EUI.`+sw+`"]}},
 "ds":{"VAST-DS":{"naa":"eui.`+plain+`","size":1000}}}`), "vc-a")
	if err != nil {
		t.Fatal(err)
	}
	inv := &vast.Inventory{Name: "vast-01", Cluster: "vast-dc1", Mapping: "blockmappings",
		Capacity: vast.Capacity{PhysicalBytes: 1 << 40, PhysicalUsedBytes: 1 << 39},
		CNodes:   []vast.Node{{ID: "1", Name: "cn-1", State: "ACTIVE"}, {ID: "2", Name: "cn-2", State: "FAILED"}},
		Hosts:    []vast.Host{{ID: "h1", Name: "esx1"}, {ID: "h2", Name: "ocp-worker-1"}},
		Volumes: []vast.Volume{
			{ID: "1", Name: "ds-vol", NGUID: plain, SizeBytes: 1000, Hosts: []string{"h1"}},
			{ID: "2", Name: "rdm-vol", NGUID: swapped, SizeBytes: 500, Hosts: []string{"h1"}},
			{ID: "3", Name: "spare", NGUID: "d3000000000000000000000000000003", SizeBytes: 10},
			{ID: "4", Name: "linux", NGUID: "d4000000000000000000000000000004", SizeBytes: 10, Hosts: []string{"h2"}},
		}}
	path := filepath.Join(t.TempDir(), "topology.db")
	st, err := Build(context.Background(), path, []*kuparashit.Export{e}, Inputs{VAST: []*vast.Inventory{inv}})
	if err != nil {
		t.Fatal(err)
	}
	if st.VASTVolumes != 4 || st.VASTLinked != 2 {
		t.Errorf("volumes %d linked %d, want 4 and 2", st.VASTVolumes, st.VASTLinked)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	for dev, want := range map[string]string{"eui." + plain: "ds-vol", "eui." + sw: "rdm-vol"} {
		d, err := s.LUN(ctx, dev)
		if err != nil || d == nil || d.VAST == nil {
			t.Fatalf("%s: %v %+v", dev, err, d)
		}
		if d.VAST.Name != want || d.VAST.Cluster != "vast-dc1" || d.VAST.Source != "vast-01" {
			t.Errorf("%s: %+v, want %s", dev, d.VAST, want)
		}
	}
	for key, kind := range map[string]string{"spare": KindNoHost, "linux": KindNoNAA} {
		var got string
		if err := s.db.QueryRowContext(ctx, `SELECT l.kind FROM vast_volumes x JOIN luns l ON l.id = x.lun_id WHERE x.name = ?`, key).Scan(&got); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if got != kind {
			t.Errorf("%s kind %q, want %q", key, got, kind)
		}
	}
	arr, err := s.ArrayInventory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range arr {
		if a.Platform == PlatVAST {
			found = true
		}
	}
	if !found {
		t.Errorf("no VAST array in %+v", arr)
	}
}
