package topology

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/ocp"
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
		Views:    []vast.View{{ID: "3", Path: "/s3/ml-data", Name: "ml-data"}, {ID: "4", Path: "/nfs/home", Name: "home"}},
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
	// Search: views and block volumes open their own pages; a VAST LUN says VAST, not PowerFlex.
	for q, want := range map[string]Hit{
		"ml-data": {Kind: "vast_view", Ref: "/o/vast-view?cluster=vast-dc1&view=%2Fs3%2Fml-data", Where: "VAST vast-dc1 · view"},
		"home":    {Kind: "vast_view", Ref: "/o/vast-view?cluster=vast-dc1&view=%2Fnfs%2Fhome", Where: "VAST vast-dc1 · view"},
		"rdm-vol": {Kind: "vast_volume", Ref: "/o/vast-volume?cluster=vast-dc1&volume=rdm-vol", Where: "VAST vast-dc1"},
		plain:     {Kind: "lun", Where: "VAST vast-dc1 · ds-vol"},
	} {
		hits, err := s.Search(ctx, q, 20)
		if err != nil {
			t.Fatal(err)
		}
		ok := false
		for _, h := range hits {
			if h.Kind == want.Kind && (want.Ref == "" || h.Ref == want.Ref) && h.Where == want.Where {
				ok = true
			}
		}
		if !ok {
			t.Errorf("search %q: no %+v in %+v", q, want, hits)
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

// TestVASTPVs: OpenShift PVs of both VAST CSI drivers find their volume,
// quota and view, in every release's shape; a block PV's volume turns
// OpenShift's.
func TestVASTPVs(t *testing.T) {
	inv := &vast.Inventory{Name: "vast-01", Cluster: "vast-dc1", Mapping: "blockmappings",
		Hosts:  []vast.Host{{ID: "h9", Name: "ocp-worker-1"}},
		Views:  []vast.View{{ID: "1", Path: "/k8s"}, {ID: "2", Path: "/k8s/pvc-new"}, {ID: "3", Path: "/blk", Protocols: []string{"BLOCK"}}},
		Quotas: []vast.Quota{{ID: "42", Path: "/k8s/pvc-new", HardBytes: 10 << 30, UsedBytes: 1 << 30}, {ID: "43", Path: "/k8s/pvc-old"}},
		Volumes: []vast.Volume{
			{ID: "7", Name: "ns1/pvc-blk", NGUID: "d7000000000000000000000000000007", View: "/blk", Hosts: []string{"h9"}},
		}}
	oc := &ocp.Inventory{Cluster: "ocp-1", Collected: time.Now(), PVs: []ocp.PV{
		{Name: "pvc-blk", Claim: "ns1/data", Driver: "block.csi.vastdata.com", Handle: "ns1/pvc-blk@vast-dc1", Phase: "Bound",
			VAST: &ocp.VASTRef{Kind: "block", Cluster: "vast-dc1", Volume: "ns1/pvc-blk", NGUID: "d7000000000000000000000000000007"}},
		{Name: "pvc-new", Claim: "ns1/web", Driver: "csi.vastdata.com", Handle: "pvc-new", Phase: "Bound",
			VAST: &ocp.VASTRef{Kind: "file", Path: "/k8s/pvc-new", Volume: "pvc-new", QuotaID: "42", ViewID: "2"}},
		{Name: "pvc-old", Claim: "ns2/logs", Driver: "csi.vastdata.com", Handle: "pvc-old", Phase: "Bound",
			VAST: &ocp.VASTRef{Kind: "file", Path: "/k8s/pvc-old", Volume: "pvc-old"}},
		{Name: "pvc-lost", Claim: "ns2/gone", Driver: "csi.vastdata.com", Handle: "pvc-lost", Phase: "Bound",
			VAST: &ocp.VASTRef{Kind: "file", Path: "/elsewhere/pvc-lost", Volume: "pvc-lost"}},
	}}
	path := filepath.Join(t.TempDir(), "topology.db")
	st, err := Build(context.Background(), path, nil, Inputs{VAST: []*vast.Inventory{inv}, OpenShift: []*ocp.Inventory{oc}})
	if err != nil {
		t.Fatal(err)
	}
	if st.VASTPVs != 4 || st.VASTPVsLinked != 3 {
		t.Errorf("PVs %d linked %d, want 4 and 3", st.VASTPVs, st.VASTPVsLinked)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	rows, _, err := s.ListPVs(ctx, PVFilter{Backend: "vast"}, Page{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]PVRow{}
	for _, r := range rows {
		got[r.PV] = r
	}
	if len(got) != 4 {
		t.Fatalf("%d VAST PVs listed: %+v", len(got), rows)
	}
	if r := got["pvc-blk"]; !r.Linked || r.VAST == nil || r.VAST.Volume != "ns1/pvc-blk" || r.NAA == "" {
		t.Errorf("block PV: %+v %+v", r, r.VAST)
	}
	if r := got["pvc-new"]; !r.Linked || r.VAST.View != "/k8s/pvc-new" || r.VAST.Quota != "/k8s/pvc-new" {
		t.Errorf("2.5 PV: %+v", r.VAST)
	}
	if r := got["pvc-old"]; !r.Linked || r.VAST.View != "/k8s" || r.VAST.Quota != "/k8s/pvc-old" {
		t.Errorf("2.0 PV: %+v", r.VAST)
	}
	if r := got["pvc-lost"]; r.Linked || r.Why == "" {
		t.Errorf("lost PV: %+v", r)
	}
	var kind string
	if err := s.db.QueryRowContext(ctx, `SELECT l.kind FROM vast_volumes x JOIN luns l ON l.id = x.lun_id`).Scan(&kind); err != nil || kind != KindOpenShift {
		t.Errorf("block volume kind %q (%v), want %q", kind, err, KindOpenShift)
	}
	keys, err := s.PVKeys(ctx, PVFilter{Backend: "vast"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"vast-01|v|ns1/pvc-blk": true, "vast-01|p|/k8s/pvc-new": true, "vast-01|p|/k8s": true}
	for _, k := range keys {
		if k.VAST != "" && !want[k.VAST] {
			t.Errorf("key %q", k.VAST)
		}
		delete(want, k.VAST)
	}
	if len(want) > 0 {
		t.Errorf("keys missing: %v", want)
	}
}
