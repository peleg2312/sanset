package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestDemoOutliersShareContention runs the three analyses on the demo estate
// at site scale: the planted peer-outlier host, what the slow VMs share, and
// the RMAN backup on SG_ORA_RAC hurting SG_ORA_PROD.
func TestDemoOutliersShareContention(t *testing.T) {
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
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()
	var po demo.Scenario
	for _, sc := range e.Scenarios {
		if sc.Cause == "host-peer-outlier" {
			po = sc
		}
	}
	if po.VM == "" {
		t.Fatal("no peer-outlier scenario planted")
	}
	host := ""
	for _, v := range e.VMs {
		if v.Name == po.VM && v.VC == po.VC {
			host = v.Host
		}
	}

	// Peer outliers: the planted host is listed.
	var out outliersResp
	if code := get(t, h, "/api/outliers", &out); code != 200 || out.Checked["host-storage"] == 0 {
		t.Fatalf("outliers: %d %+v", code, out.Checked)
	}
	found := false
	for _, o := range out.Outliers {
		if o.Kind == "host-storage" && o.Member == po.VC+"/"+host {
			found = o.Ratio >= 3 && o.Peers >= 3
		}
	}
	if !found {
		t.Errorf("host %s not among the outliers: %+v", host, out.Outliers)
	}

	// The uneven port-channel: its loaded member, on the ISL pair's port-channel1
	// and so seen from both ends. The demo has another uneven channel on purpose
	// (the fi-pc-imbalance case, an FI uplink), so at most three.
	pcs, want := 0, false
	for _, o := range out.Outliers {
		if o.Kind != "pc-member" {
			continue
		}
		pcs++
		if o.Group == e.PCUneven[0]+" "+e.PCUneven[1] && o.Member == e.PCUneven[0]+" "+e.PCUneven[2] && o.Ratio >= 2 {
			want = true
		}
	}
	if !want || pcs > 3 || out.Checked["pc-member"] != 4+len(e.FIs) { // the ISL pair's 2+2 and the FI F port-channels
		t.Errorf("%d port-channel outliers (want %v among them: %v), %d channels checked", pcs, e.PCUneven, want, out.Checked["pc-member"])
	}
	for _, nc := range out.NotCovered {
		if strings.Contains(nc, "Port-channel") {
			t.Errorf("still not covered: %s", nc)
		}
		// HBA driver and firmware come in the kuparashit esx export (hba_mixed_cluster): not "missing from the exports".
		if strings.Contains(nc, "firmware: not in") {
			t.Errorf("says HBA data is missing: %s", nc)
		}
	}

	// Its diagnosis names it.
	var d Diagnosis
	get(t, h, "/api/vms/"+po.VC+"/"+po.VM+"/diagnosis", &d)
	if d.Verdict.Case != "host-peer-outlier" {
		t.Errorf("peer outlier VM: %s %q", d.Verdict.Case, d.Verdict.Title)
	}

	// What the slow VMs share: fast, and pointing at the saturated array.
	t0 := time.Now()
	var sh sharedResp
	if code := get(t, h, "/api/estate/slow/shared", &sh); code != 200 || sh.SlowVMs == 0 || len(sh.Shared) == 0 {
		t.Fatalf("shared: %d %+v", code, sh)
	}
	t1 := time.Now()
	get(t, h, "/api/estate/slow/shared", &sh)
	t.Logf("shared: first %v, cached %v; %d slow of %d; %s", t1.Sub(t0), time.Since(t1), sh.SlowVMs, sh.AllVMs, sh.Verdict)
	for _, a := range sh.Shared[:min(5, len(sh.Shared))] {
		t.Logf("  %s", a.Text)
	}
	onArray := false
	for _, a := range sh.Shared[:min(5, len(sh.Shared))] {
		onArray = onArray || strings.Contains(a.Name+strings.Join(a.Same, " "), e.Arrays[0])
		if strings.Contains(a.Name, "FI-B") {
			t.Errorf("fabric B listed apart from fabric A: %+v", a)
		}
	}
	if !onArray {
		t.Errorf("nothing on the saturated array %s in the top 5", e.Arrays[0])
	}
	ref, _ := snaps.Acquire()
	ix, _ := ref.Snap.PathAttrs(context.Background())
	ref.Release()
	ss := make([]string, 0, 3000)
	for i := 0; i < 3000; i++ {
		ss = append(ss, ix.Items[i*7%len(ix.Items)])
	}
	t2 := time.Now()
	sharedOf(ix, ss)
	if d := time.Since(t2); d > 300*time.Millisecond {
		t.Errorf("BubbleUp over 3,000 slow VMs took %v", d)
	}

	// Who is hurting SG_ORA_PROD: SG_ORA_RAC, which rose first.
	var c contentionResp
	if code := get(t, h, "/api/contention?kind=sg&array="+e.Arrays[0]+"&sg=SG_ORA_PROD", &c); code != 200 {
		t.Fatalf("contention: %d", code)
	}
	if c.Verdict != "contention" || len(c.Suspects) == 0 || !strings.HasPrefix(c.Suspects[0].Name, "SG_ORA_RAC on ") || !c.Suspects[0].First || c.Queries > 6 {
		t.Fatalf("contention: %s %s %+v (%d queries)", c.Verdict, c.Detail, c.Suspects, c.Queries)
	}
	t.Logf("contention: %s / %s", c.Title, c.Detail)
	// The group whose own IOPS grew is self-inflicted.
	for _, g := range e.Groups {
		if g.IOPSx > 0 && g.Name != "SG_ORA_RAC" && g.Hot > 0 {
			var s contentionResp
			get(t, h, "/api/contention?kind=sg&array="+g.Array+"&sg="+g.Name, &s)
			if s.Verdict != "self" {
				t.Errorf("%s grew itself: %s %s", g.Name, s.Verdict, s.Detail)
			}
		}
	}
	// The VM page and the diagnosis carry it.
	var vc contentionResp
	get(t, h, "/api/contention?kind=vm&name=ora-prod-db71", &vc)
	if vc.Verdict != "contention" || len(vc.Suspects) == 0 || !strings.HasPrefix(vc.Suspects[0].Name, "SG_ORA_RAC") {
		t.Errorf("VM contention: %s %s %+v (%d candidates, %v)", vc.Verdict, vc.Detail, vc.Suspects, vc.Candidates, vc.Errors)
	}
	if vc.Queries > 8 {
		t.Errorf("VM contention: %d queries", vc.Queries)
	}
	// Arrays read as on every page ("PowerMax 000120000786"), the link keeps the serial.
	if s := vc.Suspects; len(s) > 0 && (!strings.Contains(s[0].Name, " on PowerMax 0001") || !strings.HasPrefix(s[0].Link, "/o/pmax-sg?array=0001")) {
		t.Errorf("suspect name %q link %q", s[0].Name, s[0].Link)
	}
	var od Diagnosis
	for _, sc := range e.Scenarios {
		if sc.VM == "ora-prod-db71" {
			get(t, h, "/api/vms/"+sc.VC+"/ora-prod-db71/diagnosis", &od)
		}
	}
	if od.Contention == nil || od.Contention.Verdict != "contention" {
		t.Errorf("diagnosis contention: %+v", od.Contention)
	}
	if code := get(t, h, "/api/contention?kind=bad", nil); code != 400 {
		t.Errorf("bad kind: %d", code)
	}
}
