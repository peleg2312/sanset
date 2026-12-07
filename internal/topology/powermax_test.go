package topology

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// The PowerMax device behind a LUN gives the path its array, device and
// storage groups, and the LUN page its size and array.
func TestPowerMaxJoin(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	pm := &unisphere.Inventory{Source: "u4p-1", Arrays: []unisphere.ArrayInventory{{Array: "000120000001", Volumes: []unisphere.Volume{
		{ID: "00031", Name: "ds01", NAA: "naa.60000970000120000001533030303031", SizeBytes: 2 << 40, SGs: []string{"SG_ESX_PROD"}},
		{ID: "00032", NAA: "naa.60000970000120000001533030303032", SizeBytes: 512 << 30, SGs: []string{"SG_DB01", "SG_PARENT"}},
		{ID: "000FF", NAA: "naa.6000097000012000000153303030ffff", SizeBytes: 1 << 30}, // not seen by any host
	}}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	st, err := Build(context.Background(), path, ex, Inputs{PowerMax: []*unisphere.Inventory{pm}})
	if err != nil {
		t.Fatal(err)
	}
	if st.PowerMaxVolumes != 3 || st.PowerMaxLinked != 2 {
		t.Errorf("stats %+v", st)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	rows, err := s.VMPath(ctx, "vc-a", "db01")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]PathRow{}
	for _, r := range rows {
		got[r.NAA] = r
	}
	rdm := got["naa.60000970000120000001533030303032"]
	if rdm.Array != "000120000001" || rdm.Device != "00032" || len(rdm.StorageGroups) != 2 {
		t.Errorf("rdm row %+v", rdm)
	}
	l, err := s.LUN(ctx, "naa.60000970000120000001533030303032")
	if err != nil {
		t.Fatal(err)
	}
	if l.SizeBytes != 512<<30 || l.Array != "000120000001" || l.Device != "00032" || l.PowerMax == nil || l.PowerMax.StorageGroups[0] != "SG_DB01" {
		t.Errorf("lun %+v pm %+v", l.LUNRow, l.PowerMax)
	}
}
