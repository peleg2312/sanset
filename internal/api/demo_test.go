package api

import (
	"context"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestDemoEstate runs the metric-backed endpoints against a small demo estate (the same
// generator the screenshots use) with its fake VictoriaMetrics, and checks the answers
// match the faults the demo plants.
func TestDemoEstate(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	// No stored baselines: the live 28-day normals (before the collector's first run).
	dm := &demo.Metrics{E: e, NoBaselines: true}
	vm := httptest.NewServer(dm)
	defer vm.Close()
	col := httptest.NewServer(&demo.OnDemand{M: dm})
	defer col.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}, CollectorURL: col.URL}
	h := srv.Handler()

	var est Estate
	if code := get(t, h, "/api/estate", &est); code != 200 {
		t.Fatalf("estate: %d", code)
	}
	// The planted saturated front end leads: its array, with SG_ORA_PROD among the slow groups behind it.
	if est.SlowTotal == 0 || len(est.Causes) == 0 || est.Causes[0].Kind != "director" || !slices.Contains(est.Causes[0].Members, "SG_ORA_PROD") {
		t.Fatalf("estate: %d slow, causes %+v", est.SlowTotal, est.Causes)
	}
	for _, g := range est.Groups {
		if *g.Now < lim().SlowMs {
			t.Errorf("group %s counted slow at %.1f ms", g.Name, *g.Now)
		}
	}

	var luns struct {
		Rows  []topology.LUNRow
		Total int
	}
	if get(t, h, "/api/luns?slow=1&limit=500", &luns); luns.Total == 0 {
		t.Fatal("no devices in slow groups")
	}
	slow := map[string]bool{}
	for _, g := range est.Groups {
		slow[g.Array+"/"+g.Name] = true
	}
	if r := luns.Rows[0]; r.Group != est.Groups[0].Name {
		t.Errorf("slowest group first: got %s, want %s", r.Group, est.Groups[0].Name)
	}
	var dev DeviceHealth
	if code := get(t, h, "/api/luns/"+luns.Rows[0].NAA+"/health", &dev); code != 200 || len(dev.Groups) == 0 || *dev.Groups[0].Now < lim().SlowMs || len(dev.Paths) == 0 || len(dev.VMs) == 0 {
		t.Errorf("device health: %d %+v", code, dev)
	}
	// The datastore's VMs together (Aria) and each VM's read side, for the LUN page's Load block.
	if vl := dev.VMsLoad; vl == nil || vl.ReadIOPS == nil || vl.WriteIOPS == nil || vl.ReadBps == nil || vl.WriteBps == nil || dev.VMs[0].ReadIOPS == nil || dev.VMs[0].ReadBps == nil {
		t.Errorf("device health: VMs' load missing: %+v", dev.VMsLoad)
	}
	var stats map[string]VMStat
	g := luns.Rows[0].Array + "/" + luns.Rows[0].Group
	if get(t, h, "/api/groupstats?g="+g, &stats); stats[g].Write == nil || len(stats[g].Spark) < 40 {
		t.Errorf("groupstats: %+v", stats)
	}

	// The VM list sorts by latency on the server, across every VM, and pages that order.
	var vms struct {
		Rows  []topology.VMRow
		Total int
	}
	if code := get(t, h, "/api/vms?sort=-lat&limit=100", &vms); code != 200 || vms.Total < 2400 || len(vms.Rows) != 100 {
		t.Fatalf("vms by latency: %d, %d rows of %d", code, len(vms.Rows), vms.Total)
	}
	if vms.Rows[0].Name != est.Slow[0].Name {
		t.Errorf("slowest VM first: got %s, want %s", vms.Rows[0].Name, est.Slow[0].Name)
	}
	var lat map[string]VMStat
	names := ""
	for _, r := range vms.Rows[:40] {
		names += "&vm=" + r.Name
	}
	get(t, h, "/api/vmstats?"+names[1:], &lat)
	// Average and max (loadmax.go): the demo's Aria keeps peaks, so every VM with IOPS has a peak above it.
	maxed := 0
	for _, st := range lat {
		if st.IOPS != nil && st.IOPSMax != nil {
			maxed++
			if *st.IOPSMax < *st.IOPS || st.IOPSMaxKind != maxPeak || st.BpsMax == nil || st.BpsMaxKind != maxPeak {
				t.Errorf("VM max: IOPS %.0f max %.0f (%s), MB/s max %v (%s)", *st.IOPS, *st.IOPSMax, st.IOPSMaxKind, st.BpsMax, st.BpsMaxKind)
				break
			}
		}
	}
	if maxed == 0 {
		t.Error("no VM has an IOPS max")
	}
	var byMax struct {
		Rows  []topology.VMRow
		Total int
	}
	get(t, h, "/api/vms?sort=-iopsmax&limit=5", &byMax)
	if len(byMax.Rows) == 0 {
		t.Error("sort by IOPS max lists nothing")
	}
	var lunsByMax struct {
		Rows  []topology.LUNRow
		Total int
	}
	get(t, h, "/api/luns?sort=-iopsmax&limit=40", &lunsByMax)
	if len(lunsByMax.Rows) == 0 {
		t.Error("LUN sort by IOPS max lists nothing")
	}
	finer := false // a NetApp LUN's max sits above its average (Harvest samples finer than 5 minutes)
	for _, r := range lunsByMax.Rows {
		var ld LunLoad
		get(t, h, "/api/luns/"+r.NAA+"/load?range=6h", &ld)
		if ld.MaxKind == maxArray && ld.Max["iops"] > *ld.IOPS.Now && len(ld.Series["iops_max"]) > 0 {
			finer = true
			break
		}
	}
	if !finer {
		t.Error("no NetApp LUN page shows a max above its average")
	}
	for i := 1; i < 40; i++ {
		a, b := lat[vms.Rows[i-1].Name].Write, lat[vms.Rows[i].Name].Write
		if a != nil && b != nil && *a < *b {
			t.Fatalf("row %d: %.2f ms after %.2f ms", i, *b, *a)
		}
	}
	var next struct {
		Rows  []topology.VMRow
		Total int
	}
	get(t, h, "/api/vms?sort=-lat&offset=100&limit=100", &next)
	seen := map[string]bool{}
	for _, r := range append(vms.Rows, next.Rows...) {
		if seen[r.VC+"/"+r.Name] {
			t.Fatalf("%s on two pages", r.Name)
		}
		seen[r.VC+"/"+r.Name] = true
	}
	var asc struct {
		Rows  []topology.VMRow
		Total int
	}
	get(t, h, "/api/vms?sort=lat&limit=5&vc="+vms.Rows[0].VC, &asc)
	if asc.Total == 0 || asc.Total >= vms.Total || asc.Rows[0].Name == vms.Rows[0].Name {
		t.Errorf("ascending in one vCenter: %d rows, first %+v", asc.Total, asc.Rows)
	}
	var iops struct {
		Rows  []topology.VMRow
		Total int
	}
	if code := get(t, h, "/api/vms?sort=-iops&rdm=1&limit=5", &iops); code != 200 || len(iops.Rows) == 0 || iops.Rows[0].RDMs == 0 {
		t.Errorf("busiest VMs with RDMs: %d %+v", code, iops.Rows)
	}
	// LUNs sort by their storage group's latency or IOPS across every device, and by size.
	var byLat struct {
		Rows  []topology.LUNRow
		Total int
	}
	if code := get(t, h, "/api/luns?sort=-lat&limit=50", &byLat); code != 200 || len(byLat.Rows) == 0 {
		t.Fatalf("luns by latency: %d", code)
	}
	if r := byLat.Rows[0]; r.Array+"/"+r.Group != est.Groups[0].Array+"/"+est.Groups[0].Name {
		t.Errorf("slowest group's device first: got %s/%s, want %s/%s", r.Array, r.Group, est.Groups[0].Array, est.Groups[0].Name)
	}
	var page2 struct{ Rows []topology.LUNRow }
	get(t, h, "/api/luns?sort=-lat&offset=50&limit=50", &page2)
	for _, a := range byLat.Rows {
		for _, b := range page2.Rows {
			if a.NAA == b.NAA {
				t.Fatalf("%s on two pages", a.NAA)
			}
		}
	}
	var bySize struct{ Rows []topology.LUNRow }
	get(t, h, "/api/luns?sort=-size&limit=20", &bySize)
	for i := 1; i < len(bySize.Rows); i++ {
		if bySize.Rows[i].SizeBytes > bySize.Rows[i-1].SizeBytes {
			t.Fatalf("size order broken at row %d", i)
		}
	}
	var slowIOPS struct {
		Rows  []topology.LUNRow
		Total int
	}
	get(t, h, "/api/luns?sort=-iops&limit=5", &bySize) // an unfiltered list must not answer for the slow one
	if code := get(t, h, "/api/luns?slow=1&sort=-iops&limit=500", &slowIOPS); code != 200 || slowIOPS.Total != luns.Total {
		t.Errorf("slow devices by IOPS: %d, %d of %d", code, slowIOPS.Total, luns.Total)
	}

	var cl []topology.Cluster
	if get(t, h, "/api/clusters", &cl); len(cl) == 0 || cl[0].Hosts == 0 {
		t.Errorf("clusters: %+v", cl)
	}

	var fab FabricHealth
	if code := get(t, h, "/api/fabric/health", &fab); code != 200 || len(fab.Sides) != 2 || len(fab.Maps) == 0 {
		t.Fatalf("fabric health: %d %+v", code, fab.Sides)
	}
	// Home asks for the counts only: no port maps, the same counts.
	var slim FabricHealth
	if code := get(t, h, "/api/fabric/health?maps=0", &slim); code != 200 || len(slim.Maps) != 0 || slim.PortsSeen != fab.PortsSeen ||
		len(slim.MapCounts) != len(fab.MapCounts) || fmt.Sprint(slim.ProblemCounts) != fmt.Sprint(fab.ProblemCounts) {
		t.Errorf("fabric health maps=0: %d maps %d, ports %d/%d, counts %v/%v", code, len(slim.Maps), slim.PortsSeen, fab.PortsSeen, slim.ProblemCounts, fab.ProblemCounts)
	}
	errs := 0
	for _, p := range fab.Problems {
		if p.State == portErrors {
			errs++
		}
	}
	if errs == 0 {
		t.Error("the demo's CRC ports are not reported")
	}
	flap := 0
	for _, p := range fab.Problems {
		if p.State == portFlap && p.DownPolls == 5 && p.Cause == "Flapping: down 5 of last 12 polls" {
			flap++
		}
	}
	if flap != 1 || fab.ProblemCounts[portFlap] != 1 {
		t.Errorf("flapping ports: %d listed, %d counted; want the fault host's A port", flap, fab.ProblemCounts[portFlap])
	}
	if fab.Symmetry.HBAsNotLoggedIn != 1 {
		t.Errorf("logged-out HBAs: %d, want 1", fab.Symmetry.HBAsNotLoggedIn)
	}

	// esx-r07-15 has its fabric B HBA logged out: taking fabric A down must cut its VMs off,
	// not count the dead B lane as the path that survives.
	var hosts struct {
		Rows  []topology.HostListRow
		Total int
	}
	get(t, h, "/api/hosts?q=esx-r07-15", &hosts)
	if len(hosts.Rows) != 1 {
		t.Fatalf("fault host: %+v", hosts.Rows)
	}
	hr := hosts.Rows[0]
	// The host list shows it on one fabric, first among the path problems.
	if p := hr.Paths; p.State != topology.PathsOne || len(p.Fabrics) != 1 || p.Fabrics[0] != "A" || p.LoggedIn != hr.HBAs-1 {
		t.Errorf("fault host paths %+v (HBAs %d)", p, hr.HBAs)
	}
	get(t, h, "/api/hosts?q=esx-r07-15&paths=problem", &hosts)
	if hosts.Total != 1 {
		t.Errorf("fault host not in the path problems filter: %d", hosts.Total)
	}
	get(t, h, "/api/hosts?paths=problem&sort=paths&limit=500", &hosts)
	if hosts.Total == 0 || slices.ContainsFunc(hosts.Rows, func(r topology.HostListRow) bool { return r.Paths.State == topology.PathsOK }) {
		t.Errorf("path problems: %d, rows %+v", hosts.Total, hosts.Rows)
	}
	var hd topology.HostDetail
	if get(t, h, "/api/hosts/"+hr.VC+"/"+hr.Name, &hd); hd.UsedLUNs == 0 || hd.SeenLUNs != hd.UsedLUNs || len(hd.VMList) == 0 {
		t.Errorf("host detail: used %d seen %d vms %d", hd.UsedLUNs, hd.SeenLUNs, len(hd.VMList))
	}
	// The host page and its VMs' pages say it is already on one fabric, naming the logged-out B HBA.
	if d := hd.Degraded; d == nil || d.State != topology.PathsOne || !strings.Contains(d.Line, "Already on one fabric (A): fabric B HBA") || !strings.Contains(d.Line, "not logged in") {
		t.Errorf("fault host degraded: %+v", hd.Degraded)
	}
	if len(hd.VMList) > 0 {
		var vd topology.VMDetail
		if get(t, h, "/api/vms/"+hr.VC+"/"+hd.VMList[0].Name, &vd); vd.HostDegraded == nil || vd.HostDegraded.Line != hd.Degraded.Line {
			t.Errorf("fault host VM: host degraded %+v", vd.HostDegraded)
		}
	}
	// Its VMs' diagnosis names the flapping HBA next to the missing path.
	if len(hd.VMList) > 0 {
		var fd Diagnosis
		get(t, h, "/api/vms/"+hr.VC+"/"+hd.VMList[0].Name+"/diagnosis", &fd)
		also := strings.Join(fd.Verdict.Also, " | ")
		if len(fd.Flapping) != 1 || !strings.Contains(also, "is flapping: down 5 of last 12 polls") || fd.PathsDown == 0 {
			t.Errorf("fault host VM: flapping %v, also %q", fd.Flapping, also)
		}
	}
	tp, _ := snaps.Get()
	im, err := tp.Impact(context.Background(), "fabric", "A")
	if err != nil {
		t.Fatal(err)
	}
	lost := 0
	for _, v := range im.LoseAccess {
		if v.Host == "esx-r07-15" {
			lost++
		} else if !strings.HasPrefix(v.Name, "legacy") {
			t.Errorf("%s on %s loses access on fabric A", v.Name, v.Host)
		}
	}
	if lost == 0 {
		t.Errorf("fabric A down: no VM on esx-r07-15 loses access (%d lose access, %d redundancy)", len(im.LoseAccess), len(im.LoseRedundancy))
	}

	// SAN flows: analytics on three switches per fabric; the slow storage
	// group's flows lose their time in the array, slow-drain hosts in the fabric.
	var fl flowsResp
	if code := get(t, h, "/api/flows?limit=500", &fl); code != 200 || fl.Total == 0 || len(fl.Scatter) <= fl.Off || fl.OffArray == 0 || fl.Off <= fl.OffArray {
		t.Fatalf("flows: %d total %d off %d array %d errors %v", code, fl.Total, fl.Off, fl.OffArray, fl.Errors)
	}
	on := 0
	for _, sw := range fl.Switches {
		if sw.Available {
			on++
		}
	}
	if on != 6 {
		t.Errorf("switches with analytics: %d, want 6", on)
	}
	f := fl.Rows[0]
	if f.Initiator.Host == "" || f.Target.WWPN == "" || f.Verdict != "array" || len(f.Trend) == 0 {
		t.Errorf("first flow: %+v", f)
	}
	var itl struct{ Rows []ITLRow }
	if code := get(t, h, fmt.Sprintf("/api/flows/luns?switch=%s&fabric=%s&side=%s&port=%s&vsan=%d&initiator=%s", f.Switch, f.Fabric, f.Side, f.Port, f.VSAN, f.Initiator.FCID), &itl); code != 200 || len(itl.Rows) == 0 || itl.Rows[0].TargetEnd.WWPN == "" {
		t.Errorf("flow LUNs: %d %+v", code, itl.Rows)
	}
	var dl DeviceLatency
	if code := get(t, h, "/api/luns/"+luns.Rows[0].NAA+"/device-latency", &dl); code != 200 || len(dl.Points) < 10 || dl.Points[len(dl.Points)-1].Values["WriteResponseTime"] < lim().SlowMs {
		t.Errorf("device latency: %d %+v", code, dl)
	}

	// Optics: the bit-error case's optic is under its warning level, and the
	// healthy ones are left out unless asked for.
	var op opticsResp
	if code := get(t, h, "/api/fabric/optics", &op); code != 200 || op.Total == 0 || op.Weak == 0 || len(op.Ports) != op.Bad+op.Weak+op.Dropping {
		t.Errorf("optics: %d %+v", code, op)
	}
	for _, p := range op.Ports {
		if p.State == "weak" && (p.RxMargin >= 0 || p.CRC24h == 0) {
			t.Errorf("weak optic %+v", p)
		}
	}
	// Replication: the suspended SRDF group, the late SRDF/A group, the
	// unhealthy and the lagging SnapMirror and the snapshot sprawl, problems
	// first; the healthy pairs only with show=all.
	var rp replResp
	if code := get(t, h, "/api/replication", &rp); code != 200 || len(rp.Errors) > 0 {
		t.Fatalf("replication: %d %v", code, rp.Errors)
	}
	probs := map[string]string{}
	for _, it := range rp.Items {
		probs[it.Kind+" "+it.Object] = it.Severity
	}
	for k, sev := range map[string]string{"srdf SG_EXCH_02": "crit", "srdf SG_EXCH_02_RDM": "crit", "srdf SG_VDI_A": "warn",
		"snapmirror svm_dr:vol_exch_dr": "crit", "snapmirror svm_app:vol_ora_dr_mirror": "warn", "snapshots SG_GEN": "crit", "snapshots svm_app:vol_ora_arch_rsv": "warn"} {
		if probs[k] != sev {
			t.Errorf("replication %s: %q, want %s", k, probs[k], sev)
		}
	}
	if len(rp.Items) != 7 || rp.Items[0].Kind != "srdf" || rp.Items[0].Severity != "crit" || rp.SRDF.Total < 8 || rp.SnapMirror.Total != 8 {
		t.Errorf("replication: %d items %+v, srdf %+v, snapmirror %+v", len(rp.Items), probs, rp.SRDF, rp.SnapMirror)
	}
	if get(t, h, "/api/replication?show=all&kind=snapmirror", &rp); rp.Total != 8 {
		t.Errorf("all SnapMirror: %d", rp.Total)
	}

	// Switch health: the planted core file and zone lock fail, every switch was read.
	var sh switchHealthResp
	if code := get(t, h, "/api/fabric/switch-health", &sh); code != 200 || sh.Fail < 2 || sh.Warn < 3 || sh.Unread != 0 || len(sh.Switches) == 0 {
		t.Errorf("switch health: %d %+v", code, sh)
	}
	fails := map[string]bool{}
	for _, s := range sh.Switches {
		for _, c := range s.Checks {
			if c.State == "fail" {
				fails[c.Name] = true
				if c.Name == "locks" && !strings.Contains(c.Reason, "VSAN 20") {
					t.Errorf("zone lock without its detail: %q", c.Reason)
				}
			}
			if c.State == "unknown" {
				t.Errorf("%s %s unknown: %s", s.Switch, c.Name, c.Reason)
			}
		}
	}
	if !fails["cores"] || !fails["locks"] {
		t.Errorf("switch health fails %v", fails)
	}

	// No I/O for 30 days: the planted idle objects, and nothing busy or too new.
	var idle idleResp
	if code := get(t, h, "/api/reclaim/idle?limit=500", &idle); code != 200 {
		t.Fatalf("idle: %d", code)
	}
	byName := map[string]IdleItem{}
	for _, it := range idle.Rows {
		byName[it.Name] = it
	}
	if g := byName["SG_MIGR_2023"]; g.Devices != 3 || g.SizeBytes != 6<<40 || g.Hosts == 0 || g.VMs != 0 || g.UsedBytes == nil || !strings.Contains(g.Note, "SG_MIGR_2023_DATA") {
		t.Errorf("idle migration group %+v", g)
	}
	if g := byName["SG_ORA_TEST_RDM"]; g.VMs != 1 || g.Owner != "GEN" || g.OwnerBy != "use" { // no owner rules: who uses it (its VM's cluster)
		t.Errorf("idle RDM group %+v", g)
	}
	if v := byName["vol_old_sql_dump"]; v.Platform != "powerflex" || v.SizeBytes != 4<<40 {
		t.Errorf("idle PowerFlex volume %+v", v)
	}
	if l := byName["legacy_erp_lun01"]; l.Platform != "netapp" || l.Kind != "lun" || !strings.HasPrefix(l.Ref, "naa.600a0980") || l.SizeBytes != 1<<40 {
		t.Errorf("idle NetApp LUN %+v", l)
	}
	if v := byName["vol_old_share"]; v.Kind != "volume" || v.UsedBytes == nil {
		t.Errorf("idle NetApp volume %+v", v)
	}
	for _, n := range []string{"SG_MIGR_2023_DATA", "SG_DR_TEST", "vol_new_staging", "vol_ora_dr_mirror", "vol_legacy_erp"} {
		if _, ok := byName[n]; ok {
			t.Errorf("idle list has %s", n)
		}
	}
	if idle.Total != 5 || idle.Young["powermax"] != 1 || idle.Young["powerflex"] != 1 || idle.Rows[0].SizeBytes < idle.Rows[len(idle.Rows)-1].SizeBytes {
		t.Errorf("idle: %d rows, young %v, nodata %v, errors %v", idle.Total, idle.Young, idle.NoData, idle.Errors)
		for _, r := range idle.Rows {
			t.Logf("  %s %s %s %d", r.Platform, r.Array, r.Name, r.SizeBytes)
		}
	}
	var pfIdle idleResp
	if get(t, h, "/api/reclaim/idle?platform=powerflex&sort=name", &pfIdle); pfIdle.Total != 1 || pfIdle.Totals["powerflex"].Bytes != 4<<40 {
		t.Errorf("idle, PowerFlex only: %+v", pfIdle)
	}

	// Health scores: the planted problems pull the right objects down.
	var hs healthResp
	if code := get(t, h, "/api/health/scores?limit=500", &hs); code != 200 || hs.Total < 160+12 || len(hs.Errors) > 0 {
		t.Fatalf("health scores: %d, %d objects, errors %v", code, hs.Total, hs.Errors)
	}
	scores := map[string]HealthScore{}
	for i, o := range hs.Scores {
		scores[o.Kind+" "+o.Name] = o
		if i > 0 && o.Score < hs.Scores[i-1].Score {
			t.Fatalf("health scores not worst first at %d", i)
		}
	}
	score := func(kind, name string) HealthScore {
		var d HealthScore
		if code := get(t, h, "/api/health/scores/"+kind+"/"+name, &d); code != 200 {
			t.Fatalf("health score %s %s: %d", kind, name, code)
		}
		return d
	}
	hasRule := func(d HealthScore, rule string) bool {
		for _, x := range d.Deductions {
			if x.Rule == rule && x.Link != "" {
				return true
			}
		}
		return false
	}
	if d := score("host", hr.VC+"/"+hr.Name); d.Score > 40 || d.Color != "poor" || !hasRule(d, "check:host_one_fabric") || !hasRule(d, "check:hba_not_logged_in") {
		t.Errorf("host with its fabric B HBA logged out: %+v", d)
	}
	if d := score("powermax", est.Groups[0].Array); d.Color != "poor" || d.Worst != catPerf || !hasRule(d, "slow_storage") {
		t.Errorf("array of the slowest group %s: %+v", est.Groups[0].Name, d)
	}
	for _, it := range rp.Items {
		if it.Kind == "srdf" && it.Severity == "crit" {
			if d := score("powermax", it.System); d.Color != "poor" || !hasRule(d, "srdf") {
				t.Errorf("array with suspended SRDF: %+v", d)
			}
		}
		if it.Kind == "snapmirror" && it.Severity == "crit" {
			if d := score("netapp", it.System); d.Score > 70 || !hasRule(d, "snapmirror") {
				t.Errorf("cluster with an unhealthy SnapMirror: %+v", d)
			}
		}
	}
	for _, s := range sh.Switches {
		for _, c := range s.Checks {
			if c.State == "fail" {
				if d := score("switch", s.Switch); d.Score > 70 || d.Color != "poor" || !hasRule(d, "switch_"+c.Name) {
					t.Errorf("switch with a failed %s check: %+v", c.Name, d)
				}
			}
		}
	}
	clean := 0
	for _, o := range hs.Scores {
		if o.Kind == "host" && o.Score == 100 && o.Color == "good" && o.Issues == 0 {
			clean++
		}
	}
	if clean < 100 {
		t.Errorf("only %d clean hosts at 100", clean)
	}
	var sw healthResp
	if get(t, h, "/api/health/scores?kind=switch", &sw); sw.Total != 12 || sw.Scores[0].Kind != "switch" {
		t.Errorf("switch scores: %d", sw.Total)
	}
	for _, k := range hs.Kinds {
		if k.Total > 0 && (k.Lowest == nil || k.LowestName == "" || scores[k.Kind+" "+k.LowestName].Score != *k.Lowest) {
			t.Errorf("kind %s: lowest %v named %q", k.Kind, k.Lowest, k.LowestName)
		}
	}
	// sort is applied before paging: page 2 by name continues page 1.
	var hsName, hsName2, best healthResp
	get(t, h, "/api/health/scores?kind=host&sort=name&limit=10", &hsName)
	get(t, h, "/api/health/scores?kind=host&sort=name&offset=10&limit=10", &hsName2)
	if len(hsName.Scores) != 10 || len(hsName2.Scores) != 10 || hsName.Total != hsName2.Total {
		t.Fatalf("sort=name pages: %d %d", len(hsName.Scores), len(hsName2.Scores))
	}
	hsNames := append(hsName.Scores, hsName2.Scores...)
	for i := 1; i < len(hsNames); i++ {
		if strings.ToLower(hsNames[i].Name) < strings.ToLower(hsNames[i-1].Name) {
			t.Fatalf("sort=name not A to Z at %d: %s after %s", i, hsNames[i].Name, hsNames[i-1].Name)
		}
	}
	if get(t, h, "/api/health/scores?sort=-score&limit=5", &best); best.Scores[0].Score != 100 || best.Total != hs.Total {
		t.Errorf("sort=-score: %+v", best.Scores[0])
	}
	if code := get(t, h, "/api/health/scores/host/no/such-host", &struct{}{}); code != 404 {
		t.Errorf("unknown host: %d", code)
	}

	// The daily report carries the planted problems, each section short.
	var rep Report
	if code := get(t, h, "/api/report", &rep); code != 200 || !rep.Today || rep.Problems == 0 {
		t.Fatalf("report: %d %+v", code, rep)
	}
	secs := map[string]ReportSection{}
	for _, s := range rep.Sections {
		secs[s.ID] = s
		for _, tb := range s.Tables {
			if len(tb.Rows) > reportTop || len(tb.Rows) > tb.Total || tb.Link == "" {
				t.Errorf("report %s %q: %d rows of %d, link %q", s.ID, tb.Title, len(tb.Rows), tb.Total, tb.Link)
			}
		}
	}
	has := func(id, text string) bool {
		for _, tb := range secs[id].Tables {
			for _, r := range tb.Rows {
				if strings.Contains(strings.Join(r, " "), text) {
					return true
				}
			}
		}
		return false
	}
	if repCount(secs["slow"], "Storage groups slow now") < 1 || repCount(secs["slow"], "Storage groups slow in the last 24 h") < 1 || !has("slow", "SG_ORA_PROD") {
		t.Errorf("report slow: %+v", secs["slow"])
	}
	if repCount(secs["fabric"], "Congestion culprits") < 1 || repCount(secs["fabric"], "Weak or failing optics") < 1 ||
		repCount(secs["fabric"], "Switch health checks failing") < 2 || !has("fabric", "Core files") {
		t.Errorf("report fabric: %+v", secs["fabric"])
	}
	if repCount(secs["replication"], "Replication critical") < 4 || !has("replication", "SG_EXCH_02") {
		t.Errorf("report replication: %+v", secs["replication"])
	}
	if len(secs["capacity"].Tables) == 0 || repCount(secs["capacity"], "Pools") < 1 {
		t.Errorf("report capacity: %+v", secs["capacity"])
	}
	if repCount(secs["reclaim"], "Idle 30 days") < 11*1024 || !has("reclaim", "SG_MIGR_2023") {
		t.Errorf("report reclaim: %+v", secs["reclaim"])
	}
	if repCount(secs["checks"], "Open findings") < 1 || secs["changes"].Summary == "" {
		t.Errorf("report checks %+v, changes %+v", secs["checks"], secs["changes"])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/report?format=md", nil))
	if md := rec.Body.String(); rec.Code != 200 || rec.Header().Get("Content-Type") != "text/plain; charset=utf-8" ||
		!strings.Contains(md, "## Capacity") || !strings.Contains(md, "SG_EXCH_02") {
		t.Errorf("report md: %d %s", rec.Code, md)
	}
	if txt, isErr, err := srv.RunTool(context.Background(), "daily_report", nil); err != nil || isErr || !strings.HasPrefix(txt, "# SANset daily report") {
		t.Errorf("daily_report tool: %v %v %.200s", isErr, err, txt)
	}
	// Morning brief: the planted front end is open, with a start time from the group history, and first to do.
	var br Brief
	if code := get(t, h, "/api/brief?hours=12", &br); code != 200 || len(br.Broke) == 0 || !br.Broke[0].Open ||
		!strings.Contains(br.Broke[0].Text, "busy FE directors") || br.Broke[0].Start == nil || len(br.Todo) == 0 ||
		!strings.HasPrefix(br.Todo[0].Text, "Fix busy FE directors") || br.Headline == "" {
		t.Errorf("brief: %d %+v", code, br)
	}
	if since := time.Since(*br.Broke[0].Start); since < 30*time.Minute || since > 2*time.Hour {
		t.Errorf("brief: cause started %v ago, the demo incident was 50 minutes ago", since)
	}
	if code := get(t, h, "/api/brief?hours=0", nil); code != 400 {
		t.Errorf("brief hours=0: %d", code)
	}
	if txt, isErr, err := srv.RunTool(context.Background(), "morning_brief", nil); err != nil || isErr || !strings.HasPrefix(txt, "# Since yesterday") ||
		!strings.Contains(txt, "## To do today") {
		t.Errorf("morning_brief tool: %v %v %.300s", isErr, err, txt)
	}
	past := time.Now().AddDate(0, 0, -2).Format(time.DateOnly)
	var old Report
	if code := get(t, h, "/api/report?date="+past, &old); code != 200 || old.Today || !old.Sections[1].OnlyToday {
		t.Errorf("past report: %d %+v", code, old.Sections)
	}
	if code := get(t, h, "/api/report?date=2999-01-01", nil); code != 400 {
		t.Errorf("future report: %d", code)
	}
}

// TestDemoDiagnosis checks the VM diagnosis tells the demo's planted causes apart:
// a saturated front end, a host I/O limit, slow drain on a switch port, a delay
// inside the host, and a healthy VM.
func TestDemoDiagnosis(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Full) // at site scale: port names collide only past 384 hosts per switch
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	vm := httptest.NewServer(&demo.Metrics{E: e})
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}, Events: demo.Events(e)}).Handler()
	if len(e.Scenarios) < 40 {
		t.Fatalf("scenarios: %+v", e.Scenarios)
	}
	for _, c := range []string{"fab-link-reset", "fab-fec-degrading", "fab-dirl-active"} { // diagnose_linkfab.go
		if !slices.ContainsFunc(e.Scenarios, func(s demo.Scenario) bool { return s.Cause == c }) {
			t.Errorf("no demo case for %s", c)
		}
	}
	for _, sc := range e.Scenarios {
		var d Diagnosis
		if code := get(t, h, "/api/vms/"+sc.VC+"/"+sc.VM+"/diagnosis", &d); code != 200 {
			t.Fatalf("%s: %d", sc.VM, code)
		}
		got := d.Verdict.Case
		if sc.Cause == "clean" {
			got = d.Verdict.State
		}
		if got != sc.Cause {
			t.Errorf("%s (%s): verdict %q %q, want %s", sc.VM, sc.Story, d.Verdict.Case, d.Verdict.Title, sc.Cause)
		}
		// Every cause says where the time goes, with its numbers (diagnose_where.go).
		if d.Verdict.State == "cause" && (d.Verdict.Where == "" || d.Verdict.WhereText == "" || len(d.Verdict.Evidence) == 0) {
			t.Errorf("%s (%s): where %q, %d evidence lines", sc.VM, d.Verdict.Case, d.Verdict.Where, len(d.Verdict.Evidence))
		}
		for _, hp := range d.Hops {
			if hp.Key != "vm" && hp.Key != "pool" && len(hp.Items) == 0 {
				t.Errorf("%s: hop %s has no items", sc.VM, hp.Key)
			}
		}
		flows := false
		for _, hp := range d.Hops {
			flows = flows || hp.Key == "flows"
		}
		// Switch port rows open the switch at that port; flow rows open the
		// flows page on this HBA and switch (not the whole estate's flows).
		for _, hp := range d.Hops {
			for _, it := range hp.Items {
				if (hp.Key == "host-port" || hp.Key == "array-port") && !strings.Contains(it.Link, "?port=") {
					t.Errorf("%s: %s %q links %q, not its port", sc.VM, hp.Key, it.Name, it.Link)
				}
				if hp.Key == "flows" && (!strings.Contains(it.Link, "switch=") || !strings.Contains(it.Link, "q=")) {
					t.Errorf("%s: flow %q links %q, not its HBA's flows", sc.VM, it.Name, it.Link)
				}
			}
		}
		if !flows && sc.VM == "ora-prod-db71" { // the others may sit on the switches without analytics
			t.Errorf("%s: no SAN Analytics flows hop (%v)", sc.VM, d.NotCollected)
		}
		t.Logf("%s: %s | %s", sc.VM, d.Verdict.Title, d.Verdict.Detail)
		if large := strings.Contains(sc.Story, "large I/O"); large != strings.Contains(d.Verdict.Detail, "I/O is large") {
			t.Errorf("%s (%s): large I/O %t, detail %q", sc.VM, sc.Story, large, d.Verdict.Detail)
		}
		if d.Verdict.Case == "pmax-fe-director" {
			// The step names a port of the director the headline names.
			_, dir, _ := strings.Cut(d.Verdict.Title, "director ")
			dir, _, _ = strings.Cut(dir, " ")
			for _, hp := range d.Hops {
				if hp.Key == "fe" && !strings.HasPrefix(hp.Why, dir+":") {
					t.Errorf("%s: headline director %s, front-end step %q", sc.VM, dir, hp.Why)
				}
			}
		}
	}
}

