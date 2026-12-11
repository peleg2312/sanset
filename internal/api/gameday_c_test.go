package api

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/gameday"
	"github.com/peleg2312/sanset/internal/topology"
)

// Fix choices (docs/gamedays.md "Scoring"): the right fix and five decoys,
// three from the case's platform and two from others; no decoy for a cause
// the case accepts; no choice repeats a telling word of the ticket (the
// right fix's own words are checked by gameday TestCatalogueRules); each
// choice says where it is done (group) and its platform.
func TestFixOptionsRule(t *testing.T) {
	for _, sc := range gameday.All() {
		near := nearCauses(sc)
		for _, seed := range []string{"a", "b", "c", "run-17"} {
			opts := fixOptions(sc, seed)
			if !slices.Equal(opts, fixOptions(sc, seed)) {
				t.Fatalf("%s: options differ for one seed", sc.ID)
			}
			if len(opts) != 6 {
				t.Errorf("%s: %d fix options", sc.ID, len(opts))
			}
			right, same, labels := 0, -1, map[string]bool{}
			for _, o := range opts {
				if labels[o.Label] {
					t.Errorf("%s: %q twice", sc.ID, o.Label)
				}
				labels[o.Label] = true
				if o.Label == sc.Fix {
					right++
				}
				if o.Group == "" || o.Platform == "" {
					t.Errorf("%s: option without group or platform: %+v", sc.ID, o)
				}
				if o.Platform == casePlatform(sc) {
					same++
				}
				if o.Label != sc.Fix {
					if w := gameday.RepeatsTicket(sc.Story, o.Label); w != "" {
						t.Errorf("%s: decoy %q repeats the ticket's %q", sc.ID, o.Label, w)
					}
				}
			}
			if right != 1 {
				t.Errorf("%s: the right fix %d times", sc.ID, right)
			}
			if other := len(opts) - 1 - same; same >= 3 && other != 2 {
				t.Errorf("%s: %d decoys from other platforms, want 2", sc.ID, other)
			}
			for _, o := range gameday.All() {
				if o.ID != sc.ID && o.Fix != sc.Fix && slices.Contains(near, o.Cause) && labels[o.Fix] {
					t.Errorf("%s: decoy %q is the fix of %s, whose cause it accepts", sc.ID, o.Fix, o.ID)
				}
			}
		}
	}
}

// Scoring: cause = mechanism, root = who. AcceptFull with the right root is
// full cause credit; without it, near. The VM step: the object alone earns
// part of the root points.
func TestScoreRootRule(t *testing.T) {
	sc := gameday.Scenario{ID: "t-root", Cause: "na-disks-busy", Accept: []string{"na-aggr"}, AcceptFull: []string{"na-lun-load"}, Where: "backend",
		Fix: "Move the busy LUN", Minutes: 20, Root: &gameday.Root{Kind: "volume-lun"}}
	start := time.Now().Add(-5 * time.Minute)
	r := GameRun{ID: "s1", Start: start, Vars: map[string]string{"root": "lun7", "root_vm": "vm7", "root_vc": "vc1"},
		RootVMs: []gameday.Choice{{Value: "vc1/vm7", Label: "vm7"}, {Value: "vc1/vm8", Label: "vm8"}}}
	fix := ""
	for _, o := range fixOptions(sc, r.ID) {
		if o.Label == sc.Fix {
			fix = o.Value
		}
	}
	ans := func(cause, root, vm string) *GameScore {
		return scoreAnswer(sc, r, GameAnswer{Cause: cause, Where: "backend", Fix: fix, Root: root, RootVM: vm, At: time.Now()})
	}
	all := ans("na-disks-busy", "lun7", "vc1/vm7")
	if !all.CauseOK || !all.RootOK || !all.RootVMOK || all.Points < 100 {
		t.Fatalf("all right: %+v", all)
	}
	full := ans("na-lun-load", "lun7", "vc1/vm7")
	if !full.CauseOK || full.CauseNear || full.Points != all.Points {
		t.Errorf("AcceptFull with the right root: %+v vs %+v", full, all)
	}
	nearAns := ans("na-lun-load", "lun3", "vc1/vm8")
	if nearAns.CauseOK || !nearAns.CauseNear {
		t.Errorf("AcceptFull with a wrong root counts as near: %+v", nearAns)
	}
	objOnly := ans("na-disks-busy", "lun7", "vc1/vm8")
	if objOnly.RootOK || objOnly.RootVMOK || all.Points-objOnly.Points < rootPts-rootObjPts || !strings.Contains(strings.Join(objOnly.Lines, "|"), "+20 the root") {
		t.Errorf("object only: %+v", objOnly)
	}
	none := ans("na-disks-busy", "lun3", "vc1/vm7") // the VM without its object earns nothing
	if none.RootVMOK && none.Points > objOnly.Points-rootObjPts+1 {
		t.Errorf("VM without the object: %+v", none)
	}
}

