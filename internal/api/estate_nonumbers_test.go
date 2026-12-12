package api

import "testing"

// unisphere-1's 5 arrays lacked the SG WriteResponseTime field and one array
// was broken: Home said "18 PowerMax" and dropped them. Every array of the
// topology is listed; those without latency now are NoNumbers.
func TestEstateArraysWithoutNumbers(t *testing.T) {
	arrays := map[string]*ArrayHealth{"000120000001": {Array: "000120000001", Groups: 3, IOPS: 900}}
	known := map[string]string{"000120000001": "unisphere-2", "000120000002": "unisphere-1", "000120000003": "unisphere-1", "": "x"}
	gIOPS := map[string]float64{"000120000001/sg1": 900, "000120000002/sg1": 40, "000120000002/sg2": 60}
	addNoNumbers(arrays, known, gIOPS)
	if len(arrays) != 3 {
		t.Fatalf("arrays %v, want 3", arrays)
	}
	if a := arrays["000120000001"]; a.NoNumbers || a.IOPS != 900 {
		t.Errorf("array with numbers changed: %+v", a)
	}
	if a := arrays["000120000002"]; a == nil || !a.NoNumbers || a.IOPS != 100 {
		t.Errorf("no latency, some IOPS: %+v", a)
	}
	if a := arrays["000120000003"]; a == nil || !a.NoNumbers || a.IOPS != 0 {
		t.Errorf("broken array: %+v", a)
	}
}
