package topology

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// roadmap #19: a VM's data disk on a second datastore. When the export lists
// every datastore of a VM, the device gets paths and counts exactly. When it
// lists one per VM, counts per datastore are a floor and never safe.
func TestVMSecondDatastore(t *testing.T) {
	const (
		home  = "naa.60000970000120000001533030304101"
		data  = "naa.60000970000120000001533030304102"
		empty = "naa.60000970000120000001533030304103"
	)
	exp := func(vc string, vms map[string]kuparashit.VM) *kuparashit.Export {
		return &kuparashit.Export{VC: vc,
			ESX: map[string]kuparashit.Host{"esx1": {PWWNs: []string{"20:00:00:25:b5:00:00:01"}, LUNs: []string{home, data, empty}, Cluster: "CL", VC: vc}},
			VMs: vms,
			DS: map[string]kuparashit.Datastore{
				"DS-HOME": {NAA: home, Size: 1 << 40}, "DS-DATA": {NAA: data, Size: 1 << 40}, "DS-EMPTY": {NAA: empty, Size: 1 << 40},
			}}
	}
	for _, tc := range []struct {
		name  string
		vms   map[string]kuparashit.VM
		multi bool
		// on the DS-DATA device
		paths      int // VMs with a path
		reason     string
		note       bool
		emptyWords string // reclaim detail for DS-EMPTY
	}{
		{name: "all datastores listed",
			vms: map[string]kuparashit.VM{
				"db1":  {Hostname: "esx1", Datastore: "DS-HOME", Datastores: []string{"DS-HOME", "DS-DATA"}},
				"app1": {Hostname: "esx1", Datastore: "DS-HOME"},
			},
			multi: true, paths: 1, reason: "used by 1 VMs", emptyWords: "no VM disk here"},
		{name: "one datastore per VM",
			vms: map[string]kuparashit.VM{
				"db1":  {Hostname: "esx1", Datastore: "DS-HOME"},
				"app1": {Hostname: "esx1", Datastore: "DS-DATA"},
			},
			paths: 1, reason: "VMs homed here: 1. VMs with only a second disk here are not in the export: check first.", note: true, emptyWords: "no VM homed here"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := exp("vc-a", tc.vms)
			if e.MultiDatastore() != tc.multi {
				t.Fatalf("MultiDatastore %v, want %v", e.MultiDatastore(), tc.multi)
			}
			path := filepath.Join(t.TempDir(), "topology.db")
			if _, err := Build(context.Background(), path, []*kuparashit.Export{e}, Inputs{}); err != nil {
				t.Fatal(err)
			}
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			ctx := context.Background()
			d, err := s.LUN(ctx, data)
			if err != nil {
				t.Fatal(err)
			}
			if len(d.VMRefs) != tc.paths {
				t.Errorf("VMs with a path %v, want %d", d.VMRefs, tc.paths)
			}
			if d.Delete.Verdict == "safe_to_unmask" || !strings.Contains(d.Delete.Reason, tc.reason) {
				t.Errorf("delete check %s: %q, want %q", d.Delete.Verdict, d.Delete.Reason, tc.reason)
			}
			if (d.VMCountNote != "") != tc.note {
				t.Errorf("VMCountNote %q", d.VMCountNote)
			}
			// db1's home device still has its path; the home is the vms row.
			var homeDS string
			if err := s.db.QueryRow(`SELECT d.name FROM vms v JOIN datastores d ON d.id = v.datastore_id WHERE v.name = 'db1'`).Scan(&homeDS); err != nil || homeDS != "DS-HOME" {
				t.Errorf("db1 home %q %v", homeDS, err)
			}
			rc, err := s.Reclaim(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var found bool
			for _, it := range rc.Items {
				if it.Safe && it.Kind == "datastore" {
					t.Errorf("datastore %s marked safe", it.Name)
				}
				if it.Kind == "datastore" && it.Name == "DS-DATA" {
					t.Errorf("DS-DATA has a VM disk but is a reclaim candidate: %+v", it)
				}
				if it.Kind == "datastore" && it.Name == "DS-EMPTY" {
					found = true
					if !strings.Contains(it.Detail, tc.emptyWords) {
						t.Errorf("DS-EMPTY detail %q, want %q", it.Detail, tc.emptyWords)
					}
				}
			}
			if !found {
				t.Error("DS-EMPTY not a reclaim candidate")
			}
		})
	}
}
