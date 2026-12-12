package sim

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestNetAppHealthFault: with netapp-health, ntap-01's Harvest shows a broken
// disk on -01, no spare on -02, a reconstructing disk, the overcommitted
// aggr9_01 with its three filling LUN volumes, and HA partners everywhere.
func TestNetAppHealthFault(t *testing.T) {
	for _, tc := range []struct {
		fault                                  string
		broken, rebuild, spares02, fill, aggr9 int
	}{
		{"", 0, 0, 2, 0, 0},
		{FaultNetAppHealth, 1, 1, 0, 3, 1},
	} {
		e := New(Small, 1)
		if tc.fault != "" {
			if err := e.SetFaults(tc.fault); err != nil {
				t.Fatal(err)
			}
		}
		rec := httptest.NewRecorder()
		e.harvestBase(0).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		var broken, rebuild, spares02, fill, aggr9, partners int
		for _, p := range parseProm(rec.Body.Bytes()) {
			switch p.name {
			case "disk_labels":
				if p.l["container_type"] == "broken" {
					broken++
				}
				if p.l["state"] == "reconstructing" {
					rebuild++
				}
				if p.l["container_type"] == "spare" && p.l["node"] == "ntap-01-02" {
					spares02++
				}
			case "volume_labels":
				if p.l["aggr"] == "aggr9_01" {
					fill++
				}
			case "aggr_labels":
				if p.l["aggr"] == "aggr9_01" {
					aggr9++
				}
			case "node_labels":
				if p.l["ha_partner"] != "" {
					partners++
				}
			}
		}
		if broken != tc.broken || rebuild != tc.rebuild || spares02 != tc.spares02 || fill != tc.fill || aggr9 != tc.aggr9 || partners == 0 {
			t.Errorf("fault %q: broken %d rebuild %d spares on -02 %d fill vols %d aggr9_01 %d partners %d", tc.fault, broken, rebuild, spares02, fill, aggr9, partners)
		}
	}
}