// The demo's ESXi multipath records break each multipath check on its
// planted host, and its ONTAP EMS events reach the events API.
func TestDemoMultipathAndEMS(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	vm := httptest.NewServer(&demo.Metrics{E: e})
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()
	planted := e.MPPlanted()
	if len(planted) != 6 {
		t.Fatalf("planted %v", planted)
	}
	for check, host := range planted {
		var res struct {
			Rows []struct{ Object, Detail string }
		}
		if code := get(t, h, "/api/checks/"+check, &res); code != 200 {
			t.Fatalf("%s: %d", check, code)
		}
		found := false
		for _, r := range res.Rows {
			found = found || r.Object == host
		}
		if !found {
			t.Errorf("%s: planted host %s not among %+v", check, host, res.Rows)
		}
	}
	// HBA versions: one cluster mixed, and the host page shows each HBA's model, driver and firmware.
	var mixed struct {
		Rows []struct{ Object, Detail string }
	}
	if code := get(t, h, "/api/checks/hba_mixed_cluster", &mixed); code != 200 || len(mixed.Rows) != 1 || mixed.Rows[0].Object != e.HBAMixedCluster() {
		t.Errorf("hba_mixed_cluster %d: %+v, want %s", code, mixed.Rows, e.HBAMixedCluster())
	}
	hk := planted["mp_not_rr"]
	var hd topology.HostDetail
	if code := get(t, h, "/api/hosts/"+hk, &hd); code != 200 || len(hd.Fabric) == 0 || hd.Fabric[0].Driver == "" || hd.Fabric[0].Firmware == "" || hd.Fabric[0].Model == "" {
		t.Errorf("host %s %d: HBAs %+v", hk, code, hd.Fabric)
	}
	var ev ontapEventsResp
	if code := get(t, h, "/api/ontap/events?since=7d", &ev); code != 200 || ev.Total < 4 || ev.Active < 1 {
		t.Fatalf("events %d: %+v", code, ev)
	}
	for _, x := range ev.Items {
		if x.Name == "fcp.link.down" && (x.Cleared.IsZero() || x.Active) {
			t.Errorf("fcp.link.down should be cleared: %+v", x)
		}
	}
}

