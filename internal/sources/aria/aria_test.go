package aria

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

func TestFlatten(t *testing.T) {
	tests := []struct {
		fixture     string
		wantSamples int
		wantSeen    []string
	}{
		{"stats.json", 4, []string{"vm-1", "vm-2"}},
		// One stat whose timestamps and values differ in length is skipped;
		// the other stats of the batch are kept (was: the whole cycle failed).
		{"stats_mismatch.json", 2, []string{"vm-1"}},
	}
	for _, tc := range tests {
		t.Run(tc.fixture, func(t *testing.T) {
			var resp statsResponse
			b, err := os.ReadFile("testdata/" + tc.fixture)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(b, &resp); err != nil {
				t.Fatal(err)
			}
			a := flatten(resp)
			samples, seen := a.Samples, a.Seen
			if len(samples) != tc.wantSamples {
				t.Fatalf("%d samples, want %d", len(samples), tc.wantSamples)
			}
			for _, id := range tc.wantSeen {
				if !seen[id] {
					t.Errorf("resource %s not seen", id)
				}
			}
			// Source timestamp, never collection time (no-gap rule 2).
			if len(samples) > 0 && samples[0].Time != time.UnixMilli(1765087200000).UTC() {
				t.Errorf("first sample time %v", samples[0].Time)
			}
		})
	}
}

func fakeAria(t *testing.T) *httptest.Server {
	t.Helper()
	return fakeAriaSchemes(t, schemeOps)
}

// fakeAriaSchemes accepts the token only under the given schemes
// (vROps 8.6-8.10 know only vRealizeOpsToken).
func fakeAriaSchemes(t *testing.T, schemes ...string) *httptest.Server {
	t.Helper()
	ok := func(h string) bool {
		for _, s := range schemes {
			if h == s+" t0k" {
				return true
			}
		}
		return false
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == pathAcquire:
			var body map[string]string
			json.NewDecoder(r.Body).Decode(&body)
			if body["password"] != "pw" {
				http.Error(w, "bad credentials", http.StatusUnauthorized)
				return
			}
			w.Write([]byte(`{"token":"t0k","validity":1800000}`))
		case !ok(r.Header.Get("Authorization")):
			http.Error(w, "no token", http.StatusUnauthorized)
		case r.URL.Path == pathRelease:
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == pathList && r.Method == http.MethodGet:
			kind := "resources"
			if r.URL.Query().Get("resourceKind") == AdapterKind {
				kind = "adapters"
			}
			http.ServeFile(w, r, "testdata/"+kind+"_page"+r.URL.Query().Get("page")+".json")
		case r.URL.Path == pathQuery && r.Method == http.MethodPost:
			b, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(b), `"rollUpType":"AVG"`) {
				http.Error(w, "bad query", http.StatusBadRequest)
				return
			}
			http.ServeFile(w, r, "testdata/stats.json")
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusTeapot)
		}
	}))
}

func testSource(url string) config.Source {
	s := config.Source{Name: "aria-test", Type: config.TypeAria, URL: url, Username: "ro", PasswordEnv: "SANSET_TEST_ARIA_PW"}
	s.Interval.Duration = 5 * time.Minute
	s.Budget = config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}
	s.Aria = config.AriaOptions{BatchSize: 2, PageSize: 2, ResourceKind: "VirtualMachine", StatKeys: config.DefaultAriaStatKeys}
	off := false // these tests count the VM calls; the hosts have their own (hosts_test.go)
	s.Aria.Hosts = &off
	return s
}

