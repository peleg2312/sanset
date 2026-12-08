package topology

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

func configHistory(sw, fabric string, idx int, end time.Time, days int) *mds.ConfigHistory {
	h := &mds.ConfigHistory{Switch: sw, Fabric: fabric}
	zones := []mds.Zone{{Name: "z_a", Members: []string{"10:00:00:00:c9:00:00:01", "50:00:09:73:00:00:00:00", "50:00:09:73:00:00:00:01"}},
		{Name: "z_b", Members: []string{"10:00:00:00:c9:00:00:02", "50:00:09:73:00:00:00:00", "50:00:09:73:00:00:00:01"}}}
	for d := days - 1; d >= 0; d-- {
		at := end.Add(-time.Duration(d) * 24 * time.Hour)
		text := mds.CleanConfig(mds.SampleConfig(mds.SampleSpec{Switch: sw, Fabric: fabric, Index: idx, VSAN: 10, Ports: 8,
			Zones: zones, Day: int(at.Unix() / 86400)}))
		h.Copies = append(h.Copies, &mds.ConfigCopy{Switch: sw, Fabric: fabric, At: at, Text: text})
	}
	return h
}

func TestConfigDiffsAndChanges(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "topology.db")
	t0 := time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC)
	e := smallEstate()
	e.in.At = t0
	e.in.Configs = []*mds.ConfigHistory{configHistory("mds-a1", "A", 0, t0.Add(-time.Hour), 5), configHistory("mds-b1", "", 1, t0.Add(-time.Hour), 5)}
	st, err := Build(ctx, path, e.ex, e.in)
	if err != nil {
		t.Fatal(err)
	}
	if st.Changes == 0 {
		t.Fatal("no config changes recorded on the first build")
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	diffs, err := s.ConfigDiffs(ctx, "mds-a1", "", true, 0)
	if err != nil || len(diffs) != 4 {
		t.Fatalf("diffs %d %v", len(diffs), err)
	}
	if d := diffs[0]; d.Day != "2026-12-08" || d.PrevDay != "2026-12-07" || !strings.HasPrefix(d.Diff, "--- mds-a1 2026-12-07\n+++ mds-a1 2026-12-08") || len(d.Items) == 0 {
		t.Errorf("newest diff %+v", d)
	}
	copies, _ := s.ConfigCopies(ctx, "mds-a1")
	latest, _ := s.LatestConfigs(ctx)
	if len(copies) != 5 || latest["mds-b1"].Fabric != "B" || !strings.Contains(latest["mds-a1"].Text, "<masked>") {
		t.Errorf("copies %d latest %+v", len(copies), latest["mds-b1"].Fabric)
	}
	cp, err := s.Changes(ctx, ChangeQuery{Kinds: []string{ChangeConfig}, Refs: []string{"switch:mds-a1"}}, Page{Limit: 50})
	if err != nil || cp.Total != 4 {
		t.Fatalf("config changes %v %v", cp, err)
	}
	if r := cp.Rows[0]; r.At != "2026-12-08T01:00:00Z" || r.Since != "2026-12-07T01:00:00Z" || !strings.HasPrefix(r.Detail, "mds-a1 running config: ") {
		t.Errorf("change row %+v", r)
	}
	s.Close()

	// Next build with one more day: one new row each, history not doubled.
	e = smallEstate()
	e.in.At = t0.Add(24 * time.Hour)
	e.in.Configs = []*mds.ConfigHistory{configHistory("mds-a1", "A", 0, t0.Add(23*time.Hour), 6), configHistory("mds-b1", "B", 1, t0.Add(23*time.Hour), 6)}
	if _, err := Build(ctx, path, e.ex, e.in); err != nil {
		t.Fatal(err)
	}
	s, _ = Open(path)
	defer s.Close()
	cp, _ = s.Changes(ctx, ChangeQuery{Kinds: []string{ChangeConfig}}, Page{Limit: 50})
	if cp.Total != 10 {
		t.Errorf("after a second build: %d config changes, want 10", cp.Total)
	}
}
