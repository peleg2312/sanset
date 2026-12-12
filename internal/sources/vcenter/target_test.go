package vcenter

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sim"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

func TestTargetNumber(t *testing.T) {
	for _, tc := range []struct {
		key, name string
		want      int32
	}{
		{"key-vim.host.MultipathInfo.Path-vmhba2:C0:T1:L5", "fc.2000001b32a1b2c3:2100001b32a1b2c3-fc.50000973000300a1:50000973000300a1-naa.60000970000197600123533030303141", 1},
		{"key-vim.host.MultipathInfo.Path-vmhba64:C2:T17:L255", "", 17},
		{"", "vmhba3:C0:T0:L12", 0},               // older ESXi: the runtime name is the name
		{"vmhba2:C0:T:L5", "vmhbaX:C0:T1:L1", -1}, // unreadable
		{"key-vim.host.MultipathInfo.Path-vmhba2:C0:T3", "", -1},
		{"key-vim.host.MultipathInfo.Path-sas.5000c500a1b2c3d4-naa.5000", "", -1},
		{"", "", -1},
	} {
		if got := targetNumber(tc.key, tc.name); got != tc.want {
			t.Errorf("targetNumber(%q, %q) = %d, want %d", tc.key, tc.name, got, tc.want)
		}
	}
}

// The export writes each HBA-to-array-port pair's T once ("target"), a
// pair with none (iSCSI, an unreadable key) without the field.
func TestExportTarget(t *testing.T) {
	h := &Host{MOID: "host-1", Name: "esx01", Conn: "connected",
		HBAs: []HBA{{Key: "key-vim.host.FibreChannelHba-vmhba2", Device: "vmhba2", PWWN: "20:00:00:25:b5:00:00:01", NWWN: "20:00:00:25:b5:00:00:00"}},
		LUNs: []LUN{{Key: "k1", Canonical: "naa.60000970000197600123533030303141"}, {Key: "k2", Canonical: "naa.60000970000197600123533030303142"}},
		MP: []MPLun{
			{LUNKey: "k1", Paths: []Path{
				{PathEnds: &PathEnds{State: "active", Adapter: "key-vim.host.FibreChannelHba-vmhba2", TargetWWPN: "50:00:09:73:00:30:00:01", Target: 0}},
				{PathEnds: &PathEnds{State: "dead", Adapter: "key-vim.host.FibreChannelHba-vmhba2", TargetWWPN: "50:00:09:73:00:30:00:02", Target: 1}}}},
			{LUNKey: "k2", Paths: []Path{
				{PathEnds: &PathEnds{State: "active", Adapter: "key-vim.host.FibreChannelHba-vmhba2", TargetWWPN: "50:00:09:73:00:30:00:02", Target: 1}},
				{PathEnds: &PathEnds{State: "active", Adapter: "key-vim.host.FibreChannelHba-vmhba2", TargetWWPN: "50:00:09:73:00:30:00:03", Target: -1}}}},
		}}
	inv := &Inventory{Hosts: map[string]*Host{"host-1": h}, VMs: map[string]*VM{}, DS: map[string]*Datastore{}}
	b, err := Export(inv, "vc01", "", "")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		ESX map[string]struct {
			FCPaths []kuparashit.ITNexus `json:"fc_paths"`
		} `json:"esx"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	fp := doc.ESX["esx01"].FCPaths
	if len(fp) != 3 {
		t.Fatalf("%d pairs: %s", len(fp), b)
	}
	want := map[string]int{"50:00:09:73:00:30:00:01": 0, "50:00:09:73:00:30:00:02": 1, "50:00:09:73:00:30:00:03": -1}
	for _, n := range fp {
		w := want[n.TargetWWPN]
		switch {
		case w < 0 && n.Target != nil:
			t.Errorf("%s: target %d, want none", n.TargetWWPN, *n.Target)
		case w >= 0 && (n.Target == nil || *n.Target != w):
			t.Errorf("%s: target %v, want %d", n.TargetWWPN, n.Target, w)
		}
	}
}

// Against the fake vCenter: every FC pair of every host carries its T, and
// on one HBA each T names one array port.
func TestFakeTargets(t *testing.T) {
	e := sim.New(sim.Small, 1)
	srv := httptest.NewTLSServer(e.VCenter(0))
	defer srv.Close()
	cl, err := New(simSource(t, "vc-a", srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(cl)
	col.Dir = t.TempDir()
	ctx := context.Background()
	defer col.Close(ctx)
	if _, err := col.Cycle(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	ex, err := (&kuparashit.Loader{}).Load(col.Dir)
	if err != nil || len(ex) != 1 {
		t.Fatal(ex, err)
	}
	pairs := 0
	for name, h := range ex[0].ESX {
		byT := map[string]string{}
		for _, n := range h.ITs {
			if n.Target == nil {
				t.Fatalf("%s: pair %s-%s without T", name, n.HBA, n.TargetWWPN)
			}
			k := n.HBA + ":T" + strconv.Itoa(*n.Target)
			if w, ok := byT[k]; ok && w != n.TargetWWPN {
				t.Fatalf("%s: %s names %s and %s", name, k, w, n.TargetWWPN)
			}
			byT[k] = n.TargetWWPN
			pairs++
		}
	}
	if pairs == 0 {
		t.Fatal("no FC pairs")
	}
}
