package api

import (
	"net/http/httptest"
	"testing"
)

// vmstats and groupstats carry the 4-week normals when the store has them,
// and leave them out when it does not.
func TestStatsNormals(t *testing.T) {
	vm := httptest.NewServer(fakeVM{
		"avg_over_time(sanset_vm_write_latency_ms":                                  {{"vc": "vc-a", "vm": "db01", "value": "4"}, {"vc": "vc-a", "vm": "ghost", "value": "9"}},
		"quantile_over_time(0.5, sanset_vm_write_latency_ms":                        {{"vc": "vc-a", "vm": "db01", "value": "1.5"}},
		"quantile_over_time(0.5, sanset_vm_read_latency_ms":                         {{"vc": "vc-a", "vm": "db01", "value": "0.8"}},
		"avg_over_time(sanset_powermax_storage_group_write_response_time":           {{"array": "0786", "id": "SG_A", "value": "3"}},
		"quantile_over_time(0.5, sanset_powermax_storage_group_write_response_time": {{"array": "0786", "id": "SG_A", "value": "0.9"}},
	})
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(fixtureDB(t)); err != nil {
		t.Fatal(err)
	}
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()

	var vs map[string]*VMStat
	if code := get(t, h, "/api/vmstats?vm=vc-a/db01&vm=vc-a/ghost", &vs); code != 200 {
		t.Fatalf("vmstats code %d", code)
	}
	w := vs["vc-a/db01"]
	if w == nil || w.Write == nil || *w.Write != 4 || w.WriteNormal == nil || *w.WriteNormal != 1.5 || w.ReadNormal == nil || *w.ReadNormal != 0.8 {
		t.Errorf("db01 %+v", w)
	}
	if d := vs["vc-a/ghost"]; d == nil || d.Write == nil || d.WriteNormal != nil || d.ReadNormal != nil {
		t.Errorf("ghost has no normal yet: %+v", d)
	}

	var gs map[string]*VMStat
	if code := get(t, h, "/api/groupstats?g=0786/SG_A&g=0786/SG_B", &gs); code != 200 {
		t.Fatalf("groupstats code %d", code)
	}
	if a := gs["0786/SG_A"]; a == nil || a.Write == nil || *a.Write != 3 || a.WriteNormal == nil || *a.WriteNormal != 0.9 || a.ReadNormal != nil {
		t.Errorf("SG_A %+v", a)
	}
	if b := gs["0786/SG_B"]; b == nil || b.WriteNormal != nil {
		t.Errorf("SG_B %+v", b)
	}
}
