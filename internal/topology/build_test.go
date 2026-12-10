package topology

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

const pfx = "naa.600009700001200000015330303030"

func buildFixture(t testing.TB) (*Snapshot, Stats) {
	t.Helper()
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	st, err := Build(context.Background(), path, ex, Inputs{})
	if err != nil {
		t.Fatal(err)
	}
	sum, err := os.ReadFile(path + ".sha256")
	if err != nil || !strings.HasPrefix(string(sum), st.SHA256) {
		t.Fatalf("checksum file %q, %v", sum, err)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Error("temp file left behind")
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, st
}

func TestBuildCounts(t *testing.T) {
	_, st := buildFixture(t)
	want := Stats{VCenters: 2, Hosts: 3, HBAs: 4, VMs: 5, Datastores: 3, LUNs: 5, HostLUNs: 7}
	got := st
	got.Duration, got.SHA256, got.Paths, got.Issues, got.ChangesTook = 0, "", 0, 0, 0
	if got != want {
		t.Errorf("stats %+v\nwant  %+v", got, want)
	}
}

func TestVMPath(t *testing.T) {
	s, _ := buildFixture(t)
	ctx := context.Background()
	tests := []struct {
		vc, vm    string
		rows      int
		blindRows int
	}{
		{"vc-a", "db01", 4, 0},  // datastore + RDM, x2 HBAs
		{"vc-a", "app01", 2, 0}, // datastore only
		{"vc-a", "ghost", 2, 1}, // RDM nobody sees: one HBA on esx-a2
		{"vc-b", "app01", 1, 0}, // same VM name in another vCenter stays separate
		{"vc-a", "nope", 0, 0},
	}
	for _, tc := range tests {
		rows, err := s.VMPath(ctx, tc.vc, tc.vm)
		if err != nil {
			t.Fatal(err)
		}
		blind := 0
		for _, r := range rows {
			if !r.HostSeesLUN {
				blind++
			}
		}
		if len(rows) != tc.rows || blind != tc.blindRows {
			t.Errorf("%s/%s: %d rows (%d blind), want %d (%d)", tc.vc, tc.vm, len(rows), blind, tc.rows, tc.blindRows)
		}
	}
}

func TestLUNUsers(t *testing.T) {
	s, _ := buildFixture(t)
	kind, vms, err := s.LUNUsers(context.Background(), pfx+"31")
	if err != nil {
		t.Fatal(err)
	}
	if kind != "datastore" || len(vms) != 5 {
		t.Errorf("kind %s vms %v", kind, vms)
	}
	kind, vms, _ = s.LUNUsers(context.Background(), pfx+"ff")
	if kind != "unused" || len(vms) != 0 {
		t.Errorf("orphan: kind %s vms %v", kind, vms)
	}
}

func TestSearchAndIssues(t *testing.T) {
	s, _ := buildFixture(t)
	ctx := context.Background()
	tests := []struct {
		q        string
		wantKind string
		min      int
	}{
		{"esx-a", "host", 2},
		{"20:00:00:25:b5:aa:00:01", "host", 1},
		{"db0", "vm", 1},
		{pfx + "ff", "lun", 1},
	}
	for _, tc := range tests {
		hits, err := s.Search(ctx, tc.q, 10)
		if err != nil {
			t.Fatalf("%q: %v", tc.q, err)
		}
		n := 0
		for _, h := range hits {
			if h.Kind == tc.wantKind {
				n++
			}
		}
		if n < tc.min {
			t.Errorf("%q: %d %s hits in %v", tc.q, n, tc.wantKind, hits)
		}
	}
	// A host's name is also in its VMs' search text: the host itself comes first.
	if hits, err := s.Search(ctx, "esx-a1", 10); err != nil || len(hits) < 2 || hits[0].Kind != "host" || hits[0].Name != "esx-a1" {
		t.Errorf("esx-a1: %v %v", hits, err)
	}
	issues, err := s.IssueCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"path_host_blind": 2, "lun_conflict": 1, "rdm_no_hosts": 1}
	for k, v := range want {
		if issues[k] != v {
			t.Errorf("issue %s: %d, want %d (all: %v)", k, issues[k], v, issues)
		}
	}
}

