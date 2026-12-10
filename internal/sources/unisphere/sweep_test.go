package unisphere

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sched"
	"github.com/peleg2312/sanset/internal/sim"
)

func TestVersionDecode(t *testing.T) {
	for _, tc := range []struct {
		name, body, api string
		enhanced        bool
	}{
		{"10.1 text", `{"version":"T10.1.0.468","api_version":"101","supported_api_versions":["101","100","92"]}`, "101", true},
		{"api number", `{"version":"V10.0.0.1","api_version":100,"supported_api_versions":[100,92]}`, "100", false},
		{"no api, supported only", `{"version":"T9.2.1.6","supported_api_versions":["92","91"]}`, "92", false},
		{"no api, from text", `{"version":"V10.2.0.5"}`, "102", true},
		{"nothing", `{}`, "101", false},
	} {
		var v Version
		if err := json.Unmarshal([]byte(tc.body), &v); err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if v.APIVer() != tc.api || v.Enhanced() != tc.enhanced {
			t.Errorf("%s: api %q enhanced %v, want %q %v", tc.name, v.APIVer(), v.Enhanced(), tc.api, tc.enhanced)
		}
	}
}

// sansim unisphere-classic-only (a Unisphere 9.2): no enhanced API, array list
// and detail under system/symmetrix, devices and groups through the classic
// API, performance through the classic keys/metrics. Before, the source
// refused the version; every read now has its classic way, same inventory.
func TestSimClassicOnly(t *testing.T) {
	want, _, _ := invSim(t)
	got, col, _ := invSim(t, sim.FaultUniClassicOnly)
	if len(got) == 0 || len(got) != len(want) {
		t.Fatalf("arrays: %d classic, %d plain", len(got), len(want))
	}
	for a, w := range want {
		g := got[a]
		if len(g.Volumes) != len(w.Volumes) || len(w.Volumes) == 0 {
			t.Errorf("array %s: %d of %d volumes", a, len(g.Volumes), len(w.Volumes))
			continue
		}
		for i, v := range g.Volumes {
			wv := w.Volumes[i]
			if v.ID != wv.ID || v.NAA != wv.NAA || v.NAAFrom == "derived" || len(v.SGs) != len(wv.SGs) {
				t.Errorf("array %s device %s: %+v, want %+v", a, v.ID, v, wv)
				break
			}
		}
		if col.sgIDs[a] == nil {
			t.Errorf("array %s: no storage groups with devices", a)
		}
		if g.Ucode != w.Ucode {
			t.Errorf("array %s ucode %q want %q (array detail under system/symmetrix)", a, g.Ucode, w.Ucode)
		}
	}
}

func TestSimClassicOnlyPerf(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	e := sim.New(sim.Small, 1)
	if err := e.SetFaults(sim.FaultUniClassicOnly); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(e.Unisphere(0))
	defer srv.Close()
	src := testSource(srv.URL)
	src.Budget.Retries = new(int)
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	r, err := col.Cycle(context.Background(), time.Now())
	if err != nil && !sched.IsPartial(err) {
		t.Fatalf("cycle: %v", err)
	}
	have := map[string]bool{}
	for _, s := range r.Samples {
		have[s.Name] = true
	}
	for _, n := range []string{"sanset_powermax_storage_group_host_ios", "sanset_powermax_fe_port_percent_busy"} {
		if !have[n] {
			t.Errorf("no %s sample read through the classic performance API (%d samples)", n, len(r.Samples))
		}
	}
	for _, s := range r.Samples {
		if s.Time.IsZero() {
			t.Fatalf("sample %s without a source time", s.Name)
		}
	}
	if !c.learn.has(src.Name + "|" + col.arrays[0] + "|perf-enhanced-missing") {
		t.Error("the missing enhanced performance path was not remembered")
	}
}

// Enhanced masking objects answering 303/405/501/a page (not only 404) are
// "not on this version": classic is read, remembered for the hour.
func TestMaskingMissingKinds(t *testing.T) {
	for _, code := range []int{http.StatusNotFound, http.StatusSeeOther, http.StatusMethodNotAllowed, http.StatusNotImplemented, 200} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := r.URL.Path
			switch {
			case strings.HasPrefix(p, "/univmax/rest/v1/"):
				if code == 200 {
					w.Header().Set("Content-Type", "text/html")
					w.Write([]byte("<html>sign in</html>"))
					return
				}
				w.WriteHeader(code)
			case strings.HasSuffix(p, "/maskingview"):
				w.Write([]byte(`{"maskingViewId":["MV1"]}`))
			case strings.HasSuffix(p, "/maskingview/MV1"):
				w.Write([]byte(`{"maskingViewId":"MV1","storageGroupId":"SG1","portGroupId":"PG1","hostId":"H1"}`))
			case strings.HasSuffix(p, "/portgroup/PG1"):
				w.Write([]byte(`{"portGroupId":"PG1","symmetrixPortKey":[{"directorId":"FA-1D","portId":"4"}]}`))
			case strings.HasSuffix(p, "/host/H1"):
				w.Write([]byte(`{"hostId":"H1","initiator":["FA-1D:4:10000090fa123456"]}`))
			default:
				http.NotFound(w, r)
			}
		}))
		t.Setenv("SANSET_TEST_U4P_PW", "pw")
		c, err := New(testSource(srv.URL), nil)
		if err != nil {
			t.Fatal(err)
		}
		m, err := c.Masking(context.Background(), "101", "A1", maskCache{})
		if err != nil || len(m.Views) != 1 || len(m.Initiators) != 1 {
			t.Errorf("status %d: %+v %v", code, m, err)
		}
		if !c.classicMasking.Load() || !c.learn.has(c.src.Name+"|A1|masking-enhanced-missing") {
			t.Errorf("status %d: classic not remembered", code)
		}
		before := c.http.Stats().Calls
		c.Masking(context.Background(), "101", "A1", maskCache{})
		if n := c.http.Stats().Calls - before; n > 6 { // no enhanced probe again
			t.Errorf("status %d: second read took %d calls", code, n)
		}
		srv.Close()
	}
}
