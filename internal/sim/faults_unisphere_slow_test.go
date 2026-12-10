package sim

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

// unisphere-slow-sg: StorageGroup answers wait in proportion to the window
// asked, the last array's volume list waits, everything else is quick.
func TestUnisphereSlowSG(t *testing.T) {
	defer func(h, v time.Duration) { UniSlowPerHour, UniSlowVolumes = h, v }(UniSlowPerHour, UniSlowVolumes)
	UniSlowPerHour, UniSlowVolumes = 120*time.Millisecond, 300*time.Millisecond
	took := func(h http.Handler, path string) time.Duration {
		r := httptest.NewRequest("GET", path, nil)
		r.SetBasicAuth("sim", "x")
		w := httptest.NewRecorder()
		t0 := time.Now()
		h.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Errorf("%s: %d", path, w.Code)
		}
		return time.Since(t0)
	}
	var ids []string
	e := New(Small, 1)
	for a := range e.ArrayIDs {
		if a%e.Scale.Unispheres == 0 {
			ids = append(ids, e.ArrayIDs[a])
		}
	}
	sg := func(filter string) string {
		p := "/univmax/rest/v1/systems/" + ids[0] + "/performance-categories/StorageGroup"
		if filter != "" {
			p += "?filter=" + url.QueryEscape(filter)
		}
		return p
	}
	vols := "/univmax/rest/v1/systems/" + ids[len(ids)-1] + "/volumes"
	for _, tc := range []struct {
		fault    bool
		path     string
		min, max time.Duration
	}{
		// Fast cases allow 400 ms: -race on a busy 4-core box took 129 ms.
		{false, sg("time_range eq 4"), 0, 400 * time.Millisecond},
		{false, vols, 0, 400 * time.Millisecond},
		{true, sg("time_range eq 4"), 480 * time.Millisecond, 2 * time.Second},
		{true, sg(""), 10 * time.Millisecond, 400 * time.Millisecond},
		{true, vols, 300 * time.Millisecond, 2 * time.Second},
	} {
		e := New(Small, 1)
		if tc.fault {
			if err := e.SetFaults(FaultUniSlowSG); err != nil {
				t.Fatal(err)
			}
		}
		if d := took(e.Unisphere(0), tc.path); d < tc.min || d > tc.max {
			t.Errorf("fault %v %s took %v, want %v..%v", tc.fault, tc.path, d, tc.min, tc.max)
		}
	}
}

// unisphere-slow-array: the first array of unisphere-1 answers a whole
// category slowly and an id batch in proportion; other arrays are quick.
func TestUnisphereSlowArray(t *testing.T) {
	defer func(a time.Duration, g int) { UniSlowArrayAll, UniSlowArrayGroups = a, g }(UniSlowArrayAll, UniSlowArrayGroups)
	UniSlowArrayAll, UniSlowArrayGroups = 400*time.Millisecond, 100
	e := New(Small, 1)
	if err := e.SetFaults(FaultUniSlowArray); err != nil {
		t.Fatal(err)
	}
	h := e.Unisphere(0)
	var ids []string
	for a := range e.ArrayIDs {
		if a%e.Scale.Unispheres == 0 {
			ids = append(ids, e.ArrayIDs[a])
		}
	}
	took := func(path string) time.Duration {
		r := httptest.NewRequest("GET", path, nil)
		r.SetBasicAuth("sim", "x")
		w := httptest.NewRecorder()
		t0 := time.Now()
		h.ServeHTTP(w, r)
		return time.Since(t0)
	}
	base := "/univmax/rest/v1/systems/" + ids[0] + "/performance-categories/StorageGroup"
	if d := took(base); d < UniSlowArrayAll {
		t.Errorf("whole read took %v, want >= %v", d, UniSlowArrayAll)
	}
	batch := "?filter=" + url.QueryEscape("id in (A;B;C;D;E)")
	if d := took(base + batch); d >= UniSlowArrayAll/4 {
		t.Errorf("5-group batch took %v, want about %v", d, UniSlowArrayAll*5/100)
	}
	if len(ids) > 1 {
		if d := took("/univmax/rest/v1/systems/" + ids[1] + "/performance-categories/StorageGroup"); d >= UniSlowArrayAll/4 {
			t.Errorf("another array took %v", d)
		}
	}
}
