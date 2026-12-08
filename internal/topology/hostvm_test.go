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

// The host page shows, per HBA, the state of the MDS port it logs in on and
// the FI's uplinks, and lists the arrays behind the LUNs the host sees.
func TestHostNeighbours(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	var hostID int64
	var wwpn string
	if err := db.QueryRow(`SELECT h.id, min(b.wwpn) FROM hosts h JOIN vcenters c ON c.id = h.vc_id JOIN hbas b ON b.host_id = h.id
WHERE c.name = 'vc-a' AND h.name = 'esx-a1'`).Scan(&hostID, &wwpn); err != nil {
		t.Fatal(err)
	}
	var lunIDs []int64
	rows, err := db.Query(`SELECT lun_id FROM host_luns WHERE host_id = ? ORDER BY lun_id`, hostID)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		lunIDs = append(lunIDs, id)
	}
	rows.Close()
	if len(lunIDs) < 3 {
		t.Fatalf("esx-a1 sees %d LUNs, want at least 3", len(lunIDs))
	}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT OR REPLACE INTO wwpn_hop (wwpn, fabric, switch, port) VALUES (?, 'A', 'mds-a1', 'fc1/7')`, []any{wwpn}},
		{`INSERT OR REPLACE INTO switch_ports (switch, port, vsan, state, mode, speed, logins) VALUES ('mds-a1', 'fc1/7', 10, 'down', 'F', '32G', 0)`, nil},
		{`INSERT OR REPLACE INTO ucs_vhbas (wwpn, domain, fi) VALUES (?, 'ucs-1', 'A')`, []any{wwpn}},
		{`INSERT INTO ucs_uplinks (domain, fi, port, state) VALUES ('ucs-1', 'A', 'fc1/1', 'up'), ('ucs-1', 'A', 'fc1/2', 'down'), ('ucs-1', 'B', 'fc1/1', 'up')`, nil},
		{`UPDATE luns SET pm_array = '', sys = ''`, nil},
		{`UPDATE luns SET pm_array = '000120000412' WHERE id IN (?, ?)`, []any{lunIDs[0], lunIDs[1]}},
		{`UPDATE luns SET sys = 'na-1' WHERE id = ?`, []any{lunIDs[2]}},
		{`INSERT INTO ontap_luns (cluster, svm, volume, name, lun_id) VALUES ('na-1', 'svm1', 'v1', 'l1', ?)`, []any{lunIDs[2]}},
	} {
		if _, err := db.Exec(q.sql, q.args...); err != nil {
			t.Fatal(q.sql, err)
		}
	}
	db.Close()
	os.Remove(path + ".sha256")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h, err := s.Host(context.Background(), "vc-a", "esx-a1")
	if err != nil {
		t.Fatal(err)
	}
	var hop *HBAHop
	for i := range h.Fabric {
		if h.Fabric[i].WWPN == wwpn {
			hop = &h.Fabric[i]
		}
	}
	if hop == nil || hop.Switch != "mds-a1" || hop.Port != "fc1/7" || hop.PortState != "down" || hop.PortSpeed != "32G" {
		t.Errorf("hop = %+v, want mds-a1 fc1/7 down 32G", hop)
	}
	if hop != nil && (hop.FIUplinks != 2 || hop.FIUplinksUp != 1) {
		t.Errorf("FI uplinks = %d up of %d, want 1 of 2", hop.FIUplinksUp, hop.FIUplinks)
	}
	want := []HostArray{{Name: "000120000412", Platform: "powermax", LUNs: 2}, {Name: "na-1", Platform: "netapp", LUNs: 1}}
	if len(h.Arrays) != len(want) {
		t.Fatalf("Arrays = %+v, want %+v", h.Arrays, want)
	}
	for i := range want {
		if h.Arrays[i] != want[i] {
			t.Errorf("Arrays[%d] = %+v, want %+v", i, h.Arrays[i], want[i])
		}
	}
}
