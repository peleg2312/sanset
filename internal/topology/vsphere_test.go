package topology

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

func TestESXiRelease(t *testing.T) {
	for _, c := range []struct{ in, rel, build string }{
		{"8.0.3-24022510", "8.0U3", "24022510"},
		{"7.0.3-21424296", "7.0U3", "21424296"},
		{"8.0.0-20513097", "8.0", "20513097"},
		{"ESXi 8.0U3c", "8.0U3c", ""},
		{"8.0U3b", "8.0U3b", ""},
		{"VMware ESXi 7.0.3 build-21424296", "7.0U3", "21424296"},
		{"9.0.0", "9.0", ""},
		{"", "", ""},
	} {
		r, b := ESXiRelease(c.in)
		if r != c.rel || b != c.build {
			t.Errorf("ESXiRelease(%q) = %q, %q; want %q, %q", c.in, r, b, c.rel, c.build)
		}
	}
}

func TestEsxMax(t *testing.T) {
	for _, c := range []struct {
		rel        string
		lim        VSphereLimits
		luns, pths int
		note       bool
	}{
		{"7.0U3", VSphereLimits{}, 1024, 4096, false},
		{"8.0", VSphereLimits{}, 1024, 4096, false},
		{"8.0U3", VSphereLimits{}, 1024, 4096, true},
		{"9.0", VSphereLimits{}, 1024, 4096, true},
		{"8.0U3", VSphereLimits{MaxLUNs: 2048, MaxPaths: 8192}, 2048, 8192, true},
	} {
		l, p, n := esxMax(c.rel, c.lim)
		if l != c.luns || p != c.pths || (n != "") != c.note {
			t.Errorf("esxMax(%q, %+v) = %d, %d, %q", c.rel, c.lim, l, p, n)
		}
	}
	for _, c := range []struct {
		luns  int
		paths *int
		want  string
	}{{100, nil, "ok"}, {871, nil, "near"}, {1025, nil, "over"}, {10, ptrInt(3500), "near"}, {10, ptrInt(4097), "over"}} {
		if got := esxState(c.luns, c.paths, 1024, 4096); got != c.want {
			t.Errorf("esxState(%d, %v) = %s, want %s", c.luns, c.paths, got, c.want)
		}
	}
}

func ptrInt(n int) *int { return &n }

// The build carries vSphere's free space, thin overcommit, VMFS facts, the
// virtual disks and the host's ESXi release; the checks flag what is over
// the configured lines, and a datastore with no vSphere numbers is "not read".
func TestVSphereFacts(t *testing.T) {
	i64 := func(n int64) *int64 { return &n }
	const tb = 1 << 40
	luns := make([]string, 900)
	for i := range luns {
		luns[i] = "naa.6000097000012000000153303030" + string(rune('a'+i/100%26)) + string(rune('a'+i/10%10)) + string(rune('a'+i%10)) + "0"
	}
	mp := make([]kuparashit.PathInfo, len(luns))
	for i := range mp {
		mp[i] = kuparashit.NewPathInfo("VMW_PSP_RR", "VMW_SATP_SYMM", 1, 64, 4, 4, 0, 0)
	}
	ex := []*kuparashit.Export{{VC: "vc-a",
		ESX: map[string]kuparashit.Host{
			"esx1": {PWWNs: []string{"20:00:00:25:b5:00:00:01"}, LUNs: luns, MP: mp, Cluster: "CL", VC: "vc-a", Build: "8.0.3-24022510"},
			"esx2": {PWWNs: []string{"20:00:00:25:b5:00:00:02"}, LUNs: luns[:10], Cluster: "CL", VC: "vc-a", Build: "7.0.3-21424296"},
		},
		VMs: map[string]kuparashit.VM{"db1": {Hostname: "esx1", Datastore: "DS-FULL", VDisks: []kuparashit.VDisk{
			{Unit: "scsi0:0", Datastore: "DS-FULL", SizeKB: 80 << 20, Provision: "thin"},
			{Unit: "scsi1:3", SizeKB: 100 << 20, Provision: "rdm", RDM: luns[5], RDMMode: "physical", BusSharing: "physicalSharing"},
		}}},
		DS: map[string]kuparashit.Datastore{
			"DS-FULL": {NAA: luns[0], Size: 4 * tb, DSFacts: kuparashit.DSFacts{Free: i64(tb / 10), Uncommitted: i64(0), VMFSMajor: 6, VMFSVersion: "6.82", UnmapPriority: "low"}},
			"DS-OC":   {NAA: luns[1], Size: 4 * tb, DSFacts: kuparashit.DSFacts{Free: i64(2 * tb), Uncommitted: i64(5 * tb), VMFSMajor: 5, VMFSVersion: "5.81"}},
			"DS-FILL": {NAA: luns[2], Size: 4 * tb, DSFacts: kuparashit.DSFacts{Free: i64(tb / 2), VMFSMajor: 6, UnmapPriority: "none"}},
			"DS-KUP":  {NAA: luns[3], Size: 4 * tb},
		}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	all, err := s.DSSpaceAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if x := all["vc-a/DS-OC"]; x.Free == nil || *x.Provisioned(4 * tb) != 7*tb {
		t.Errorf("DS-OC: %+v", x)
	}
	if _, ok := all["vc-a/DS-KUP"]; ok {
		t.Error("DS-KUP has no vSphere numbers: want no row (not read)")
	}
	f, err := s.Findings(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, x := range f {
		got[x.Check+" "+x.Object] = true
	}
	for _, want := range []string{"ds_full vc-a/DS-FULL", "ds_filling vc-a/DS-FILL", "ds_overcommit vc-a/DS-OC", "ds_vmfs5 vc-a/DS-OC",
		"ds_unmap_off vc-a/DS-FILL", "esx_config_max_near vc-a/esx1"} {
		if !got[want] {
			t.Errorf("missing finding %s (have %v)", want, got)
		}
	}
	for _, no := range []string{"ds_filling vc-a/DS-FULL", "ds_full vc-a/DS-KUP", "ds_filling vc-a/DS-KUP", "esx_config_max_near vc-a/esx2", "esx_config_max_over vc-a/esx1"} {
		if got[no] {
			t.Errorf("unexpected finding %s", no)
		}
	}
	h, err := s.HostESXiOf(ctx, "vc-a", "esx1")
	if err != nil || h == nil {
		t.Fatal(h, err)
	}
	if h.Release != "8.0U3" || h.Build != "24022510" || h.LUNs != 900 || h.Paths == nil || *h.Paths != 3600 || h.State != "near" {
		t.Errorf("esx1: %+v", h)
	}
	if h2, _ := s.HostESXiOf(ctx, "vc-a", "esx2"); h2 == nil || h2.Paths != nil || h2.State != "ok" {
		t.Errorf("esx2 (no path counts): %+v", h2)
	}
	mix, err := s.ClusterReleases(ctx, "vc-a", "CL")
	if err != nil || len(mix) != 2 {
		t.Fatalf("mix %v %v", mix, err)
	}
	d, read, err := s.VMDisks(ctx, "vc-a", "db1")
	if err != nil || !read || len(d) != 2 || d[1].Unit != "scsi1:3" || d[1].RDMMode != "physical" || d[1].BusSharing != "physicalSharing" {
		t.Errorf("disks %+v %v %v", d, read, err)
	}
	if _, read, _ := s.VMDisks(ctx, "vc-a", "nope"); read {
		t.Error("unknown VM: want not read")
	}
}
