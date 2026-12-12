package topology

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

func TestListVMs(t *testing.T) {
	s, _ := buildFixture(t)
	ctx := context.Background()
	tests := []struct {
		name  string
		f     VMFilter
		p     Page
		total int
		first string
	}{
		{"all by name", VMFilter{}, Page{Limit: 2}, 5, "app01"},
		{"desc", VMFilter{}, Page{Sort: "-name"}, 5, "mixed"},
		{"prefix", VMFilter{Q: "db"}, Page{}, 1, "db01"},
		{"vcenter", VMFilter{VC: "vc-b"}, Page{}, 1, "app01"},
		{"rdm users", VMFilter{HasRDM: true}, Page{}, 3, "db01"},
		{"problems", VMFilter{Problems: true}, Page{}, 2, "ghost"},
		{"like wildcards are literal", VMFilter{Q: "%"}, Page{}, 0, ""},
		{"bad sort falls back", VMFilter{}, Page{Sort: "name; DROP TABLE vms"}, 5, "app01"},
	}
	for _, tc := range tests {
		rows, total, err := s.ListVMs(ctx, tc.f, tc.p)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if total != tc.total || (tc.first != "" && rows[0].Name != tc.first) {
			t.Errorf("%s: total %d first %+v", tc.name, total, rows)
		}
	}
}

func TestVMDetail(t *testing.T) {
	s, _ := buildFixture(t)
	ctx := context.Background()
	d, err := s.VM(ctx, "vc-a", "db01")
	if err != nil {
		t.Fatal(err)
	}
	if d.Host != "esx-a1" || d.Cluster != "CL-PROD" || d.Datastore != "DS-01" || len(d.RDMs) != 1 || len(d.Paths) != 4 {
		t.Errorf("%+v", d)
	}
	if len(d.SharedDatastoreVMs) != 4 { // app01, ghost, mixed in vc-a and app01 in vc-b share LUN ...31
		t.Errorf("shared %v", d.SharedDatastoreVMs)
	}
	g, _ := s.VM(ctx, "vc-a", "ghost")
	if len(g.Issues) != 1 || g.Issues[0].Kind != "path_host_blind" {
		t.Errorf("ghost issues %+v", g.Issues)
	}
	if _, err := s.VM(ctx, "vc-a", "nope"); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("missing vm: %v", err)
	}
}

func TestHosts(t *testing.T) {
	s, _ := buildFixture(t)
	ctx := context.Background()
	rows, total, err := s.ListHosts(ctx, "", "", "CL-PROD", Page{Sort: "name"})
	if err != nil || total != 2 || rows[0].Name != "esx-a1" || rows[0].HBAs != 2 || rows[0].LUNs != 4 || rows[0].VMs != 2 {
		t.Fatalf("%v %d %+v", err, total, rows)
	}
	h, err := s.Host(ctx, "vc-a", "esx-a2")
	if err != nil || len(h.WWPNs) != 1 || len(h.VMNames) != 2 || len(h.Issues) != 2 {
		t.Fatalf("%v %+v", err, h)
	}
}

func TestLUNsAndDeleteCheck(t *testing.T) {
	s, _ := buildFixture(t)
	ctx := context.Background()
	_, total, err := s.ListLUNs(ctx, LUNFilter{Kind: "unused"}, Page{})
	if err != nil || total != 1 {
		t.Fatalf("unused: %d %v", total, err)
	}
	_, total, _ = s.ListLUNs(ctx, LUNFilter{Kind: "stale_rdm"}, Page{})
	if total != 1 {
		t.Errorf("stale rdm: %d", total)
	}
	// vc: LUNs a host of that vCenter sees (the LUN list's vCenter filter).
	for vc, want := range map[string]int{"vc-a": 4, "vc-b": 2, "nope": 0} {
		if _, total, err := s.ListLUNs(ctx, LUNFilter{VC: vc}, Page{}); err != nil || total != want {
			t.Errorf("vc %s: %d LUNs, want %d (%v)", vc, total, want, err)
		}
	}
	if _, total, _ := s.ListLUNs(ctx, LUNFilter{VC: "vc-b", Kind: "unused"}, Page{}); total != 0 {
		t.Errorf("vc-b unused: %d, want 0", total)
	}
	tests := []struct{ suffix, verdict string }{
		{"31", "in_use"},
		{"32", "in_use"},
		{"33", "do_not_delete"},
		{"ff", "check_first"}, // hosts see it, but no array SANset reads vouches for who else does
		{"ee", "remove_mapping_first"},
	}
	for _, tc := range tests {
		d, err := s.LUN(ctx, pfx+tc.suffix)
		if err != nil {
			t.Fatal(err)
		}
		if d.Delete.Verdict != tc.verdict || len(d.Delete.Missing) == 0 {
			t.Errorf("%s: %+v", tc.suffix, d.Delete)
		}
	}
	if _, err := s.LUN(ctx, "naa.nope"); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("missing lun: %v", err)
	}
}

func TestSummary(t *testing.T) {
	s, _ := buildFixture(t)
	sm, err := s.Summary(context.Background())
	if err != nil || sm.VMs != 5 || sm.Clusters != 2 || sm.LUNsByKind["conflict"] != 1 || sm.LUNsByKind["stale_rdm"] != 1 || sm.BuiltAt == "" {
		t.Fatalf("%v %+v", err, sm)
	}
}

// Names repeat across vCenters: every sort must end in a total order so that
// paging one row at a time lists each VM and host exactly once, vCenter order.
func TestListVMsHostsPagingTies(t *testing.T) {
	s, _ := buildFixture(t)
	ctx := context.Background()
	for _, sort := range []string{"", "name", "-name", "host", "cluster", "datastore", "rdms", "fabrics", "site"} {
		seen := map[string]bool{}
		_, total, _ := s.ListVMs(ctx, VMFilter{}, Page{Limit: 1, Sort: sort})
		for off := 0; off < total; off++ {
			rows, _, err := s.ListVMs(ctx, VMFilter{}, Page{Limit: 1, Offset: off, Sort: sort})
			if err != nil || len(rows) != 1 {
				t.Fatalf("vms sort %q off %d: %v %v", sort, off, rows, err)
			}
			k := rows[0].VC + "/" + rows[0].Name
			if seen[k] {
				t.Errorf("vms sort %q: %s twice", sort, k)
			}
			seen[k] = true
		}
		if len(seen) != total {
			t.Errorf("vms sort %q: %d distinct of %d", sort, len(seen), total)
		}
	}
	all, _, _ := s.ListVMs(ctx, VMFilter{}, Page{Limit: 500})
	for i := 1; i < len(all); i++ {
		if all[i-1].Name == all[i].Name && all[i-1].VC > all[i].VC {
			t.Errorf("same name %s: vCenter %s before %s", all[i].Name, all[i-1].VC, all[i].VC)
		}
	}
}
