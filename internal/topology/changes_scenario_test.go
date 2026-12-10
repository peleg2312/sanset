package topology

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// TestChangeScenarios drives realistic change sequences, one build each,
// starting from the same estate: each change shows exactly once, described
// with its vCenter or array, and a source missing from one build (or
// coming back) shows only as that source, never as its objects' problems.
func TestChangeScenarios(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "topology.db")
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	const sdcDev = "eui.00000000000000aa0000000000000001"
	withPF := func(e *estate) {
		e.in.PowerFlex = []*powerflex.Inventory{{Name: "pflex-1", SystemID: "aa", System: "pf1",
			SDCs:    []powerflex.SDC{{ID: "1", Name: "esx-00-000-00"}},
			Volumes: []powerflex.Volume{{ID: "v1", Name: "vol1", SizeInKb: 1 << 20, SDCs: []string{"1"}}}}}
	}
	type step struct {
		name string
		mut  func(e *estate)
		want []string // kind/action: detail fragments; every row must be listed
	}
	steps := []step{
		{"base", func(e *estate) {}, nil},
		{"vCenter export missing", func(e *estate) {
			// vc-01 is gone for one build; vc-00's VM has a problem, vc-01's VMs had one too.
			e.ex = e.ex[:1]
		}, []string{"source/removed: vCenter export vc-01"}},
		{"vCenter back", func(e *estate) {}, []string{"source/added: vCenter export vc-01 is now reporting"}},
		{"switch missing", func(e *estate) { e.in.Fabric = e.in.Fabric[1:] }, []string{"source/removed: switch mds-a1"}},
		{"switch back", func(e *estate) {}, []string{"source/added: switch mds-a1"}},
		{"PowerFlex appears", withPF, []string{"source/added: PowerFlex system pflex-1"}},
		{"PowerFlex stays", withPF, nil},
		{"PowerFlex gone", func(e *estate) {}, []string{"source/removed: PowerFlex system pflex-1"}},
		{"cross-vCenter vMotion", func(e *estate) {
			v := e.ex[0].VMs["vm-00-00003"]
			delete(e.ex[0].VMs, "vm-00-00003")
			v.Hostname, v.Datastore = "esx-01-000-01", "ds-01-000-001"
			e.ex[1].VMs["vm-00-00003"] = v
		}, []string{"vm/moved: VM vm-00-00003 moved from vCenter vc-00 (host esx-00-000-03) to vc-01 (host esx-01-000-01)"}},
		{"cross-vCenter back, data disk added", func(e *estate) {
			v := e.ex[0].VMs["vm-00-00004"]
			v.Datastores = []string{v.Datastore, "ds-00-000-009"}
			e.ex[0].VMs["vm-00-00004"] = v
		}, []string{"vm/moved: from vCenter vc-01", "vm/disk added: VM vm-00-00004 now also uses datastore ds-00-000-009 (vc-00)"}},
		{"data disk storage vMotion", func(e *estate) {
			v := e.ex[0].VMs["vm-00-00004"]
			v.Datastores = []string{v.Datastore, "ds-00-000-010"}
			e.ex[0].VMs["vm-00-00004"] = v
		}, []string{"vm/disks moved: disks of VM vm-00-00004 moved from datastore ds-00-000-009 to ds-00-000-010 (vc-00)"}},
		{"same name in two vCenters, one moves host", func(e *estate) {
			e.ex[0].VMs["vm-01-00007"] = kuparashit.VM{Hostname: "esx-00-000-01", Datastore: "ds-00-000-001"}
			v := e.ex[1].VMs["vm-01-00007"]
			v.Hostname = "esx-01-000-09"
			e.ex[1].VMs["vm-01-00007"] = v
		}, []string{"vm/disk removed: ds-00-000-010 (vc-00)", "vm/added: 1 VM added in vc-00: vm-01-00007",
			"vm/moved: VM vm-01-00007 moved from host esx-01-000-07 to esx-01-000-09 (vc-01)"}},
		{"HBA firmware", func(e *estate) {
			e.ex[0].VMs["vm-01-00007"] = kuparashit.VM{Hostname: "esx-00-000-01", Datastore: "ds-00-000-001"}
			v := e.ex[1].VMs["vm-01-00007"]
			v.Hostname = "esx-01-000-09"
			e.ex[1].VMs["vm-01-00007"] = v
			h := e.ex[0].ESX["esx-00-000-02"]
			h.HBAs = []kuparashit.HBAInfo{{WWPN: h.PWWNs[0], Model: "QLE2772", Firmware: "9.12.0"}}
			e.ex[0].ESX["esx-00-000-02"] = h
		}, nil}, // first reading of a firmware is no change
		{"HBA firmware upgraded", func(e *estate) {
			e.ex[0].VMs["vm-01-00007"] = kuparashit.VM{Hostname: "esx-00-000-01", Datastore: "ds-00-000-001"}
			v := e.ex[1].VMs["vm-01-00007"]
			v.Hostname = "esx-01-000-09"
			e.ex[1].VMs["vm-01-00007"] = v
			h := e.ex[0].ESX["esx-00-000-02"]
			h.HBAs = []kuparashit.HBAInfo{{WWPN: h.PWWNs[0], Model: "QLE2772", Firmware: "9.14.1"}}
			e.ex[0].ESX["esx-00-000-02"] = h
		}, []string{"version/upgraded: esx-00-000-02 (vc-00 / cl-00-000): HBA firmware 9.12.0 (QLE2772) → 9.14.1 (QLE2772)"}},
		{"array port down", func(e *estate) {
			e.ex[0].VMs["vm-01-00007"] = kuparashit.VM{Hostname: "esx-00-000-01", Datastore: "ds-00-000-001"}
			v := e.ex[1].VMs["vm-01-00007"]
			v.Hostname = "esx-01-000-09"
			e.ex[1].VMs["vm-01-00007"] = v
			h := e.ex[0].ESX["esx-00-000-02"]
			h.HBAs = []kuparashit.HBAInfo{{WWPN: h.PWWNs[0], Model: "QLE2772", Firmware: "9.14.1"}}
			e.ex[0].ESX["esx-00-000-02"] = h
			sw := e.in.Fabric[0]
			sw.Ports[0].State = "down"
			sw.Logins = sw.Logins[1:]
		}, []string{"port/down: mds-a1 fc9/1: state up → down", "login/logged out: 50:00:09:73:00:00:00:00 (000120000000 FA-1D:4) logged out of mds-a1 fc9/1",
			// the only array port its HBAs are zoned to: their fabric carries no I/O now
			"problem/appeared: VM on one fabric only"}},
	}
	for i, s := range steps {
		e := smallEstate()
		e.in.At = t0.Add(time.Duration(i) * time.Hour)
		// The array behind the first array port, so logins name it.
		e.in.PowerMax[0].Arrays[0].Ports = []unisphere.Port{{ID: "FA-1D:4", WWPN: "50:00:09:73:00:00:00:00"}}
		// One host sees the SDC's own control device; the build drops it while PowerFlex is known.
		h := e.ex[0].ESX["esx-00-000-00"]
		h.LUNs = append(append([]string(nil), h.LUNs...), sdcDev)
		e.ex[0].ESX["esx-00-000-00"] = h
		// A VM of vc-01 with a problem: it must not clear while vc-01 is missing.
		v := e.ex[1].VMs["vm-01-00002"]
		v.Datastore = "ds-gone"
		e.ex[1].VMs["vm-01-00002"] = v
		s.mut(&e)
		if _, err := Build(ctx, path, e.ex, e.in); err != nil {
			t.Fatal(err)
		}
		sn, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		p, err := sn.Changes(ctx, ChangeQuery{From: e.in.At.Format(time.RFC3339)}, Page{Limit: 1000})
		sn.Close()
		if err != nil {
			t.Fatal(err)
		}
		matched := make([]int, len(s.want))
		for _, c := range p.Rows {
			got := c.Kind + "/" + c.Action + ": " + c.Detail
			hit := false
			for j, w := range s.want {
				k, frag, _ := strings.Cut(w, ": ")
				if strings.HasPrefix(got, k+": ") && strings.Contains(c.Detail, frag) {
					matched[j]++
					hit = true
				}
			}
			if !hit {
				t.Errorf("%s: unexpected change %s", s.name, got)
			}
		}
		for j, n := range matched {
			if n != 1 {
				t.Errorf("%s: %q seen %d times, want once", s.name, s.want[j], n)
			}
		}
	}
}

