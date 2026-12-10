package topology

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// A direct vCenter export with real paths: the VM path rows carry ESXi's
// paths and only the array ports ESXi uses, with their state.
func TestVMPathESXPaths(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, kuparashit.DirectDir), 0o755)
	doc := `{"vc": "vc9", "esx": {"esx1": {"pwwns": ["20:00:00:25:b5:00:00:01", "20:00:00:25:b5:00:00:02"],
  "luns": ["naa.60000970000197600123533030303141"],
  "fc_paths": [{"hba": "vmhba2", "hba_wwpn": "20:00:00:25:b5:00:00:01", "target_wwpn": "50:00:09:73:00:30:00:01", "active": 1},
               {"hba": "vmhba2", "hba_wwpn": "20:00:00:25:b5:00:00:01", "target_wwpn": "50:00:09:73:00:30:00:02", "dead": 1},
               {"hba": "vmhba3", "hba_wwpn": "20:00:00:25:b5:00:00:02", "target_wwpn": "50:00:09:73:00:30:00:03", "active": 1}],
  "multipath": [{"naa": "naa.60000970000197600123533030303141", "psp": "VMW_PSP_RR", "paths": 3, "active": 2, "standby": 0, "dead": 1, "it": "0A1D2A"}]}},
 "vms": {"vm1": {"hostname": "esx1", "datastores": ["ds1"]}},
 "ds": {"ds1": {"naa": "naa.60000970000197600123533030303141"}}}`
	os.WriteFile(filepath.Join(dir, kuparashit.DirectDir, "direct-vc9.json"), []byte(doc), 0o644)
	ex, err := (&kuparashit.Loader{}).Load(dir)
	if err != nil || len(ex) != 1 {
		t.Fatal(ex, err)
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rows, err := s.VMPath(context.Background(), "vc9", "vm1")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("%d rows", len(rows))
	}
	for _, r := range rows {
		if !r.ESXPathsRead {
			t.Errorf("%s: paths not read", r.WWPN)
		}
		switch r.WWPN {
		case "20:00:00:25:b5:00:00:01":
			if len(r.ESXPaths) != 2 || len(r.Targets) != 2 || r.Targets[0].PathState == "" {
				t.Errorf("hba1 %+v targets %+v", r.ESXPaths, r.Targets)
			}
			for _, tg := range r.Targets {
				if tg.WWPN == "50:00:09:73:00:30:00:02" && tg.PathState != "dead" {
					t.Errorf("dead path state %q", tg.PathState)
				}
				if tg.Vendor != "powermax" {
					t.Errorf("vendor %q", tg.Vendor)
				}
			}
		case "20:00:00:25:b5:00:00:02":
			if len(r.ESXPaths) != 1 || r.ESXPaths[0].Target != "50:00:09:73:00:30:00:03" {
				t.Errorf("hba2 %+v", r.ESXPaths)
			}
		}
	}
}
