package sim

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func simGet(t *testing.T, h http.Handler, path string) []map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	var out []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s: %v %s", path, err, rec.Body.String())
	}
	return out
}

// The pool settings, maintenance type, limit and Metro faults change only
// their own object; without them every pool sends Dell's defaults.
func TestPFRiskFaultModes(t *testing.T) {
	clean := New(Small, 1)
	h := clean.powerFlexBase(0)
	pools := simGet(t, h, "/api/types/StoragePool/instances")
	if len(pools) == 0 || pools[0]["rebuildIoPriorityPolicy"] != "limitNumOfConcurrentIos" || pools[0]["capacityAlertCriticalThreshold"] != float64(90) {
		t.Fatalf("clean pool: %v", pools)
	}
	for _, s := range simGet(t, h, "/api/types/Sds/instances") {
		if s["maintenanceType"] == "InstantMaintenance" {
			t.Fatalf("clean SDS: %v", s)
		}
	}
	e := New(Small, 1)
	if err := e.SetFaults(FaultPFVolumeLimit + "," + FaultPFRebuildOff + "," + FaultPFSDSMaint + "," + FaultMetroBias); err != nil {
		t.Fatal(err)
	}
	h = e.powerFlexBase(0)
	if p := simGet(t, h, "/api/types/StoragePool/instances")[0]; strings.ToLower(toStr(p["rebuildEnabled"])) != "false" {
		t.Errorf("rebuild: %v", p)
	}
	inst := 0
	for _, s := range simGet(t, h, "/api/types/Sds/instances") {
		if s["maintenanceType"] == "InstantMaintenance" {
			inst++
		}
	}
	if inst != 1 {
		t.Errorf("instant maintenance SDSs: %d", inst)
	}
	for _, v := range simGet(t, h, "/api/types/Volume/instances") {
		if v["id"] != PFVolumeID(0, 1) {
			continue
		}
		for _, m := range v["mappedSdcInfo"].([]any) {
			if m.(map[string]any)["limitIops"] != float64(pfSimLimitIOPS) {
				t.Errorf("mapping: %v", m)
			}
		}
	}
	g := e.metroGroup(1, 10, map[string]any{})
	if g["metro"] != true || g["biasEffective"] != true || !e.metroBias(1) || e.metroBias(0) {
		t.Errorf("metro: %v", g)
	}
	if g := clean.metroGroup(1, 10, map[string]any{}); g["witnessConfigured"] != false || clean.metroBias(1) {
		t.Errorf("clean metro: %v", g)
	}
}
