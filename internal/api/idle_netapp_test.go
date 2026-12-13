package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestLoadIdleClusterPerfStopped: a NetApp cluster whose Harvest perf
// stopped (sansim -fault ontap-perf-stopped) still has 30 days of old
// numbers, all low. Its LUNs and volumes were listed as idle, ready to
// reclaim; they are "no data" now.
func TestLoadIdleClusterPerfStopped(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), p, ex, topology.Inputs{}); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(p); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	lun := func(c, v string) map[string]string {
		return map[string]string{"cluster": c, "svm": "svm1", "volume": "vol1", "lun": "lun1", "value": v}
	}
	vol := func(c, v string) map[string]string {
		return map[string]string{"cluster": c, "svm": "svm1", "volume": "nas1", "value": v}
	}
	for _, tc := range []struct {
		name   string
		live   []map[string]string
		rows   int
		nodata int
	}{
		{"both measured", []map[string]string{{"cluster": "na1", "value": "1"}, {"cluster": "na2", "value": "1"}}, 4, 0},
		{"na2 perf stopped", []map[string]string{{"cluster": "na1", "value": "1"}}, 2, 2},
		{"no perf at all", nil, 0, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm := httptest.NewServer(fakeVM{
				"max_over_time(lun_total_ops":      {lun("na1", "0"), lun("na2", "0")},
				"count_over_time(lun_total_ops":    {lun("na1", "288"), lun("na2", "288")},
				"lun_size[":                        {lun("na1", "1e12"), lun("na2", "1e12")},
				"max_over_time(volume_total_ops":   {vol("na1", "0"), vol("na2", "0")},
				"count_over_time(volume_total_ops": {vol("na1", "288"), vol("na2", "288")},
				"volume_size[":                     {vol("na1", "2e12"), vol("na2", "2e12")},
				"last_over_time(lun_total_ops":     tc.live,
				"last_over_time(volume_total_ops":  tc.live,
			})
			defer vm.Close()
			h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()
			var r idleResp
			if code := get(t, h, "/api/reclaim/idle?platform=netapp&limit=50", &r); code != 200 {
				t.Fatalf("code %d", code)
			}
			if len(r.Rows) != tc.rows || r.NoData["netapp"] != tc.nodata {
				t.Errorf("rows %d nodata %v, want %d %d: %+v", len(r.Rows), r.NoData, tc.rows, tc.nodata, r.Rows)
			}
		})
	}
}
