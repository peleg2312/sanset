package topology

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/ocp"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

// Site bug 2026-12-10: PowerFlex VMs read "the host does not see the volume"
// when the export lists a host's devices by naa only (no eui.) or gives the
// eui. id as bare hex. The host is matched to its SDC (control device, name,
// IP) and sees what is mapped to it; bare hex counts as the same device.
func TestPowerFlexHostSeesBySDC(t *testing.T) {
	const sys, vol = "7b2f7c3a3fa1e00f", "4a1b3c2d00000006"
	dev := "eui." + sys + vol
	dir := t.TempDir()
	js := `{"vc":"vc-p","esx":{
  "esx-p1.corp.local":{"pwwns":["20:00:00:25:b5:aa:00:11"],"luns":["naa.60000970000120000001533030303031"],"cluster":"CL","url":"u1"},
  "esx-p2.corp.local":{"pwwns":["20:00:00:25:b5:aa:00:12"],"luns":["naa.60000970000120000001533030303031","` + sys + vol + `"],"cluster":"CL","url":"u2"},
  "10.9.9.3":{"pwwns":["20:00:00:25:b5:aa:00:13"],"luns":["naa.60000970000120000001533030303031","eui.` + sys + `00000000000000c3"],"cluster":"CL","url":"u3"},
  "esx-p4.corp.local":{"pwwns":["20:00:00:25:b5:aa:00:14"],"luns":["naa.60000970000120000001533030303031"],"cluster":"CL","url":"u4"}},
 "vms":{
  "pf1":{"hostname":"esx-p1.corp.local","datastore":"PF-DS","naas":[],"url":"v1"},
  "pf2":{"hostname":"esx-p2.corp.local","datastore":"PF-DS","naas":[],"url":"v2"},
  "pf3":{"hostname":"10.9.9.3","datastore":"PF-DS","naas":[],"url":"v3"},
  "pf4":{"hostname":"esx-p4.corp.local","datastore":"PF-DS","naas":[],"url":"v4"}},
 "ds":{"PF-DS":{"naa":"` + dev + `","cluster":"","size":107374182400,"url":"d1"}}}`
	if err := os.WriteFile(filepath.Join(dir, "vc-p.json"), []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	ex, err := kuparashit.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	pf := &powerflex.Inventory{Name: "pflex-dc1", SystemID: sys, System: "pflex-dc1",
		Pools: []powerflex.Pool{{ID: "p1", Name: "SP"}},
		SDCs: []powerflex.SDC{
			{ID: "a1", Name: "esx-p1", OS: "Esx"},            // short name
			{ID: "a2", Name: "other", OS: "Esx"},             // bare hex on the host
			{ID: "c3", Name: "", IP: "10.0.0.7", OS: "Esx"},  // control device on the host
			{ID: "a4", Name: "", IP: "10.0.0.8", OS: "Esx"}}, // not mapped
		Volumes: []powerflex.Volume{{ID: vol, Name: "ds", PoolID: "p1", SDCs: []string{"a1", "a2", "c3"}}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	st, err := Build(context.Background(), path, ex, Inputs{PowerFlex: []*powerflex.Inventory{pf}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	want := map[string]bool{"pf1": true, "pf2": true, "pf3": true, "pf4": false}
	for vm, sees := range want {
		rows, err := s.VMPath(context.Background(), "vc-p", vm)
		if err != nil || len(rows) == 0 {
			t.Fatalf("%s: %v %d rows", vm, err, len(rows))
		}
		for _, r := range rows {
			if r.WWPN != "" || r.HostSeesLUN != sees {
				t.Errorf("%s: wwpn %q sees %v, want IP lane sees %v", vm, r.WWPN, r.HostSeesLUN, sees)
			}
		}
	}
	var blind int
	if err := s.db.QueryRow(`SELECT count(*) FROM issues WHERE kind = 'path_host_blind'`).Scan(&blind); err != nil || blind != 1 {
		t.Errorf("path_host_blind %d (%v), want 1 (pf4)", blind, err)
	}
	var alias int // the bare-hex spelling is no second, unused LUN
	if err := s.db.QueryRow(`SELECT count(*) FROM luns WHERE naa = ?`, "naa."+sys+vol).Scan(&alias); err != nil || alias != 0 {
		t.Errorf("naa. alias LUNs %d (%v)", alias, err)
	}
	var stray int // the SDC control device is no LUN, in either spelling
	if err := s.db.QueryRow(`SELECT count(*) FROM luns WHERE naa LIKE '%00000000000000c3'`).Scan(&stray); err != nil || stray != 0 {
		t.Errorf("control device LUNs %d (%v)", stray, err)
	}
	sdcs, err := s.ArraySDCs(context.Background(), "pflex-dc1")
	if err != nil || len(sdcs) != 4 {
		t.Fatalf("array SDCs %d (%v), want 4", len(sdcs), err)
	}
	if sdcs[0].ID != "a4" || sdcs[0].Host != "" { // no host matched comes first
		t.Errorf("first SDC %+v, want a4 with no host", sdcs[0])
	}
	for _, x := range sdcs[1:] {
		if x.Host == "" || x.How == "" || x.Volumes != 1 {
			t.Errorf("SDC %+v: want a matched host, how and 1 volume", x)
		}
	}
	if st.PFSDCHostLUNs != 3 { // a1 by short name, c3 by control device, a2 by the volume mapped to it (host p2 lists it in bare hex)
		t.Errorf("sdc host luns %d", st.PFSDCHostLUNs)
	}
}

// A PowerFlex volume with no datastore that an ESXi SDC maps is seen by that
// host: kind "unused", host count 1. Mapped to no ESXi SDC it stays "no_host".
func TestPowerFlexMappedVolumeNotNoHost(t *testing.T) {
	const sys = "7b2f7c3a3fa1e00f"
	dir := t.TempDir()
	js := `{"vc":"vc-p","esx":{"esx-p1.corp.local":{"pwwns":["20:00:00:25:b5:aa:00:11"],"luns":[],"cluster":"CL","url":"u1"}},"vms":{},"ds":{}}`
	if err := os.WriteFile(filepath.Join(dir, "vc-p.json"), []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	ex, err := kuparashit.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	pf := &powerflex.Inventory{Name: "pflex-dc1", SystemID: sys, System: "pflex-dc1",
		Pools: []powerflex.Pool{{ID: "p1", Name: "SP"}},
		SDCs:  []powerflex.SDC{{ID: "a1", Name: "esx-p1", OS: "Esx"}},
		Volumes: []powerflex.Volume{
			{ID: "4a1b3c2d00000001", Name: "mapped", PoolID: "p1", SDCs: []string{"a1"}},
			{ID: "4a1b3c2d00000002", Name: "loose", PoolID: "p1"}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{PowerFlex: []*powerflex.Inventory{pf}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for vol, want := range map[string]struct {
		kind  string
		hosts int
	}{"mapped": {"unused", 1}, "loose": {KindNoHost, 0}} {
		var kind string
		var hosts int
		if err := s.db.QueryRow(`SELECT l.kind, l.host_count FROM luns l JOIN pflex_volumes v ON v.lun_id = l.id WHERE v.name = ?`, vol).Scan(&kind, &hosts); err != nil {
			t.Fatal(vol, err)
		}
		if kind != want.kind || hosts != want.hosts {
			t.Errorf("%s: kind %s hosts %d, want %s %d", vol, kind, hosts, want.kind, want.hosts)
		}
	}
}

// SDC names that only contain the host name ("sdc-esx-p1", "ESX-P2_SDC") match
// that host; a name part two hosts could take matches none.
func TestSDCNameParts(t *testing.T) {
	hosts := map[string]int64{"esx-p1": 1, "short:esx-p1": 1, "esx-p2": 2, "short:esx-p2": 2}
	one := func(k string) (int64, bool) { h, ok := hosts[k]; return h, ok }
	for name, want := range map[string]int64{"sdc-esx-p1": 1, "esx-p2_sdc": 2, "esx-p1.corp.local": 1, "sdc-01": 0, "esx-p1-esx-p2": 0} {
		h, ok := sdcNameParts(name, one)
		if want == 0 && ok || want != 0 && (!ok || h != want) {
			t.Errorf("%s: %d %v, want %d", name, h, ok, want)
		}
	}
}

// SDCs on OpenShift worker nodes: matched by the csi-vxflexos node id (SDC
// GUID), the node name or address; only an SDC nothing fits is "no host".
func TestSDCOnOpenShiftNodes(t *testing.T) {
	x := newOCPNodeIndex([]*ocp.Inventory{{Cluster: "ocp-prod-01", Nodes: []ocp.Node{
		{Name: "worker-01.ocp.corp", Addrs: []string{"10.1.0.11", "worker-01.ocp.corp"}, CSI: map[string]string{"csi-vxflexos.dellemc.com": "3E1C2D4A-0000-1111-2222-333344445555"}},
		{Name: "worker-02.ocp.corp", Addrs: []string{"10.1.0.12"}},
		{Name: "worker-03.ocp.corp", Addrs: []string{"10.1.0.13"}}}}})
	for _, c := range []struct {
		s    powerflex.SDC
		ips  []string
		node string
	}{
		{powerflex.SDC{ID: "1", GUID: "3e1c2d4a-0000-1111-2222-333344445555", Name: "x"}, nil, "worker-01.ocp.corp"},
		{powerflex.SDC{ID: "2", Name: "worker-02"}, nil, "worker-02.ocp.corp"},
		{powerflex.SDC{ID: "3", Name: "sdc3"}, []string{"10.1.0.13"}, "worker-03.ocp.corp"},
		{powerflex.SDC{ID: "4", Name: "other"}, []string{"10.9.9.9"}, ""},
	} {
		v, _, ok := x.match(c.s, c.ips)
		if c.node == "" && ok || c.node != "" && (!ok || v[1] != c.node || v[0] != "ocp-prod-01") {
			t.Errorf("SDC %s: %v %v, want %q", c.s.ID, v, ok, c.node)
		}
	}
}
