package sim

import (
	"strings"
	"testing"
)

// The second-round PowerFlex modes change what the fake gateway answers.
func TestSimPF2FaultModesChangeAnswer(t *testing.T) {
	for _, tc := range []struct {
		mode, path, want string
	}{
		{FaultPFUnnamed, "/api/types/Volume/instances", `"name":null`},
		{FaultPFDupSDCName, "/api/types/Sdc/instances", `"osType":"Esx","sdcIp":"10.2.0.1"`},
	} {
		e := New(Small, 1)
		before := pfAnswer(t, e.PowerFlex(0), "GET", tc.path, "")
		e.SetFaults(tc.mode)
		after := pfAnswer(t, e.PowerFlex(0), "GET", tc.path, "")
		if strings.Contains(before, tc.want) || !strings.Contains(after, tc.want) {
			t.Errorf("%s: want %s only with the mode:\nafter %.400s", tc.mode, tc.want, after)
		}
	}
	e := New(Small, 1)
	e.SetFaults(FaultPFTokenExpiry)
	h := e.PowerFlex(1)
	var last string
	for range pfTokenCalls + 1 {
		last = pfAnswer(t, h, "GET", "/api/types/System/instances", "")
	}
	if !strings.Contains(last, "Forbidden") {
		t.Errorf("%s: call past the session: %.200s", FaultPFTokenExpiry, last)
	}
}

// pflex-token-expiry: 3.6 (401), 4.x 403 and 4.x HTML login page all log in again.
func TestSimPFTokenExpiry(t *testing.T) {
	t.Setenv("SIM_PW", "x")
	for _, idx := range []int{0, 1, 2} {
		e := New(Small, 1)
		e.SetFaults(FaultPFTokenExpiry)
		r, err := pfCycle(t, e, idx)
		if err != nil || !r.Pull.OK || r.Pull.Progress != 1 {
			t.Errorf("system %d: ok=%v progress=%v err=%v", idx, r.Pull.OK, r.Pull.Progress, err)
		}
	}
}

// pflex-unnamed-volumes: unnamed volumes are named by their id.
func TestSimPFUnnamed(t *testing.T) {
	t.Setenv("SIM_PW", "x")
	e := New(Small, 1)
	e.SetFaults(FaultPFUnnamed)
	r, err := pfCycle(t, e, 0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, v := range r.Inventory.Volumes {
		if v.Name == "" || strings.TrimSpace(v.Name) != v.Name {
			t.Errorf("volume %s: name %q", v.ID, v.Name)
		}
		if v.Name == v.ID {
			n++
		}
	}
	if n != 2 {
		t.Errorf("%d volumes named by id, want 2", n)
	}
}

// pflex-dup-sdc-names: volume 1 is mapped to an ESXi and a Linux SDC of one
// name (the topology keeps both: TestPowerFlexDuplicateSDCNames).
func TestSimPFDupSDCName(t *testing.T) {
	t.Setenv("SIM_PW", "x")
	e := New(Small, 1)
	e.SetFaults(FaultPFDupSDCName)
	r, err := pfCycle(t, e, 0)
	if err != nil {
		t.Fatal(err)
	}
	name := map[string]string{}
	for _, s := range r.Inventory.SDCs {
		name[s.ID] = s.Name
	}
	v := r.Inventory.Volumes[1]
	// Its last two mappings (after the ESXi SDCs a datastore volume has).
	n := len(v.SDCs)
	if n < 2 || name[v.SDCs[n-2]] != name[v.SDCs[n-1]] {
		t.Errorf("volume 1 SDCs %v", v.SDCs)
	}
}