func TestProbe(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	srv := fakeAria(t)
	defer srv.Close()
	c, err := New(testSource(srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(1765087560000)
	r := c.Probe(context.Background(), now)
	if r.Err != "" {
		t.Fatalf("probe failed: %s", r.Err)
	}
	if r.Objects != 3 {
		t.Errorf("objects %d, want 3 (two pages)", r.Objects)
	}
	// login + 2 list pages + 2 adapter pages + statkeys (peaks) + 2 stats batches + logout
	if r.Calls != 9 {
		t.Errorf("calls %d, want 9", r.Calls)
	}
	if !strings.HasPrefix(r.Notes["vcenter adapters"], "3, 3 with") {
		t.Errorf("adapters note %q", r.Notes["vcenter adapters"])
	}
	if r.Notes["lag"] != "1m0s" {
		t.Errorf("lag %q, want 1m0s", r.Notes["lag"])
	}
	// Site checks: per-key counts (a 0 means the key is unknown on that
	// version), timestamp alignment, and how late each vCenter is.
	if !strings.Contains(r.Notes["samples_per_key"], "virtualDisk|totalReadLatency_average=6") ||
		!strings.Contains(r.Notes["samples_per_key"], "cpu|readyPct=0") {
		t.Errorf("samples_per_key %q", r.Notes["samples_per_key"])
	}
	if r.Notes["timestamps_on_5min_boundary"] != "8 of 8" { // the fake answers the whole fixture to each of 2 batches
		t.Errorf("alignment %q", r.Notes["timestamps_on_5min_boundary"])
	}
	if !strings.Contains(r.Notes["lag_per_vcenter"], "=1m0s") {
		t.Errorf("lag_per_vcenter %q", r.Notes["lag_per_vcenter"])
	}
	if r.Notes["resources_without_data"] != "1" { // vm-3 is never in the fixture
		t.Errorf("resources_without_data %q, want 1", r.Notes["resources_without_data"])
	}
}

func TestProbeBadPassword(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "wrong")
	srv := fakeAria(t)
	defer srv.Close()
	c, _ := New(testSource(srv.URL), nil)
	r := c.Probe(context.Background(), time.Now())
	if !strings.Contains(r.Err, "401") {
		t.Fatalf("want 401 error, got %q", r.Err)
	}
}

func TestListResourcesIdentifiers(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	srv := fakeAria(t)
	defer srv.Close()
	c, _ := New(testSource(srv.URL), nil)
	ctx := context.Background()
	if err := c.Login(ctx); err != nil {
		t.Fatal(err)
	}
	res, total, err := c.ListResources(ctx)
	if err != nil || total != 3 || len(res) != 3 {
		t.Fatalf("res %v total %d err %v", res, total, err)
	}
	want := Resource{ID: "vm-2", Name: "app01", VCID: "9a8b7c6d-5e4f-4a3b-9c2d-1e0f9a8b7c6d", ObjectID: "vm-877"}
	if res[1] != want {
		t.Errorf("vm-2: %+v, want %+v", res[1], want)
	}
	ad, err := c.ListAdapters(ctx)
	if err != nil || len(ad) != 3 {
		t.Fatalf("adapters %v err %v", ad, err)
	}
	if ad[0].VCURL != "https://VC01.corp.local/sdk" || ad[0].VCID != "4f1c2d3e-0a1b-4c5d-8e9f-0123456789ab" || ad[0].Name != "vCenter vc01" {
		t.Errorf("adapter 0: %+v", ad[0])
	}
}

func TestMapVCenters(t *testing.T) {
	ad := func(id, u, name string) Resource { return Resource{VCID: id, VCURL: u, Name: name} }
	tests := []struct {
		name      string
		adapters  []Resource
		names     []string
		overrides map[string]string
		want      map[string]string
	}{
		{"first DNS label of the VCURL host", []Resource{ad("U1", "https://vc07.corp.local/sdk", "x")}, []string{"vc06", "vc07"}, nil,
			map[string]string{"u1": "vc07"}},
		{"full host, any case", []Resource{ad("u1", "https://VC07.Corp.Local:443/sdk", "")}, []string{"vc07.corp.local", "vc07.lab.local"}, nil,
			map[string]string{"u1": "vc07.corp.local"}},
		{"bare host", []Resource{ad("u1", "vc07.corp.local", "")}, []string{"VC07"}, nil,
			map[string]string{"u1": "VC07"}},
		{"adapter name", []Resource{ad("u1", "https://10.0.0.7/sdk", "vc07")}, []string{"vc07"}, nil,
			map[string]string{"u1": "vc07"}},
		{"short VCURL, FQDN kuparashit name", []Resource{ad("u1", "https://vc07/sdk", "")}, []string{"vc07.corp.local"}, nil,
			map[string]string{"u1": "vc07.corp.local"}},
		{"short VCURL, two FQDNs share the label: no guess", []Resource{ad("u1", "https://vc07/sdk", "")}, []string{"vc07.a.local", "vc07.b.local"}, nil,
			map[string]string{}},
		{"override by VCURL wins over a match", []Resource{ad("u1", "https://vc07.corp.local/sdk", "")}, []string{"vc07"},
			map[string]string{"HTTPS://vc07.corp.local/sdk": "vc-seven"}, map[string]string{"u1": "vc-seven"}},
		{"override by VCID", []Resource{ad("U1", "https://10.0.0.7/sdk", "lab")}, nil,
			map[string]string{"u1": "vc-lab"}, map[string]string{"u1": "vc-lab"}},
		{"override by adapter name", []Resource{ad("u1", "", "Lab vCenter")}, nil,
			map[string]string{"lab vcenter": "vc-lab"}, map[string]string{"u1": "vc-lab"}},
		{"override by host", []Resource{ad("u1", "https://10.0.0.7/sdk", "")}, nil,
			map[string]string{"10.0.0.7": "vc-lab"}, map[string]string{"u1": "vc-lab"}},
		{"no match", []Resource{ad("u1", "https://10.0.0.7/sdk", "lab")}, []string{"vc07"}, nil, map[string]string{}},
		{"kuparashit name with a trailing dot or space", []Resource{ad("u1", "https://vc07.corp.local/sdk", "")}, []string{" vc07.corp.local. "}, nil,
			map[string]string{"u1": " vc07.corp.local. "}},
		{"two hosts, one short kuparashit name: both dropped (would merge two vCenters)",
			[]Resource{ad("u1", "https://vc07.corp.local/sdk", ""), ad("u2", "https://vc07.dr.local/sdk", "")}, []string{"vc07"}, nil,
			map[string]string{}},
		{"same host twice (two adapters, one vCenter): kept",
			[]Resource{ad("u1", "https://vc07.corp.local/sdk", ""), ad("u2", "https://vc07.corp.local:443/sdk", "")}, []string{"vc07"}, nil,
			map[string]string{"u1": "vc07", "u2": "vc07"}},
		{"full-name match beside a label-only one: the exact one stays",
			[]Resource{ad("u1", "https://vc07.corp.local/sdk", ""), ad("u2", "https://vc07.dr.local/sdk", "")}, []string{"vc07.corp.local", "vc07.dr.local"}, nil,
			map[string]string{"u1": "vc07.corp.local", "u2": "vc07.dr.local"}},
		{"no VCID: skipped", []Resource{ad("", "https://vc07.corp.local/sdk", "")}, []string{"vc07"}, nil, map[string]string{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := MapVCenters(tc.adapters, tc.names, tc.overrides)
			if len(got) != len(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			for k, v := range tc.want {
				if got[k] != v {
					t.Errorf("%s: got %q, want %q", k, got[k], v)
				}
			}
		})
	}
}

func TestAuthScheme(t *testing.T) {
	tests := []struct {
		name      string
		accept    []string
		wantCalls int64 // login + 4 list pages + statkeys (peaks) + 2 stats + logout = 9, plus one 401
		want      string
	}{
		{"8.14+ / VCF Operations", []string{schemeOps}, 9, schemeOps},
		{"both accepted", []string{schemeOps, schemeLegacy}, 9, schemeOps},
		{"8.6-8.10 legacy only", []string{schemeLegacy}, 10, schemeLegacy},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SANSET_TEST_ARIA_PW", "pw")
			srv := fakeAriaSchemes(t, tc.accept...)
			defer srv.Close()
			c, err := New(testSource(srv.URL), nil)
			if err != nil {
				t.Fatal(err)
			}
			r := c.Probe(context.Background(), time.UnixMilli(1765087560000))
			if r.Err != "" {
				t.Fatalf("probe failed: %s", r.Err)
			}
			if r.Calls != tc.wantCalls {
				t.Errorf("calls %d, want %d", r.Calls, tc.wantCalls)
			}
			got := c.scheme
			if got == "" {
				got = schemeOps
			}
			if got != tc.want || !c.schemeOK {
				t.Errorf("scheme %q ok=%v, want %q", got, c.schemeOK, tc.want)
			}
		})
	}
}

func TestAuthSchemeBadTokenNotStuck(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	srv := fakeAriaSchemes(t) // accepts no scheme
	defer srv.Close()
	c, _ := New(testSource(srv.URL), nil)
	if err := c.Login(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.ListResources(context.Background()); err == nil {
		t.Fatal("want 401")
	}
	if c.schemeOK {
		t.Fatal("no scheme worked, none must be remembered")
	}
}
