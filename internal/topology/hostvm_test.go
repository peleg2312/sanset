package topology

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// A VM whose disks are all on PowerFlex reaches them over IP (SDC): the host
// page must not count it among the VMs a fabric fault stops.
func TestHostVMFC(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{}); err != nil {
		t.Fatal(err)
	}
	// Make every LUN of "mixed" a PowerFlex volume (ghost keeps an RDM of its own on FC).
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO pflex_volumes (source, system, system_id, vol_id, name, snapshot, lun_id, sdc_count)
SELECT 'pf', 'pflex-1', 'sys1', 'v' || p.lun_id, 'vol' || p.lun_id, 0, p.lun_id, 1 FROM (SELECT DISTINCT p.lun_id FROM vm_paths p
JOIN vms v ON v.id = p.vm_id JOIN vcenters c ON c.id = v.vc_id WHERE c.name = 'vc-a' AND v.name = 'mixed') p`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	os.Remove(path + ".sha256")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h, err := s.Host(context.Background(), "vc-a", "esx-a2")
	if err != nil {
		t.Fatal(err)
	}
	fc := map[string]bool{}
	for _, v := range h.VMList {
		fc[v.Name] = v.FC
	}
	if !fc["ghost"] {
		t.Errorf("ghost has FC disks: %+v", h.VMList)
	}
	if fc["mixed"] {
		t.Errorf("mixed is on PowerFlex only: %+v", h.VMList)
	}
	h1, _ := s.Host(context.Background(), "vc-a", "esx-a1")
	for _, v := range h1.VMList {
		if v.Name == "db01" && !v.FC { // its RDM is on FC (app01 only has the datastore, now PowerFlex)
			t.Errorf("db01 has an FC RDM: %+v", h1.VMList)
		}
	}
}
