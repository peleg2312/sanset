package topology

import (
	"context"
	"database/sql"
	"maps"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// TestIssueCountsAt: the summary for one site counts that site's issues, not
// every site's (Home with a site picked said "427 VMs on one fabric").
func TestIssueCountsAt(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	pm := &unisphere.Inventory{Source: "u4p-1", Arrays: []unisphere.ArrayInventory{{Array: "000120000001", Volumes: []unisphere.Volume{
		{ID: "00031", NAA: "naa.60000970000120000001533030303031", SizeBytes: 2 << 40},
	}}}}
	cfg := &config.Config{Sites: []config.Site{{Name: "maof", Match: []string{"VC-A"}}, {Name: "fn"}},
		Sources: []config.Source{{Name: "kup", Site: "fn"}}}
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(ctx, path, ex, Inputs{PowerMax: []*unisphere.Inventory{pm}, Sites: cfg.SiteRules(), VCSource: "kup"}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM issues`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO issues (kind, vc, object, detail) VALUES
 ('single_fabric', 'vc-a', 'vm1', ''), ('single_fabric', 'vc-b', 'vm2', ''), ('single_fabric', 'vc-b', 'vm3', ''),
 ('rdm_no_hosts', '', 'naa.60000970000120000001533030303031', ''),
 ('zone_member_unresolved', '', 'fn/B/20/z_esx1', ''),
 ('powerflex_volume_unmapped', '', 'pflex-x/vol1', '')`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for site, want := range map[string]map[string]int{
		"maof": {"single_fabric": 1, "rdm_no_hosts": 1},
		"fn":   {"single_fabric": 2, "zone_member_unresolved": 1},
	} {
		got, err := s.IssueCountsAt(ctx, site)
		if err != nil || !maps.Equal(got, want) {
			t.Errorf("%s: %v %v, want %v", site, got, err, want)
		}
		sm, err := s.SummaryAt(ctx, site)
		if err != nil || !maps.Equal(sm.Issues, want) {
			t.Errorf("summary at %s: %v %v", site, sm.Issues, err)
		}
	}
	if all, _ := s.SummaryAt(ctx, ""); all.Issues["single_fabric"] != 3 || all.Issues["powerflex_volume_unmapped"] != 1 {
		t.Errorf("every site: %v", all.Issues)
	}
}