// pickRoot: never a NotRoot candidate; the root VM is one of the root's
// VMs, never the game's; the other choices are root_peer_N; the kind's
// extras become vars; the VM step offers the root VM and the game VM.
func TestPickRootKinds(t *testing.T) {
	shares := []topology.ShareRow{
		{Obj: "lunA", NotRoot: true, VC: "vc1", VM: "a1", Users: []topology.ShareVM{{VC: "vc1", Name: "a1"}}},
		{Obj: "lunB", VC: "vc1", VM: "b1", NAA: "naa.b", Users: []topology.ShareVM{{VC: "vc1", Name: "b1"}, {VC: "vc1", Name: "b2"}, {VC: "vc1", Name: "b3"}}, Extra: map[string]string{"root_node": "n2"}},
		{Obj: "lunC", NotRoot: true, VC: "vc1", VM: "c1", Users: []topology.ShareVM{{VC: "vc1", Name: "c1"}}},
	}
	for _, id := range []string{"r1", "r2", "r3", "r4", "r5"} {
		g := GameRun{ID: id, Vars: map[string]string{"vm": "me", "vc": "vc1", "na_lun": "lunMe"}}
		pickRoot(&g, "volume-lun", shares, "")
		if g.Vars["root"] != "lunB" || g.Vars["root_node"] != "n2" || g.Vars["root_naa"] != "naa.b" {
			t.Fatalf("%s: root vars %v", id, g.Vars)
		}
		if !slices.Contains([]string{"b1", "b2", "b3"}, g.Vars["root_vm"]) {
			t.Errorf("%s: root_vm %q", id, g.Vars["root_vm"])
		}
		var peers []string
		for i := 1; i <= 7; i++ {
			if p := g.Vars["root_peer_"+string(rune('0'+i))]; p != "" {
				peers = append(peers, p)
			}
		}
		slices.Sort(peers)
		if !slices.Equal(peers, []string{"lunA", "lunC"}) {
			t.Errorf("%s: peers %v", id, peers)
		}
		if len(g.Roots) != 4 || !slices.ContainsFunc(g.Roots, func(c gameday.Choice) bool { return c.Value == "lunMe" }) {
			t.Errorf("%s: choices %+v", id, g.Roots)
		}
		vms := map[string]bool{}
		for _, c := range g.RootVMs {
			vms[c.Value] = true
		}
		if !vms["vc1/"+g.Vars["root_vm"]] || !vms["vc1/me"] || !vms["vc1/a1"] || len(g.RootVMs) < 4 {
			t.Errorf("%s: root VMs %+v", id, g.RootVMs)
		}
	}
	g := GameRun{ID: "r1", Vars: map[string]string{"vm": "me", "vc": "vc1"}}
	pickRoot(&g, "pc-member", []topology.ShareRow{{Obj: "mds fc1/1"}, {Obj: "mds fc1/2"}, {Obj: "mds fc1/3"}}, "mds fc1/3")
	if g.Vars["root"] != "mds fc1/3" || len(g.RootVMs) != 0 {
		t.Errorf("typed root, no VM step: %v %+v", g.Vars, g.RootVMs)
	}
	if _, ok := gameday.RootKindOf("pc-member"); !ok {
		t.Error("pc-member is not a root kind")
	}
}

// Every root kind finds candidates for some VM of the demo estate, rows
// carry their VM count and first VMs, and the root's objects fill the
// root_* vars rootLoad uses.
func TestGameSharesKinds(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e, _, srv := gameDemo(t)
	ref, err := srv.Snaps.Acquire()
	if err != nil {
		t.Fatal(err)
	}
	defer ref.Release()
	ctx := context.Background()
	found := map[string]int{}
	var vars []map[string]string
	stride := max(len(e.VMs)/150, 1)
	for i, v := range e.VMs {
		if i%stride != 0 {
			continue
		}
		d, err := srv.vmDetail(ref.Snap, v.VC, v.Name)
		if err != nil {
			continue
		}
		gv, _, _ := srv.gameVars(ctx, ref.Snap, d, "", "")
		vars = append(vars, gv)
	}
	for _, k := range gameday.RootKinds {
		for _, gv := range vars {
			rows := srv.gameShares(ctx, ref.Snap, k.Kind, gv)
			if len(rows) == 0 {
				continue
			}
			for _, r := range rows {
				if r.VM == gv["vm"] && r.VC == gv["vc"] && k.Kind != "own-disk" && k.Kind != "vmdk-limit" {
					t.Errorf("%s: the game VM %s is a candidate's VM", k.Kind, gv["vm"])
				}
				if len(r.Users) > 3 || r.VMCount < len(r.Users) {
					t.Errorf("%s: users %+v of %d", k.Kind, r.Users, r.VMCount)
				}
			}
			found[k.Kind] = max(found[k.Kind], len(rows))
			if k.Kind == "volume-lun" || k.Kind == "host-vm" {
				g := GameRun{ID: "x", Vars: map[string]string{"vm": gv["vm"], "vc": gv["vc"]}}
				pickRoot(&g, k.Kind, rows, "")
				rootObjectVars(ctx, ref.Snap, &g)
				if g.Vars["root_host"] == "" || g.Vars["root_naa"] == "" {
					t.Errorf("%s: root object vars %v", k.Kind, g.Vars)
				}
				if k.Kind == "volume-lun" && (g.Vars["root_na_lun"] != g.Vars["root"] || g.Vars["root_na_volume"] == "" || len(g.RootVMs) == 0) {
					t.Errorf("volume-lun: %v %+v", g.Vars, g.RootVMs)
				}
			}
		}
	}
	t.Logf("most candidates per kind: %v", found)
	for _, k := range []string{"host-vm", "device-vm", "volume-lun", "aggr-volume", "sg-device", "pool-volume", "array-sg", "node-port", "path-lif", "aggr-disk", "sds", "own-disk", "vmdk-limit", "pc-member", "zone-member", "node-volume-efficiency", "arrayport-vm"} {
		if found[k] < 1 {
			t.Errorf("%s: no VM of the demo has candidates", k)
		}
	}
}
