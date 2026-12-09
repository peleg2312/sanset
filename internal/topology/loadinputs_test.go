package topology

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/ocp"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/ucs"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// One unreadable inventory file (empty after a power loss, cut short, or of
// another release's shape) must leave out that file only: before, any of
// them failed LoadInputs and froze the topology for every source.
func TestLoadInputsSkipsBrokenFiles(t *testing.T) {
	good := func(dir string) {
		t.Helper()
		at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
		for _, err := range []error{
			(&ocp.Inventory{Cluster: "ocp1", Collected: at, PVs: []ocp.PV{{Name: "pv1"}}}).Save(dir),
			(&unisphere.Inventory{Source: "u1", Collected: at, Arrays: []unisphere.ArrayInventory{{Array: "000120000001"}}}).Save(dir),
			(&powerflex.Inventory{Name: "pf1", System: "pf1", SystemID: "aa"}).Save(dir),
			(&ucs.Inventory{Source: "ucs1", Domain: "ucs1"}).Save(dir),
		} {
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tc := range []struct{ name, file, body string }{
		{"empty powermax", "powermax-u2.json", ""},
		{"cut powermax", "powermax-u2.json", `{"source":"u2","arrays":[{"array":"0001`},
		{"other shape powerflex", "powerflex-pf2.json", `{"name":"pf2","volumes":{"id":"x"}}`},
		{"cut ocp", "ocp-ocp2.json", `{"cluster":"ocp2","pvs":[`},
		{"html ucs", "ucs-ucs2.json", `<html>`},
		{"cut ontap", "ontap-harvest.json", `{"luns":[{`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			good(dir)
			if err := os.WriteFile(filepath.Join(dir, tc.file), []byte(tc.body), 0o644); err != nil {
				t.Fatal(err)
			}
			in, err := LoadInputs(dir)
			if err != nil {
				t.Fatalf("one broken file failed the inputs: %v", err)
			}
			if len(in.OpenShift) != 1 || len(in.PowerMax) != 1 || len(in.PowerFlex) != 1 || len(in.UCS) != 1 || in.ONTAP != nil {
				t.Fatalf("good files lost: ocp %d pmax %d pflex %d ucs %d ontap %v", len(in.OpenShift), len(in.PowerMax), len(in.PowerFlex), len(in.UCS), in.ONTAP != nil)
			}
			if _, err := Build(t.Context(), filepath.Join(dir, "topology.db"), nil, in); err != nil {
				t.Fatalf("build: %v", err)
			}
		})
	}
}

// A source whose name has a slash ("dc1/pmax") saved no inventory before
// (the file name made a missing sub-folder), so it never reached the topology.
func TestSourceNameWithSlashReachesTopology(t *testing.T) {
	dir := t.TempDir()
	if err := (&unisphere.Inventory{Source: "dc1/u1", Arrays: []unisphere.ArrayInventory{{Array: "000120000001"}}}).Save(dir); err != nil {
		t.Fatal(err)
	}
	if err := (&ocp.Inventory{Cluster: "dc1/ocp"}).Save(dir); err != nil {
		t.Fatal(err)
	}
	if err := (&powerflex.Inventory{Name: "dc1/pf"}).Save(dir); err != nil {
		t.Fatal(err)
	}
	in, err := LoadInputs(dir)
	if err != nil {
		t.Fatal(err)
	}
	in = in.Only(map[string]bool{"dc1/u1": true, "dc1/ocp": true, "dc1/pf": true})
	if len(in.PowerMax) != 1 || len(in.OpenShift) != 1 || len(in.PowerFlex) != 1 {
		t.Fatalf("pmax %d ocp %d pflex %d, want 1 each", len(in.PowerMax), len(in.OpenShift), len(in.PowerFlex))
	}
}
