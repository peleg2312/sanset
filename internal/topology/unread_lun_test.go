package topology

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// A device of an unread array says so on the list and the LUN page (NotRead),
// is found by the array filter, its delete check holds, and the array's
// known side (devices and hosts) reads back; a device of a read array has none.
func TestUnreadArrayLUNsAndHosts(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	pm := &unisphere.Inventory{Source: "u4p-1", Unread: []unisphere.UnreadArray{
		{Array: "000120000001", State: unisphere.UnreadNotRegistered, Reason: "no role on it", Since: time.Now()}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{PowerMax: []*unisphere.Inventory{pm}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	const naa = "naa.60000970000120000001533030303031"
	rows, total, err := s.ListLUNs(ctx, LUNFilter{Array: "000120000001"}, Page{Limit: 50})
	if err != nil || total == 0 || len(rows) == 0 {
		t.Fatalf("array filter finds the unread array's devices: %d %v", total, err)
	}
	for _, r := range rows {
		if r.NotRead == nil || r.NotRead.Array != "000120000001" || r.NotRead.State != unisphere.UnreadNotRegistered {
			t.Errorf("row %s: NotRead %+v", r.NAA, r.NotRead)
		}
	}
	l, err := s.LUN(ctx, naa)
	if err != nil || l.NotRead == nil || !strings.Contains(l.NotRead.Reason, "no role") {
		t.Fatalf("LUN detail NotRead: %+v %v", l, err)
	}
	var hold bool
	for _, h := range l.Delete.Hold {
		if strings.Contains(h, "000120000001 is not read") {
			hold = true
		}
	}
	if !hold || l.Delete.Verdict == "safe_to_unmask" {
		t.Errorf("delete check must hold on the unread array: %+v", l.Delete)
	}
	d, err := s.UnreadArrayDetail(ctx, PlatPowerMax, "000120000001", 10)
	if err != nil || d.LUNsTotal != total || len(d.LUNs) == 0 {
		t.Fatalf("detail %+v %v", d, err)
	}
	if d.HostsTotal != len(d.Hosts) {
		t.Errorf("hosts %+v", d)
	}
	none, err := s.UnreadArrayDetail(ctx, PlatPowerMax, "000199999999", 10)
	if err != nil || none.LUNsTotal != 0 || len(none.LUNs) != 0 {
		t.Errorf("another array: %+v %v", none, err)
	}
}
