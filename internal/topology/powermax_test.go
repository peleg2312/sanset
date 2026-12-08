package topology

import (
	"context"
	"path/filepath"
	"strings"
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

	// A device no host sees and in no storage group still has a page, and
	// is never called safe: SRDF and SnapVX are read per storage group.
	o, err := s.LUN(ctx, "naa.6000097000012000000153303030ffff")
	if err != nil {
		t.Fatalf("array-only device: %v", err)
	}
	if o.Kind != KindNoHost || o.PowerMax == nil || o.PowerMax.Device != "000FF" || o.SizeBytes != 1<<30 {
		t.Errorf("array-only device %+v pm %+v", o.LUNRow, o.PowerMax)
	}
	if o.Delete.Verdict != "check_first" || len(o.Delete.Hold) != 1 || !strings.Contains(o.Delete.Hold[0], "no storage group") {
		t.Errorf("array-only device check %+v", o.Delete)
	}
	rc, err := s.Reclaim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var found *ReclaimItem
	for i, it := range rc.Items {
		if it.Ref == o.NAA {
			found = &rc.Items[i]
		}
	}
	if found == nil || found.Kind != "lun" || found.Name != "000FF" || found.Safe || found.Detail != "in no storage group, no host" {
		t.Errorf("reclaim item %+v", found)
	}
}

// SRDF/Metro: the R2 device answers with the R1's WWN, so hosts see one NAA
// for two devices on two arrays. The LUN's device is the R1 (the identity's
// owner), even when the R2's Unisphere or array sorts first.
func TestPowerMaxMetroLUNTakesOwnDevice(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	const naa = "naa.60000970000120000001533030303032"
	r2 := &unisphere.Inventory{Source: "u4p-1", Arrays: []unisphere.ArrayInventory{{Array: "000120000009", Volumes: []unisphere.Volume{
		{ID: "00A00", NAA: naa, SizeBytes: 512 << 30, SGs: []string{"SG_DB01_R2"}, Borrowed: true},
	}}}}
	r1 := &unisphere.Inventory{Source: "u4p-2", Arrays: []unisphere.ArrayInventory{{Array: "000120000001", Volumes: []unisphere.Volume{
		{ID: "00032", NAA: naa, SizeBytes: 512 << 30, SGs: []string{"SG_DB01"}},
	}}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{PowerMax: []*unisphere.Inventory{r2, r1}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	l, err := s.LUN(ctx, naa)
	if err != nil {
		t.Fatal(err)
	}
	if l.Array != "000120000001" || l.Device != "00032" || l.PowerMax == nil || l.PowerMax.Array != "000120000001" || l.PowerMax.Unisphere != "u4p-2" {
		t.Errorf("lun %+v pm %+v, want the R1 000120000001/00032", l.LUNRow, l.PowerMax)
	}
	// The R2 is listed as the pair, and "can I remove" holds for it.
	if p := l.PowerMax.Pairs; len(p) != 1 || p[0].Array != "000120000009" || p[0].Device != "00A00" || p[0].Unisphere != "u4p-1" || len(p[0].StorageGroups) != 1 || p[0].StorageGroups[0] != "SG_DB01_R2" {
		t.Errorf("pairs %+v, want the R2 000120000009/00A00 in SG_DB01_R2", l.PowerMax.Pairs)
	}
	var pairHold bool
	for _, h := range l.Delete.Hold {
		pairHold = pairHold || strings.Contains(h, "Device 00A00 on array 000120000009 (in storage group SG_DB01_R2)")
	}
	if !pairHold || verdictRank(l.Delete.Verdict) < verdictRank("replicated") {
		t.Errorf("delete check %+v, want the pair as a replicated hold", l.Delete)
	}
	rows, err := s.VMPath(ctx, "vc-a", "db01")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.NAA == naa && (r.Array != "000120000001" || r.Device != "00032") {
			t.Errorf("path row %+v, want the R1", r)
		}
	}
}