// TestDemoCapacityBreakdown runs the storage group and owner breakdown at
// site scale (36k VMs, every PowerMax device and PowerFlex volume) and checks
// owners come from the group name, the rest from who uses it.
func TestDemoCapacityBreakdown(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Full)
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	vm := httptest.NewServer(&demo.Metrics{E: e})
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}, Owners: demo.OwnerRules}).Handler()
	t0 := time.Now()
	var sum capSummary
	if code := get(t, h, "/api/capacity/summary", &sum); code != 200 {
		t.Fatalf("summary: %d", code)
	}
	t.Logf("first answer %v: %d owners, %d groups, %.0f TB, used %.0f TB of %.0f TB, +%.1f TB in 30 days",
		time.Since(t0).Round(time.Millisecond), sum.Owners, sum.Groups, float64(sum.Bytes)/(1<<40), *sum.Used/(1<<40), float64(sum.UsedOf)/(1<<40), *sum.Growth/(1<<40))
	if sum.MetricsErr != "" || sum.Used == nil || sum.Growth == nil || *sum.Growth <= 0 || len(sum.Top) == 0 || len(sum.Growers) == 0 {
		t.Fatalf("summary: %+v", sum)
	}
	byName := map[string]string{}
	var owners struct {
		Rows  []OwnerCap
		Total int
	}
	get(t, h, "/api/capacity/owners?limit=500", &owners)
	for _, o := range owners.Rows {
		byName[o.Owner] = o.By
	}
	if byName["ORA"] != "name" || byName["VDI"] != "name" {
		t.Errorf("owners from the group name: %v", byName)
	}
	use := 0
	for _, by := range byName {
		if by == "use" {
			use++
		}
	}
	if use == 0 {
		t.Errorf("no owner from use: %v", byName)
	}
	var groups struct {
		Rows  []GroupCap
		Total int
	}
	t1 := time.Now()
	if code := get(t, h, "/api/capacity/groups?owner=ORA&sort=-growth&limit=50", &groups); code != 200 || groups.Total == 0 {
		t.Fatalf("groups of ORA: %d %+v", code, groups)
	}
	if d := time.Since(t1); d > 150*time.Millisecond {
		t.Errorf("50-row page took %v", d)
	}
	for _, g := range groups.Rows {
		if g.Owner != "ORA" || g.Used == nil || !strings.HasPrefix(g.Group, "SG_ORA") {
			t.Errorf("ORA group row: %+v", g)
		}
	}
}

// TestNoSwitches: a site with no MDS polled (PowerFlex or NetApp only, or
// switches not set up yet). An HBA with no login is then unknown, not down,
// and the diagnosis must not count it as a lost path.
func TestNoSwitches(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	e.Inputs.Fabric = nil
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	vm := httptest.NewServer(&demo.Metrics{E: e})
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()
	checked := 0
	for _, sc := range e.Scenarios {
		var d topology.VMDetail
		if code := get(t, h, "/api/vms/"+sc.VC+"/"+sc.VM, &d); code != 200 {
			continue
		}
		for _, p := range d.Paths {
			if p.FabricPolled || p.Switch != "" {
				t.Fatalf("%s: path %+v looks polled with no switches", sc.VM, p)
			}
		}
		var dg Diagnosis
		if code := get(t, h, "/api/vms/"+sc.VC+"/"+sc.VM+"/diagnosis", &dg); code != 200 {
			t.Fatalf("%s: diagnosis %d", sc.VM, code)
		}
		if dg.PathsDown != 0 {
			t.Errorf("%s: %d paths down with no switch polled", sc.VM, dg.PathsDown)
		}
		checked++
	}
	if checked == 0 {
		t.Fatal("no scenario VM found")
	}
}
