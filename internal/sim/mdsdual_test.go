package sim

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

// TestMDSDualFabric: both fabrics on one MDS switch, one VSAN each (sansim
// -mds-dual, docs/vsan-fabrics.md). The same estate read with switch pairs
// merged into one switch must give the same answers as with two switches
// for everything that does not depend on the switch box itself: LUN
// verdicts, Reclaim, "fabric A/B down", FI, array and host windows, the
// one-fabric hosts, zoning. Taking the merged switch down cuts both fabrics
// of its hosts, and the checks say so.
func TestMDSDualFabric(t *testing.T) {
	if testing.Short() {
		t.Skip("three estate reads")
	}
	ctx := context.Background()
	normalIn := sweepRead(t, New(Small, 1), nil)
	normal, impacts := sweepAnswer(t, normalIn, nil)
	findings := func(in *sweepInputs) (map[string]int, *sql.DB, string) {
		path := filepath.Join(t.TempDir(), "topology.db")
		if _, err := topology.Build(ctx, path, in.ex, in.in); err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		out := map[string]int{}
		rows, err := db.Query("SELECT check_id, count(*) FROM check_findings GROUP BY check_id")
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var id string
			var n int
			rows.Scan(&id, &n)
			out[id] = n
		}
		rows.Close()
		rows, err = db.Query("SELECT kind, count(*) FROM issues GROUP BY kind")
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var id string
			var n int
			rows.Scan(&id, &n)
			out["issue:"+id] = n
		}
		rows.Close()
		var zones int
		db.QueryRow("SELECT count(*) FROM zones").Scan(&zones)
		out["zones"] = zones
		return out, db, path
	}
	nf, _, _ := findings(normalIn)
	if nf["host_fabrics_one_switch"] != 0 || nf["switch_two_fabrics"] != 0 {
		t.Fatalf("normal estate: %d hosts with both fabrics on one switch, %d two-fabric switches", nf["host_fabrics_one_switch"], nf["switch_two_fabrics"])
	}
	for _, mode := range []string{"mixed", "all"} {
		t.Run(mode, func(t *testing.T) {
			e := New(Small, 1)
			e.MDSDual = mode
			in := sweepRead(t, e, nil)
			if !in.ok["mds"] {
				t.Fatal("MDS not read")
			}
			got, _ := sweepAnswer(t, in, nil)
			// The same answers, except windows on a switch (one box now).
			for k, ni := range normal.Impact {
				if strings.HasPrefix(k, "switch:") || strings.HasPrefix(k, "port:") {
					continue
				}
				if gi, ok := got.Impact[k]; !ok || gi.Affected != ni.Affected || gi.Lanes != ni.Lanes {
					t.Errorf("impact %s: two switches %+v, one switch %+v", k, ni, gi)
				}
			}
			for k, v := range normal.Verdict {
				if got.Verdict[k] != v {
					t.Errorf("LUN %s: %s with two switches, %s with one", k, v, got.Verdict[k])
				}
			}
			for k, v := range normal.Reclaim {
				if g, ok := got.Reclaim[k]; !ok || g != v {
					t.Errorf("reclaim %s: %v with two switches, %v (listed %v) with one", k, v, g, ok)
				}
			}
			f, db, path := findings(in)
			// Every check and build issue counts the same, but the ones about
			// the switch box itself.
			boxOnly := map[string]bool{"host_fabrics_one_switch": true, "switch_two_fabrics": true, "issue:switch_two_fabrics": true}
			for id := range merge(nf, f) {
				if !boxOnly[id] && f[id] != nf[id] {
					t.Errorf("%s: %d with two switches, %d with one", id, nf[id], f[id])
				}
			}
			dual := 0
			for k := 0; k < Small.Switches/2; k++ {
				if e.DualSwitch(k) {
					dual++
					name, _ := e.SwitchName(k)
					var label string
					db.QueryRow("SELECT fabric FROM switches WHERE name = ?", name).Scan(&label)
					if label != "A+B" {
						t.Errorf("%s: fabric %q, want A+B", name, label)
					}
					for v, want := range map[int]string{10: "A", 20: "B"} {
						var f, how string
						db.QueryRow("SELECT fabric, how FROM vsan_fabrics WHERE switch = ? AND vsan = ?", name, v).Scan(&f, &how)
						if f != want {
							t.Errorf("%s VSAN %d: fabric %q (%s), want %s", name, v, f, how, want)
						}
					}
					snap, err := topology.Open(path)
					if err != nil {
						t.Fatal(err)
					}
					im, err := snap.Impact(ctx, "switch", name)
					snap.Close()
					if err != nil {
						t.Fatal(err)
					}
					if len(im.LoseAccess) == 0 {
						t.Errorf("%s down: no VM loses access, but its hosts have both fabrics on it", name)
					}
				}
			}
			if f["switch_two_fabrics"] != dual {
				t.Errorf("switch_two_fabrics: %d, want %d", f["switch_two_fabrics"], dual)
			}
			if f["host_fabrics_one_switch"] == 0 {
				t.Error("no host flagged with both fabrics on one switch")
			}
			t.Logf("%s: %d two-fabric switches, %d hosts with both fabrics on one switch", mode, dual, f["host_fabrics_one_switch"])
		})
	}
	_ = impacts
}

// TestMDSDualFabricDetect: how each VSAN's fabric is found without UCS:
// from the same VSAN on the one-fabric switches (mixed), from config
// (mds.vsan_fabrics), and not at all when nothing tells (all merged, no
// UCS, no config, neutral VSAN names): then the switch has no fabric, as
// a switch without fabric always had.
func TestMDSDualFabricDetect(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		mode, how string
		cfg       bool
	}{{"mixed", "peer", false}, {"all", "config", true}, {"all", "", false}} {
		t.Run(fmt.Sprintf("%s-%s", tc.mode, tc.how), func(t *testing.T) {
			e := New(Small, 1)
			e.MDSDual = tc.mode
			in := sweepRead(t, e, nil)
			in.in.UCS = nil
			if tc.cfg {
				in.in.VSANFabrics = map[string]map[int]string{}
				for k := 0; k < Small.Switches/2; k++ {
					name, _ := e.SwitchName(k)
					in.in.VSANFabrics[name] = map[int]string{10: "A", 20: "B"}
				}
			}
			path := filepath.Join(t.TempDir(), "topology.db")
			if _, err := topology.Build(ctx, path, in.ex, in.in); err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			for k := 0; k < Small.Switches/2; k++ {
				if !e.DualSwitch(k) {
					continue
				}
				name, _ := e.SwitchName(k)
				var label string
				db.QueryRow("SELECT fabric FROM switches WHERE name = ?", name).Scan(&label)
				want := "A+B"
				if tc.how == "" {
					want = ""
				}
				if label != want {
					t.Errorf("%s: fabric %q, want %q", name, label, want)
				}
				for v, wf := range map[int]string{10: "A", 20: "B"} {
					var f, how string
					db.QueryRow("SELECT fabric, how FROM vsan_fabrics WHERE switch = ? AND vsan = ?", name, v).Scan(&f, &how)
					if tc.how == "" {
						wf = ""
					}
					if f != wf || how != tc.how {
						t.Errorf("%s VSAN %d: %q by %q, want %q by %q", name, v, f, how, wf, tc.how)
					}
				}
			}
		})
	}
}

func merge(a, b map[string]int) map[string]bool {
	out := map[string]bool{}
	for k := range a {
		out[k] = true
	}
	for k := range b {
		out[k] = true
	}
	return out
}
