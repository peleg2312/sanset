package sim

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestSetFaults(t *testing.T) {
	e := &Estate{}
	if err := e.SetFaults("kup-partial, empty-list"); err != nil || !e.Fault(FaultKupPartial) || !e.Fault(FaultEmptyList) || e.Fault(FaultUCSEmpty) {
		t.Fatalf("SetFaults: %v %v", err, e.faults)
	}
	if err := e.SetFaults("nope"); err == nil {
		t.Fatal("unknown fault accepted")
	}
}

func TestFaultHandlers(t *testing.T) {
	e := New(Small, 1)
	if err := e.SetFaults(strings.Join(FaultModes, ",")); err != nil {
		t.Fatal(err)
	}
	delete(e.faults, FaultUniWrongPassword) // faults_conn3.go: refuses or cuts every call, tested alone
	delete(e.faults, FaultPFWrongPassword)
	delete(e.faults, FaultUniConnClose)
	delete(e.faults, FaultUniClassicOnly) // faults_uniclassic.go: no enhanced API at all, tested alone
	delete(e.faults, FaultPFOldPaths)     // faults_pflex4.go: hides the type lists, tested alone
	get := func(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.SetBasicAuth("sim", "x")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := get(e.PowerFlex(0), "GET", "/api/types/Volume/instances", ""); strings.TrimSpace(w.Body.String()) != "[]" {
		t.Errorf("pflex-01 volumes %q", w.Body.String()[:min(40, w.Body.Len())])
	}
	if w := get(e.PowerFlex(1%max(Small.PowerFlex, 1)), "GET", "/api/types/Volume/instances", ""); Small.PowerFlex > 1 && w.Body.Len() < 10 {
		t.Error("other PowerFlex systems must keep their volumes")
	}
	var arrays []int
	for a := range e.ArrayIDs {
		if a%e.Scale.Unispheres == 0 {
			arrays = append(arrays, a)
		}
	}
	u := e.Unisphere(0)
	first := e.ArrayIDs[arrays[0]]
	if w := get(u, "GET", "/univmax/rest/v1/systems/"+first+"/volumes", ""); strings.TrimSpace(w.Body.String()) != "[]" {
		t.Errorf("empty-list array %s: %d %q", first, w.Code, w.Body.String()[:min(40, w.Body.Len())])
	}
	broken := 0
	for i := range e.Scale.Unispheres {
		for a := range e.ArrayIDs {
			if a%e.Scale.Unispheres == i && get(e.Unisphere(i), "GET", "/univmax/rest/v1/systems/"+e.ArrayIDs[a]+"/volumes?select=id", "").Code == 500 {
				broken++
			}
		}
	}
	if broken != 1 {
		t.Errorf("%d arrays answer 500, want 1", broken)
	}
	w := get(e.UCSCentral(), "POST", "/xmlIM/central-mgr", `<configResolveClass cookie="c" classId="adaptorHostFcIf"/>`)
	if strings.Contains(w.Body.String(), `compute/sys-1001/`) || !strings.Contains(w.Body.String(), "adaptorHostFcIf dn") && e.Scale.UCSDomains > 1 {
		t.Error("ucs-01 must have no vHBAs, the others theirs")
	}
	joined := `{"ins_api":{"type":"cli_show","input":"show interface ;show flogi database ;show zoneset active ;show version"}}`
	w = get(e.MDS(0), "POST", "/ins", joined)
	var ans struct {
		API struct {
			Outputs struct {
				Output []json.RawMessage `json:"output"`
			} `json:"outputs"`
		} `json:"ins_api"`
	}
	json.Unmarshal(w.Body.Bytes(), &ans)
	if n := len(ans.API.Outputs.Output); n != 2 {
		t.Errorf("joined call with the refused command: %d outputs, want 2", n)
	}
}

func TestTruncateExport(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(dir+"/vc-a.json", []byte(`{"vc":"vc-a","esx":{}}`), 0o644)
	os.WriteFile(dir+"/vc-b.json", []byte(`{"vc":"vc-b"}`), 0o644)
	f, err := TruncateExport(dir)
	if err != nil || !strings.HasSuffix(f, "vc-a.json") {
		t.Fatal(f, err)
	}
	var v any
	if b, _ := os.ReadFile(f); json.Unmarshal(b, &v) == nil {
		t.Error("cut file still parses")
	}
}

// rollout: every other switch and the first cluster's hosts report the new
// version; only those hosts' HBAs flap.
func TestRolloutFault(t *testing.T) {
	e := New(Small, 1)
	if e.switchVersion(0) != simNXOS || e.kupExports()[e.Hosts[0].VC].ESX[e.Hosts[0].Name].Build != simESXi {
		t.Fatal("versions changed without the fault")
	}
	if err := e.SetFaults(FaultRollout); err != nil {
		t.Fatal(err)
	}
	if e.switchVersion(0) != simNXOSNew || e.switchVersion(1) != simNXOS {
		t.Errorf("switch versions: %s %s", e.switchVersion(0), e.switchVersion(1))
	}
	x := e.kupExports()
	newHosts, flaps := 0, map[bool]int{}
	for _, h := range e.Hosts {
		in := h.Cluster == e.Hosts[0].Cluster
		if b := x[h.VC].ESX[h.Name].Build; (b == simESXiNew) != in {
			t.Fatalf("host %s build %s", h.Name, b)
		}
		if in {
			newHosts++
		}
		for now := int64(0); now < 3600; now += 300 {
			if e.rolloutFlap(h.HBA[0], now) {
				flaps[in]++
			}
		}
	}
	if newHosts == 0 || flaps[true] == 0 || flaps[false] != 0 {
		t.Errorf("rollout hosts %d, flaps %v", newHosts, flaps)
	}
}

// field-drift renames PercentBusy on unisphere-1's FEPort answers once it starts.
func TestFieldDriftFault(t *testing.T) {
	e := New(Small, 1)
	if err := e.SetFaults(FaultFieldDrift); err != nil {
		t.Fatal(err)
	}
	fe := func(idx int) string {
		var a int
		for a = range e.ArrayIDs {
			if a%e.Scale.Unispheres == idx {
				break
			}
		}
		r := httptest.NewRequest("GET", "/univmax/rest/v1/systems/"+e.ArrayIDs[a]+"/performance-categories/FEPort", nil)
		r.SetBasicAuth("sim", "x")
		w := httptest.NewRecorder()
		e.Unisphere(idx).ServeHTTP(w, r)
		return w.Body.String()
	}
	if b := fe(0); !strings.Contains(b, `"PercentBusy"`) {
		t.Fatalf("renamed before it starts: %.200s", b)
	}
	old := FieldDriftAfter
	FieldDriftAfter = 0
	defer func() { FieldDriftAfter = old }()
	if b := fe(0); strings.Contains(b, `"PercentBusy"`) || !strings.Contains(b, `"PercentBusyPct"`) {
		t.Fatalf("not renamed: %.200s", b)
	}
	if e.Scale.Unispheres > 1 && !strings.Contains(fe(1), `"PercentBusy"`) {
		t.Fatal("other Unispheres must keep the field")
	}
}
