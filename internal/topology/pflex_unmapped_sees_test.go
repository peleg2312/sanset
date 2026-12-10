package topology

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

// A PowerFlex volume the system maps to no SDC (null mapping on a 5.x system) is no proof that a
// host "does not see" it: its VMs are not blind (powerflex_unmapped_in_use names the volume).
// Where the volume IS mapped to other SDCs, a host outside them stays blind.
func TestPowerFlexUnmappedVolumeIsNotBlind(t *testing.T) {
	const sys, v1, v2 = "7b2f7c3a3fa1e00f", "4a1b3c2d00000001", "4a1b3c2d00000002"
	dir := t.TempDir()
	js := `{"vc":"vc-q","esx":{
  "esx-q1.corp.local":{"pwwns":["20:00:00:25:b5:aa:01:11"],"luns":["naa.60000970000120000001533030303031"],"cluster":"CL","url":"u1"},
  "esx-q2.corp.local":{"pwwns":["20:00:00:25:b5:aa:01:12"],"luns":["naa.60000970000120000001533030303031"],"cluster":"CL","url":"u2"}},
 "vms":{
  "q1":{"hostname":"esx-q1.corp.local","datastore":"UNMAPPED","naas":[],"url":"v1"},
  "q2":{"hostname":"esx-q2.corp.local","datastore":"MAPPED","naas":[],"url":"v2"}},
 "ds":{"UNMAPPED":{"naa":"eui.` + sys + v1 + `","cluster":"","size":107374182400,"url":"d1"},
       "MAPPED":{"naa":"eui.` + sys + v2 + `","cluster":"","size":107374182400,"url":"d2"}}}`
	if err := os.WriteFile(filepath.Join(dir, "vc-q.json"), []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	ex, err := kuparashit.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	pf := &powerflex.Inventory{Name: "pflex-dc1", SystemID: sys, System: "pflex-dc1",
		Pools: []powerflex.Pool{{ID: "p1", Name: "SP"}},
		SDCs:  []powerflex.SDC{{ID: "a1", Name: "esx-q1", OS: "Esx"}, {ID: "a2", Name: "esx-q2", OS: "Esx"}},
		Volumes: []powerflex.Volume{{ID: v1, Name: "unmapped", PoolID: "p1"},
			{ID: v2, Name: "mapped", PoolID: "p1", SDCs: []string{"a1"}}}} // q2's host is not among them
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{PowerFlex: []*powerflex.Inventory{pf}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for vm, sees := range map[string]bool{"q1": true, "q2": false} {
		rows, err := s.VMPath(context.Background(), "vc-q", vm)
		if err != nil || len(rows) == 0 {
			t.Fatalf("%s: %v %d rows", vm, err, len(rows))
		}
		for _, r := range rows {
			if r.HostSeesLUN != sees {
				t.Errorf("%s: sees %v, want %v", vm, r.HostSeesLUN, sees)
			}
		}
	}
}
