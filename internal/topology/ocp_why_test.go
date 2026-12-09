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
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// A PV whose device is not linked says why: array not read, device not on
// a read array, PowerFlex system not read, handle unreadable. A configured
// cluster with no inventory is listed as unread on the page's summary.
func TestPVWhyNotLinked(t *testing.T) {
	ex := []*kuparashit.Export{{VC: "vc-a", ESX: map[string]kuparashit.Host{}, VMs: map[string]kuparashit.VM{}, DS: map[string]kuparashit.Datastore{}}}
	pm := &unisphere.Inventory{Source: "u4p-1", Arrays: []unisphere.ArrayInventory{{Array: "000120000001", Volumes: []unisphere.Volume{
		{ID: "00001", NAA: ocp.PowerMaxNAA("000120000001", "00001"), SizeBytes: 1 << 30, SGs: []string{"SG_OCP"}},
	}}}}
	pf := &powerflex.Inventory{Name: "pflex-dc1", SystemID: "7b2f7c3a3fa1e00f", System: "pflex-dc1", Pools: []powerflex.Pool{{ID: "p1", Name: "SP1"}},
		Volumes: []powerflex.Volume{{ID: "4a1b3c2d00000006", Name: "v6", PoolID: "p1", SizeInKb: 1 << 20}}}
	pv := func(name, driver, handle string) ocp.PV {
		p := ocp.PV{Name: name, Claim: "ns/" + name, Driver: driver, Handle: handle, Phase: "Bound"}
		ocp.Resolve(&p, nil)
		return p
	}
	inv := &ocp.Inventory{Cluster: "ocp-a", Collected: time.Now(), PVs: []ocp.PV{
		pv("linked", "csi-powermax.dellemc.com", "csi-x-000120000001-00001"),
		pv("gone-dev", "csi-powermax.dellemc.com", "csi-x-000120000001-00002"),
		pv("other-array", "csi-powermax.dellemc.com", "csi-x-000120009999-00001"),
		pv("bad-handle", "csi-powermax.dellemc.com", "weird"),
		pv("pf-linked", "csi-vxflexos.dellemc.com", "7b2f7c3a3fa1e00f-4a1b3c2d00000006"),
		pv("pf-other-sys", "csi-vxflexos.dellemc.com", "1111222233334444-4a1b3c2d00000006"),
		pv("pf-gone", "csi-vxflexos.dellemc.com", "7b2f7c3a3fa1e00f-4a1b3c2d000000ff"),
		pv("nfs", "nfs.csi.k8s.io", "x"),
	}}
	path := filepath.Join(t.TempDir(), "topology.db")
	in := Inputs{PowerMax: []*unisphere.Inventory{pm}, PowerFlex: []*powerflex.Inventory{pf}, OpenShift: []*ocp.Inventory{inv}, OCPExpected: []string{"ocp-a", "ocp-b"}}
	if _, err := Build(context.Background(), path, ex, in); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	rows, _, err := s.ListPVs(ctx, PVFilter{}, Page{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"linked": "", "pf-linked": "", "nfs": "",
		"gone-dev":     "device 00002 is not on array 000120000001",
		"other-array":  "array 000120009999 is not read by SANset",
		"bad-handle":   "volume handle not in a form SANset reads",
		"pf-other-sys": "PowerFlex system 1111222233334444 is not read by SANset",
		"pf-gone":      "volume 4a1b3c2d000000ff is not on PowerFlex system 7b2f7c3a3fa1e00f",
	}
	for _, r := range rows {
		w, ok := want[r.PV]
		if !ok {
			continue
		}
		if (w == "") != (r.Why == "") || !strings.Contains(r.Why, w) {
			t.Errorf("%s (linked %v, backend %s): why %q, want %q", r.PV, r.Linked, r.Backend, r.Why, w)
		}
	}
	sum, err := s.OpenShift(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Unread) != 1 || sum.Unread[0].Name != "ocp-b" || sum.Unread[0].Why != "not read" {
		t.Errorf("unread %+v", sum.Unread)
	}
}

// A cluster whose pods were never readable: its Bound PVs are not "no pod".
func TestPodsUnreadNotNoPods(t *testing.T) {
	ex := []*kuparashit.Export{{VC: "vc-a", ESX: map[string]kuparashit.Host{}, VMs: map[string]kuparashit.VM{}, DS: map[string]kuparashit.Datastore{}}}
	inv := &ocp.Inventory{Cluster: "ocp-a", Collected: time.Now(), PodsUnread: true, PVs: []ocp.PV{
		{Name: "b", Claim: "ns/b", Phase: "Bound"}, {Name: "r", Claim: "ns/r", Phase: "Released"}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{OpenShift: []*ocp.Inventory{inv}}); err != nil {
		t.Fatal(err)
	}
	s, _ := Open(path)
	defer s.Close()
	sum, err := s.OpenShift(context.Background())
	if err != nil || len(sum.Clusters) != 1 || sum.Clusters[0].NoPods != 0 {
		t.Fatalf("%+v %v", sum, err)
	}
	rows, _, _ := s.ListPVs(context.Background(), PVFilter{Health: "nopods"}, Page{Limit: 10})
	if len(rows) != 0 {
		t.Errorf("nopods %+v", rows)
	}
}