// Problems a missing source would raise (VMs of a missing vCenter, HBAs a
// missing switch saw) are not compared in that build nor in the one where it
// returns; the rest still are.
func TestProblemScope(t *testing.T) {
	d := &differ{sameVC: true, sameSW: true, samePF: true}
	if w := d.problemScope(); strings.Contains(w, "NOT IN") {
		t.Errorf("all sources the same: nothing skipped: %s", w)
	}
	d.sameSW = false
	w := d.problemScope()
	for _, k := range fabricProblems {
		if !strings.Contains(w, "'"+k+"'") {
			t.Errorf("switch set changed: %s still compared", k)
		}
	}
	if strings.Contains(w, "'rdm_no_hosts'") {
		t.Error("switch set changed: stale RDMs need not be skipped")
	}
	d.sameSW, d.sameVC = true, false
	if w := d.problemScope(); !strings.Contains(w, "'rdm_no_hosts'") || strings.Contains(w, "'hba_not_logged_in'") {
		t.Errorf("vCenter set changed: %s", w)
	}
}

// A snapshot written by an older release spelled switch ports another way
// ("fc09/01", "FC9/1"): the build that reads them in the switch's own spelling
// must not report every login as logged out and in again.
func TestChangesLoginPortRespelled(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "topology.db")
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	e := smallEstate()
	e.in.At = t0
	if _, err := Build(ctx, path, e.ex, e.in); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	res, err := db.Exec(`UPDATE fabric_logins SET port = upper(replace(replace(port, 'fc', 'fc0'), '/', '/0')) WHERE port LIKE 'fc_/_'`)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		t.Fatal("no login respelled: test proves nothing")
	}
	db.Close()
	e = smallEstate()
	e.in.At = t0.Add(time.Hour)
	st, err := Build(ctx, path, e.ex, e.in)
	if err != nil {
		t.Fatal(err)
	}
	if st.Changes != 0 {
		sn, _ := Open(path)
		p, _ := sn.Changes(ctx, ChangeQuery{From: e.in.At.Format(time.RFC3339)}, Page{Limit: 5})
		sn.Close()
		t.Fatalf("%d changes after respelling ports only, first: %+v", st.Changes, p.Rows)
	}
}
