package topology

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// The export's per-pair target number (vmhba2:C0:T1) lands in esx_its.target
// and on the VM path's targets and ESXi paths; a pair without one stays NULL.
func TestESXITsTargetNumber(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, kuparashit.DirectDir), 0o755)
	doc := `{"vc": "vc9", "esx": {"esx1": {"pwwns": ["20:00:00:25:b5:00:00:01"],
  "luns": ["naa.60000970000197600123533030303141"],
  "fc_paths": [{"hba": "vmhba2", "hba_wwpn": "20:00:00:25:b5:00:00:01", "target_wwpn": "50:00:09:73:00:30:00:01", "target": 0, "active": 1},
               {"hba": "vmhba2", "hba_wwpn": "20:00:00:25:b5:00:00:01", "target_wwpn": "50:00:09:73:00:30:00:02", "target": 1, "dead": 1},
               {"hba": "vmhba2", "hba_wwpn": "20:00:00:25:b5:00:00:01", "target_wwpn": "50:00:09:73:00:30:00:03", "active": 1}],
  "multipath": [{"naa": "naa.60000970000197600123533030303141", "psp": "VMW_PSP_RR", "paths": 3, "active": 2, "dead": 1, "it": "0A1D2A"}]}},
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
	ctx := context.Background()
	if !s.HasColumn(ctx, "esx_its", "target") {
		t.Fatal("esx_its has no target column")
	}
	got, err := s.Rows(ctx, "SELECT idx, COALESCE(target, -1) AS t FROM esx_its ORDER BY idx")
	if err != nil || len(got) != 3 {
		t.Fatal(got, err)
	}
	for i, want := range []int64{0, 1, -1} {
		if v, _ := got[i]["t"].(int64); v != want {
			t.Errorf("idx %d target %v, want %d", i, got[i]["t"], want)
		}
	}
	rows, err := s.VMPath(ctx, "vc9", "vm1")
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	r := rows[0]
	want := map[string]int{"50:00:09:73:00:30:00:01": 0, "50:00:09:73:00:30:00:02": 1, "50:00:09:73:00:30:00:03": -1}
	for _, p := range r.ESXPaths {
		if p.T != want[p.Target] || p.HBA != "vmhba2" {
			t.Errorf("path %+v, want T %d", p, want[p.Target])
		}
	}
	for _, tg := range r.Targets {
		w := want[tg.WWPN]
		switch {
		case w < 0 && tg.ESXT != nil:
			t.Errorf("%s: T %d, want none", tg.WWPN, *tg.ESXT)
		case w >= 0 && (tg.ESXT == nil || *tg.ESXT != w || tg.ESXHBA != "vmhba2"):
			t.Errorf("%s: %+v, want T%d", tg.WWPN, tg, w)
		}
	}
}