// TestBuildAtScale builds a snapshot the size of the real estate.
// Skipped with -short; CI runs it once without the race detector.
func TestBuildAtScale(t *testing.T) {
	if testing.Short() {
		t.Skip("scale test")
	}
	ex := synthEstate(14, 2540, 36180, 83330)
	path := filepath.Join(t.TempDir(), "topology.db")
	st, err := Build(context.Background(), path, ex, Inputs{Fabric: synthFabric(ex), PowerMax: synthPowerMax(ex), ONTAP: synthONTAP()})
	if err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(path)
	t.Logf("built %+v, file %.1f MiB", st, float64(fi.Size())/(1<<20))
	if st.Issues != 0 {
		t.Errorf("%d issues in a clean synthetic estate", st.Issues)
	}
	if st.Duration > 3*time.Minute {
		t.Errorf("build took %v, budget 3m", st.Duration)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	// The incident element index (elements.go), once per snapshot on every api replica.
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	t0 := time.Now()
	idx, err := s.ElementIndex(ctx)
	if err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	runtime.ReadMemStats(&m1)
	t.Logf("element index: %v, %d elements, %.0f MiB live", time.Since(t0).Round(time.Millisecond), len(idx.names), float64(m1.HeapAlloc-m0.HeapAlloc)/(1<<20))
	if d := time.Since(t0); d > 30*time.Second {
		t.Errorf("element index took %v, budget 30s", d)
	}
	t1 := time.Now()
	vms, _, _ := idx.Blast([]string{"fabric:A"})
	t.Logf("blast of fabric A: %d VMs in %v; path of a VM's host: %v", len(vms), time.Since(t1).Round(time.Millisecond), idx.Path("host:"+vms[0].VC+"/"+vms[0].Host))
	runtime.KeepAlive(idx)
	t0 = time.Now()
	// A name, a prefix of every device, the bare hex of every device, a
	// storage group, a device id on every array, an array, a switch port,
	// a WWPN without colons, and NetApp names (24k LUNs).
	waitSearchIndex(t, s) // built in the background on Open; steady-state search times
	for _, q := range []string{"vm-1234", "naa.6000", "6000097", "SG_0042", "0002A", "000120000007", "mds-a1 fc9/1",
		"500009730000", "svm_san1", "vol_san_0001", "lun_0001", "ntap-07", "0"} {
		t0 := time.Now()
		hits, err := s.Search(ctx, q, 20)
		if err != nil {
			t.Fatal(err)
		}
		if d := time.Since(t0); d > 100*time.Millisecond {
			t.Errorf("search %q took %v, target < 100ms", q, d)
		} else {
			t.Logf("search %q: %d hits, %v", q, len(hits), d)
		}
		if len(hits) == 0 && q != "0" && q != "vm-1234" {
			t.Errorf("search %q found nothing", q)
		}
	}
	for _, tc := range []struct {
		name string
		f    VMFilter
		p    Page
	}{
		{"vm page 1 by name", VMFilter{}, Page{Limit: 50}},
		{"vm page 400 by cluster", VMFilter{}, Page{Limit: 50, Offset: 20000, Sort: "cluster"}},
		{"vms with problems", VMFilter{Problems: true}, Page{Limit: 50}},
		{"vm prefix", VMFilter{Q: "vm-07-001"}, Page{Limit: 50}},
	} {
		t0 = time.Now()
		if _, _, err := s.ListVMs(ctx, tc.f, tc.p); err != nil {
			t.Fatal(err)
		}
		if d := time.Since(t0); d > 150*time.Millisecond {
			t.Errorf("%s took %v, target < 150ms", tc.name, d)
		} else {
			t.Logf("%s: %v", tc.name, d)
		}
	}
	t0 = time.Now()
	if _, _, err := s.ListLUNs(ctx, LUNFilter{Kind: "unused"}, Page{Limit: 50, Sort: "-hosts"}); err != nil {
		t.Fatal(err)
	}
	t.Logf("lun page: %v", time.Since(t0))
	for _, f := range []LUNFilter{{Q: "SG_0042"}, {Q: "000120000003"}, {Q: "naa.60000970"}, {Array: "000120000003"}, {Array: "ntap-07"}, {Array: "ntap-07", Q: "svm_san2/vol_san_0100/"}, {VC: "vc-03"}, {VC: "vc-03", Kind: "datastore"}} {
		t0 = time.Now()
		if _, n, err := s.ListLUNs(ctx, f, Page{Limit: 50}); err != nil || n == 0 {
			t.Fatalf("lun list %+v: %d %v", f, n, err)
		}
		if d := time.Since(t0); d > 150*time.Millisecond {
			t.Errorf("lun list %+v took %v, target < 150ms", f, d)
		} else {
			t.Logf("lun list %+v: %v", f, d)
		}
	}
	t0 = time.Now()
	if _, err := s.VM(ctx, "vc-03", "vm-03-00042"); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(t0); d > 300*time.Millisecond {
		t.Errorf("vm page took %v, target < 300ms", d)
	} else {
		t.Logf("vm page: %v", d)
	}
	t0 = time.Now()
	rows, err := s.VMPath(ctx, "vc-03", "vm-03-00042")
	if err != nil || len(rows) == 0 {
		t.Fatalf("vm path: %d rows, %v", len(rows), err)
	}
	if d := time.Since(t0); d > 50*time.Millisecond {
		t.Errorf("vm path took %v", d)
	}
	if rows[0].Switch == "" || len(rows[0].Targets) != 2 {
		t.Errorf("vm path has no fabric hop: %+v", rows[0])
	}
	t0 = time.Now()
	rc, err := s.Reclaim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("reclaim: %d items, %d risks, %v", len(rc.Items), len(rc.Risks), time.Since(t0))
	if d := time.Since(t0); d > 10*time.Second {
		t.Errorf("reclaim took %v", d)
	}
	for _, r := range rc.Risks {
		if r.Kind == "single_fabric" && r.Count != 0 {
			t.Errorf("dual-fabric estate has %d single-fabric VMs", r.Count)
		}
	}
	for _, tc := range [][2]string{{"switch", "mds-a1"}, {"fabric", "B"}, {"port", "mds-a1/fc1/1"}, {"arrayport", "50:00:09:73:00:00:00:00"}} {
		t0 = time.Now()
		im, err := s.Impact(ctx, tc[0], tc[1])
		if err != nil {
			t.Fatal(err)
		}
		d := time.Since(t0)
		t.Logf("impact %s %s: %d lose access, %d lose redundancy, %v", tc[0], tc[1], len(im.LoseAccess), len(im.LoseRedundancy), d)
		if d > 2*time.Second {
			t.Errorf("impact %v took %v", tc, d)
		}
		if tc[0] == "fabric" && (len(im.LoseAccess) != 0 || len(im.LoseRedundancy) == 0) {
			t.Errorf("a dual-fabric estate lost access when fabric B went down: %d", len(im.LoseAccess))
		}
	}
}

// synthONTAP is Harvest's view of 18 ONTAP clusters: ~24k LUNs in ~8k volumes.
func synthONTAP() *ontap.Inventory {
	inv := &ontap.Inventory{}
	for c := 0; c < 18; c++ {
		cl := fmt.Sprintf("ntap-%02d", c+1)
		for v := 0; v < 450; v++ {
			svm, vol := fmt.Sprintf("svm_san%d", 1+v%3), fmt.Sprintf("vol_san_%04d", v)
			inv.Volumes = append(inv.Volumes, ontap.Volume{Cluster: cl, SVM: svm, Name: vol, Aggr: fmt.Sprintf("aggr1_%02d", v%4+1), SizeBytes: 4 << 40})
			for l := 0; l < 3; l++ {
				inv.LUNs = append(inv.LUNs, ontap.LUN{Cluster: cl, SVM: svm, Volume: vol, Name: fmt.Sprintf("lun_%04d_%d", v, l),
					SerialHex: fmt.Sprintf("%x", fmt.Sprintf("80Kv%02d%06d", c, v*3+l)), SizeBytes: 1 << 40})
			}
		}
	}
	return inv
}

// synthFabric logs every host HBA in to one of 12 switches (6 per fabric,
// alternating by HBA) and puts it in a single-initiator zone with two of 192
// array ports, like the real estate's ~6,260 ports in 2 fabrics.
// synthPowerMax puts every LUN the hosts see on 24 arrays behind 5 Unisphere
// servers, 20 devices per storage group.
func synthPowerMax(ex []*kuparashit.Export) []*unisphere.Inventory {
	seen := map[string]bool{}
	var naas []string
	for _, e := range ex {
		for _, name := range sortedKeys(e.ESX) {
			for _, n := range e.ESX[name].LUNs {
				if !seen[n] {
					seen[n] = true
					naas = append(naas, n)
				}
			}
		}
	}
	invs := make([]*unisphere.Inventory, 5)
	for i := range invs {
		invs[i] = &unisphere.Inventory{Source: fmt.Sprintf("u4p-%d", i+1)}
		for a := i; a < 24; a += 5 {
			invs[i].Arrays = append(invs[i].Arrays, unisphere.ArrayInventory{Array: fmt.Sprintf("0001200000%02d", a)})
		}
	}
	for n, naa := range naas {
		a := n % 24
		arr := &invs[a%5].Arrays[a/5]
		arr.Volumes = append(arr.Volumes, unisphere.Volume{ID: fmt.Sprintf("%05X", n), NAA: naa, SizeBytes: 1 << 40,
			SGs: []string{fmt.Sprintf("SG_%04d", n/20)}})
	}
	return invs
}

func synthFabric(ex []*kuparashit.Export) []*mds.Inventory {
	var fab []*mds.Inventory
	for i := 0; i < 12; i++ {
		f := "A"
		if i >= 6 {
			f = "B"
		}
		fab = append(fab, &mds.Inventory{Switch: fmt.Sprintf("mds-%s%d", strings.ToLower(f), i%6+1), Fabric: f, ZonesRead: true})
	}
	arrayPort := func(n int) string { return fmt.Sprintf("50:00:09:73:00:00:%02x:%02x", n/256, n%256) }
	for n := 0; n < 192; n++ {
		sw := fab[(n%2)*6+n%6]
		port := fmt.Sprintf("fc9/%d", n/12+1)
		sw.Logins = append(sw.Logins, mds.Login{Port: port, VSAN: 10, WWPN: arrayPort(n)})
		sw.Logins[len(sw.Logins)-1].VSAN = map[string]int{"A": 10, "B": 20}[sw.Fabric] // each fabric its own VSAN, as its zones (a zone does not join another VSAN)
		sw.Ports = append(sw.Ports, mds.Port{Name: port, VSAN: 10, State: "up"})
	}
	h := 0
	for _, e := range ex {
		for _, name := range sortedKeys(e.ESX) {
			for j, p := range e.ESX[name].PWWNs {
				sw := fab[(j%2)*6+h%6]
				port := fmt.Sprintf("fc%d/%d", h%8+1, h/8%48+1)
				sw.Logins = append(sw.Logins, mds.Login{Port: port, VSAN: 10 + 10*(j%2), WWPN: p})
				t0 := (h*2 + j) % 96 * 2
				sw.Zones = append(sw.Zones, mds.Zone{VSAN: 10 + 10*(j%2), Name: "z_" + p, Members: []string{p, arrayPort(t0), arrayPort(t0 + 1)}})
			}
			h++
		}
	}
	return fab
}

// synthEstate makes exports shaped like the real estate: clusters of 16 hosts
// sharing their datastores, a few RDMs, and some orphans.
func synthEstate(vcs, hosts, vms, luns int) []*kuparashit.Export {
	const perCluster = 16
	lunsPerCluster := luns * perCluster / hosts
	naa := func(i int) string { return fmt.Sprintf("naa.6000097000012000%016x", i) }
	var out []*kuparashit.Export
	lunSeq := 0
	for v := 0; v < vcs; v++ {
		vc := fmt.Sprintf("vc-%02d", v)
		e := &kuparashit.Export{VC: vc, ESX: map[string]kuparashit.Host{}, VMs: map[string]kuparashit.VM{}, DS: map[string]kuparashit.Datastore{}}
		nh, nv := hosts/vcs, vms/vcs
		var hostNames []string
		for c := 0; c*perCluster < nh; c++ {
			var clusterLUNs []string
			for i := 0; i < lunsPerCluster; i++ {
				clusterLUNs = append(clusterLUNs, naa(lunSeq))
				lunSeq++
			}
			// 70% datastores, rest RDM or orphan.
			nds := lunsPerCluster * 7 / 10
			for i := 0; i < nds; i++ {
				name := fmt.Sprintf("ds-%02d-%03d-%03d", v, c, i)
				e.DS[name] = kuparashit.Datastore{NAA: clusterLUNs[i], Size: 1 << 40}
			}
			for h := 0; h < perCluster && c*perCluster+h < nh; h++ {
				name := fmt.Sprintf("esx-%02d-%03d-%02d", v, c, h)
				e.ESX[name] = kuparashit.Host{
					PWWNs:   []string{fmt.Sprintf("20:00:00:25:b5:%02x:%02x:%02x", v, c, h*2), fmt.Sprintf("20:00:00:25:b5:%02x:%02x:%02x", v, c, h*2+1)},
					LUNs:    clusterLUNs,
					Cluster: fmt.Sprintf("cl-%02d-%03d", v, c), FI: "fi-a", VC: vc,
				}
				hostNames = append(hostNames, name)
			}
		}
		for i := 0; i < nv; i++ {
			// Place the VM on a datastore its host's cluster actually sees.
			host := hostNames[i%len(hostNames)]
			c := (i % len(hostNames)) / perCluster
			vm := kuparashit.VM{Hostname: host, Datastore: fmt.Sprintf("ds-%02d-%03d-%03d", v, c, i%(lunsPerCluster*7/10))}
			if i%50 == 0 { // 2% have an RDM
				host := e.ESX[vm.Hostname]
				vm.NAAs = []string{host.LUNs[len(host.LUNs)-1-(i/50)%10]}
			}
			e.VMs[fmt.Sprintf("vm-%02d-%05d", v, i)] = vm
		}
		out = append(out, e)
	}
	return out
}

// The stored counts must match what the list pages used to compute per row.
func TestStoredCounts(t *testing.T) {
	s, _ := buildFixture(t)
	for _, q := range []string{
		"SELECT count(*) FROM luns l WHERE l.vm_count != (SELECT count(DISTINCT p.vm_id) FROM vm_paths p WHERE p.lun_id = l.id)",
		"SELECT count(*) FROM vms v WHERE v.rdm_count != (SELECT count(*) FROM vm_rdms r WHERE r.vm_id = v.id)",
		"SELECT count(*) FROM vms v WHERE v.path_count != (SELECT count(*) FROM vm_paths p WHERE p.vm_id = v.id)",
		`SELECT count(*) FROM vms v WHERE v.problem != (v.host_id IS NULL OR COALESCE(v.fabrics, 0) = 1
  OR EXISTS (SELECT 1 FROM vm_paths p WHERE p.vm_id = v.id AND p.host_sees_lun = 0))`,
		"SELECT count(*) FROM hosts h WHERE h.lun_count != (SELECT count(*) FROM host_luns hl WHERE hl.host_id = h.id)",
		"SELECT 1 - (count(*) > 0) FROM luns WHERE vm_count > 0", // the fixture has used LUNs: the check above is not vacuous
	} {
		var n int
		if err := s.db.QueryRow(q).Scan(&n); err != nil || n != 0 {
			t.Errorf("%d rows, %v: %s", n, err, q)
		}
	}
}
