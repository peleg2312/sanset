package api

import (
	"context"
	"encoding/json"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// The demo's NVMe hosts (docs/nvme-paths.md): the WEB-PROD cluster on
// PowerMax over NVMe/TCP, NA-SQL on ONTAP over NVMe/FC. The subsystem list,
// the path rows, a VM page's lanes, a switch going down and the MCP tool.
func TestDemoNVMePaths(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 224, VMs: 3000}) // 14 clusters: every workload
	db := filepath.Join(t.TempDir(), "topology.db")
	st, err := topology.Build(context.Background(), db, e.Exports, e.Inputs)
	if err != nil {
		t.Fatal(err)
	}
	if st.PowerMaxNVMe != 4 || st.ONTAPNSLinked != 2 || st.NVMeCtrls == 0 {
		t.Errorf("stats pmax nvme %d ontap ns %d ctrls %d", st.PowerMaxNVMe, st.ONTAPNSLinked, st.NVMeCtrls)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	s := &Server{Snaps: snaps}
	h := s.Handler()

	var subs []topology.NVMeSubsystem
	if code := get(t, h, "/api/nvme/subsystems", &subs); code != 200 || len(subs) != 2 {
		t.Fatalf("subsystems %d %+v", code, subs)
	}
	byNQN := map[string]topology.NVMeSubsystem{}
	for _, x := range subs {
		byNQN[x.NQN] = x
	}
	na := byNQN[demo.NVMeNANQN]
	if na.Vendor != "netapp" || na.Array != "ntap-01" || na.Namespaces != 2 || na.Optimized == 0 || na.NonOpt == 0 || na.Unlinked != 0 ||
		strings.Join(na.Transports, ",") != "fc" {
		t.Errorf("netapp subsystem %+v", na)
	}
	var pm topology.NVMeSubsystem
	for _, x := range subs {
		if x.Vendor == "powermax" {
			pm = x
		}
	}
	if pm.Array == "" || pm.Namespaces != 4 || pm.Down != 4 || pm.Unlinked != 0 || strings.Join(pm.Transports, ",") != "tcp" {
		t.Errorf("powermax subsystem %+v", pm)
	}

	var prob listResp[topology.NVMeRow]
	if code := get(t, h, "/api/nvme/paths?state=problem&transport=tcp&limit=10", &prob); code != 200 || prob.Total != 4 {
		t.Fatalf("problem rows %d %+v", code, prob)
	}
	host := prob.Rows[0]
	if host.ANA != "inaccessible" || host.Platform != "powermax" || !strings.HasPrefix(host.Address, "10.51.") {
		t.Errorf("problem row %+v", host)
	}

	// A WEB-PROD VM moved onto an NVMe/TCP datastore: one lane, no HBA.
	var vms listResp[topology.VMRow]
	if code := get(t, h, "/api/vms?limit=200&q=web-", &vms); code != 200 {
		t.Fatalf("vms %d", code)
	}
	tcpVM, fcVM := "", ""
	for _, v := range vms.Rows {
		if strings.HasPrefix(v.Datastore, "NVT_") && tcpVM == "" {
			tcpVM = v.VC + "/" + v.Name
		}
	}
	if code := get(t, h, "/api/vms?limit=200&q=na-sql-", &vms); code != 200 {
		t.Fatalf("vms %d", code)
	}
	for _, v := range vms.Rows {
		if strings.HasPrefix(v.Datastore, "NVF_") && fcVM == "" {
			fcVM = v.VC + "/" + v.Name
		}
	}
	if tcpVM == "" || fcVM == "" {
		t.Fatalf("no NVMe VM: tcp %q fc %q", tcpVM, fcVM)
	}
	path := func(ref string) []topology.PathRow {
		vc, name, _ := strings.Cut(ref, "/")
		var d topology.VMDetail
		if code := get(t, h, "/api/vms/"+url.PathEscape(vc)+"/"+url.PathEscape(name), &d); code != 200 {
			t.Fatalf("vm %s: %d", ref, code)
		}
		return d.Paths
	}
	nvmeRows := 0
	for _, r := range path(tcpVM) {
		if len(r.NVMe) == 0 {
			continue
		}
		nvmeRows++
		if r.WWPN != "" || r.Transport != topology.TransportIP || r.Platform != "powermax" || len(r.NVMe) != 2 || r.NVMe[0].Transport != "tcp" {
			t.Errorf("tcp row %+v", r)
		}
	}
	if nvmeRows != 1 {
		t.Errorf("%s: %d NVMe rows", tcpVM, nvmeRows)
	}
	nvmeRows = 0
	for _, r := range path(fcVM) {
		if len(r.NVMe) == 0 {
			continue
		}
		nvmeRows++
		if r.WWPN == "" || r.Transport != topology.TransportFC || r.Platform != "netapp" || r.NVMe[0].Transport != "fc" || len(r.Targets) == 0 {
			t.Errorf("fc row %+v", r)
		}
		opt := 0
		for _, g := range r.Targets {
			if g.ALUA == topology.ALUAOptimized {
				opt++
			}
		}
		if opt == 0 {
			t.Errorf("fc row targets %+v", r.Targets)
		}
	}
	if nvmeRows < 2 {
		t.Errorf("%s: %d NVMe FC rows", fcVM, nvmeRows)
	}

	// A whole fabric down: the NVMe/TCP VM keeps every path.
	snap, err := snaps.Get()
	if err != nil {
		t.Fatal(err)
	}
	im, err := snap.Impact(context.Background(), "fabric", "A")
	if err != nil {
		t.Fatal(err)
	}
	_, tcpName, _ := strings.Cut(tcpVM, "/")
	for _, v := range append(im.LoseAccess, im.LoseRedundancy...) {
		if v.Name == tcpName && v.Devices > 0 && onlyNVT(e, tcpVM) {
			t.Errorf("%s hit by fabric A: %+v", tcpName, v)
		}
	}

	// Search by the subsystem's name in its NQN.
	var hits struct{ Hits []topology.Hit }
	if code := get(t, h, "/api/search?q="+url.QueryEscape(nvmeNASubsys), &hits); code != 200 || len(hits.Hits) == 0 || hits.Hits[0].Kind != "nqn" {
		t.Errorf("search nqn %d %+v", code, hits)
	}

	// The MCP tool.
	for _, tl := range Tools() {
		if tl.Name != "nvme_paths" {
			continue
		}
		out, err := tl.run(context.Background(), s, args{"transport": "fc", "limit": float64(5)})
		b, _ := json.Marshal(out)
		if err != nil || !strings.Contains(string(b), demo.NVMeNANQN) {
			t.Errorf("tool %v %.300s", err, b)
		}
		return
	}
	t.Error("no nvme_paths tool")
}

const nvmeNASubsys = "ss_esx_nvme"

// onlyNVT: the VM's every device is an NVMe/TCP datastore (no RDM, no other datastore).
func onlyNVT(e *demo.Estate, ref string) bool {
	vc, name, _ := strings.Cut(ref, "/")
	for _, x := range e.Exports {
		if x.VC != vc {
			continue
		}
		v := x.VMs[name]
		if len(v.NAAs) > 0 {
			return false
		}
		for _, d := range v.AllDatastores() {
			if !strings.HasPrefix(d, "NVT_") {
				return false
			}
		}
		return true
	}
	return false
}
