package unisphere

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

func TestVersionEnhanced(t *testing.T) {
	tests := []struct {
		v    string
		want bool
	}{
		{"T10.1.0.468", true},
		{"V10.2.0.1", true},
		{"V11.0.0.0", true},
		{"V10.0.1.2", false},
		{"V9.2.1.4", false},
		{"garbage", false},
	}
	for _, tc := range tests {
		if got := (Version{Version: tc.v}).Enhanced(); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.v, got, tc.want)
		}
	}
}

func TestCountItems(t *testing.T) {
	tests := []struct {
		in      string
		want    int
		wantErr bool
	}{
		{`[{"id":"a"},{"id":"b"}]`, 2, false},
		{`{"count":1,"volumes":[{"id":"a"}]}`, 1, false},
		{`{"count":0}`, 0, true},
		{`"x"`, 0, true},
	}
	for _, tc := range tests {
		got, err := countItems(json.RawMessage(tc.in))
		if got != tc.want || (err != nil) != tc.wantErr {
			t.Errorf("%s: %d, %v", tc.in, got, err)
		}
	}
}

func TestCategoryNewest(t *testing.T) {
	tests := []struct {
		fixture string
		inst    int
		newest  int64
	}{
		{"perf_StorageGroup.json", 2, 1765087500000},
		{"perf_FEPort.json", 1, 1765087500000}, // lower-case key also accepted
	}
	for _, tc := range tests {
		b, _ := os.ReadFile("testdata/" + tc.fixture)
		var m CategoryMetrics
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		ts, ok := m.Newest()
		if m.Instances() != tc.inst || !ok || ts.UnixMilli() != tc.newest {
			t.Errorf("%s: %d instances, newest %v", tc.fixture, m.Instances(), ts)
		}
	}
}

// rejectSelect makes the fake answer 400 to the volume attribute select, like a
// release that names an attribute differently.
var rejectSelect atomic.Bool

func fakeUnisphere(t *testing.T, versionFile string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "monitor" || p != "pw" {
			http.Error(w, "auth", http.StatusUnauthorized)
			return
		}
		// The one POST is the read-only device metrics query (probe: the ranged per-device check).
		if r.Method != http.MethodGet && r.URL.Path != "/univmax/restapi/performance/Volume/metrics" {
			t.Errorf("non-GET request %s %s", r.Method, r.URL.Path)
		}
		p := r.URL.Path
		switch {
		case p == "/univmax/restapi/version":
			http.ServeFile(w, r, "testdata/"+versionFile)
		case p == "/univmax/restapi/101/sloprovisioning/symmetrix":
			http.ServeFile(w, r, "testdata/symmetrix.json")
		case strings.HasSuffix(p, "/sloprovisioning/symmetrix/000120000001/srp"):
			w.Write([]byte(`{"srpId":["SRP_1"]}`))
		case strings.HasSuffix(p, "/srp/SRP_1"):
			http.ServeFile(w, r, "testdata/srp.json")
		case strings.HasSuffix(p, "/volumes") || strings.HasSuffix(p, "/storage-groups"):
			sel := r.URL.Query().Get("select")
			switch {
			case sel == "id", sel == "id,effective_used_capacity_gb", strings.HasSuffix(p, "/storage-groups") && sel == strings.Join(sgReductionFields, ","),
				strings.HasSuffix(p, "/storage-groups") && sel == "id,"+strings.Join(sgDetailFields, ","):
			case strings.HasSuffix(p, "/volumes") && sel == strings.Join(volumeFields, ","):
				if rejectSelect.Load() {
					http.Error(w, `{"message":"invalid select attribute"}`, http.StatusBadRequest)
					return
				}
			case strings.HasSuffix(p, "/volumes") && sel == "" && rejectSelect.Load():
			default:
				t.Errorf("%s with select=%q", p, sel)
			}
			http.ServeFile(w, r, "testdata/"+p[strings.LastIndex(p, "/")+1:]+".json")
		case strings.HasSuffix(p, "/ports"):
			http.ServeFile(w, r, "testdata/ports.json")
		case strings.HasSuffix(p, "/masking-views") || strings.HasSuffix(p, "/port-groups") || strings.HasSuffix(p, "/hosts") || strings.HasSuffix(p, "/host-groups"):
			w.Write([]byte(`[]`)) // no masking: an empty answer, not a 404
		case strings.Contains(p, "/performance-categories/StorageGroup"):
			http.ServeFile(w, r, "testdata/perf_StorageGroup.json")
		case strings.Contains(p, "/performance-categories/Array"):
			http.ServeFile(w, r, "testdata/perf_Array.json")
		case strings.Contains(p, "/performance-categories/FEPort"):
			http.ServeFile(w, r, "testdata/perf_FEPort.json")
		default:
			http.Error(w, "unexpected "+p, http.StatusNotFound)
		}
	}))
}

func testSource(url string) config.Source {
	s := config.Source{Name: "u4p-test", Type: config.TypeUnisphere, URL: url, Username: "monitor", PasswordEnv: "SANSET_TEST_U4P_PW"}
	s.Interval.Duration = 5 * time.Minute
	s.Budget = config.Budget{MaxSessions: 1, MaxCallsPerSecond: 1000}
	s.Unisphere.Categories = []string{"StorageGroup", "FEPort"}
	return s
}

func TestProbe(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	srv := fakeUnisphere(t, "version.json")
	defer srv.Close()
	c, err := New(testSource(srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	r := c.Probe(context.Background(), time.UnixMilli(1765087560000))
	if r.Err != "" {
		t.Fatalf("probe failed: %s", r.Err)
	}
	// 2 arrays x (3 volumes + 2 storage groups)
	if r.Objects != 10 {
		t.Errorf("objects %d, want 10", r.Objects)
	}
	// version + arrays + 2 x (2 lists + ports + replication (404 here) + Array (write pending) + 2 categories)
	// + on the first array only, for the field check: volumes with fields, effective_used_capacity_gb, srp list, one srp,
	// masking views, port groups, hosts, host groups (enhanced, empty here)
	// + one local/remote ask per array, as the collector (404 here, on sloprovisioning and system/symmetrix: kept)
	// + one ranged per-device check on the first array
	// + 2 x (BEDirector + DiskGroup) for the slow-VM diagnosis (deep.go; no RDF group here, so no RDFDirector)
	if r.Calls != 33 {
		t.Errorf("calls %d, want 33", r.Calls)
	}
	if r.Version != "T10.1.0.468" || r.Notes["lag"] != "1m0s" {
		t.Errorf("version %q lag %q", r.Version, r.Notes["lag"])
	}
}

// A 9.2 version is no longer refused by its number: the reads fall back one by
// one, so what the probe reports is the read that failed (this fake has no
// array list under 92), not "needs 10.1".
func TestProbeOldUnisphereNotRefusedByVersion(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	srv := fakeUnisphere(t, "version_old.json")
	defer srv.Close()
	c, _ := New(testSource(srv.URL), nil)
	r := c.Probe(context.Background(), time.Now())
	if strings.Contains(r.Err, "10.1 or later") || !strings.Contains(r.Err, "/92/") {
		t.Fatalf("got %q", r.Err)
	}
}

func TestParseVolumesAllocated(t *testing.T) {
	raw, err := os.ReadFile("testdata/volumes.json")
	if err != nil {
		t.Fatal(err)
	}
	vs, err := parseVolumes(raw, "000120000001")
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 3 {
		t.Fatalf("got %d volumes", len(vs))
	}
	if vs[0].AllocBytes == nil || *vs[0].AllocBytes != 128<<30 {
		t.Errorf("00001 allocated %v, want 128 GiB (25%% of 512)", vs[0].AllocBytes)
	}
	if vs[1].AllocBytes != nil {
		t.Errorf("00002 has no allocated_percent: want nil, got %d", *vs[1].AllocBytes)
	}
}

func TestParsePorts(t *testing.T) {
	raw, err := os.ReadFile("testdata/ports.json")
	if err != nil {
		t.Fatal(err)
	}
	ps, err := parsePorts(raw)
	if err != nil {
		t.Fatal(err)
	}
	want := []Port{{ID: "FA-1D:4", WWPN: "50:00:09:73:00:a0:10:04"}, {ID: "FA-2D:5", WWPN: "50:00:09:73:00:a0:10:45"}}
	if len(ps) != len(want) {
		t.Fatalf("got %+v", ps)
	}
	for i := range want {
		if ps[i] != want[i] {
			t.Errorf("port %d: %+v, want %+v", i, ps[i], want[i])
		}
	}
	if ps[0].Director() != "FA-1D" {
		t.Errorf("director %q", ps[0].Director())
	}
}

// A device whose effective WWN is not its own (SRDF/Metro R2, migration
// target) is marked: hosts see the other device's NAA.
func TestParseVolumesBorrowedIdentity(t *testing.T) {
	raw := []byte(`[
 {"id":"00032","wwn":"60000970000120000001533030303032","effective_wwn":"60000970000120000001533030303032","cap_gb":512},
 {"id":"00A00","wwn":"60000970000120000009533030413030","effective_wwn":"60000970000120000001533030303032","cap_gb":512},
 {"id":"00A01","wwn":"60000970000120000009533030413031","cap_gb":1},
 {"id":"00A02","effective_wwn":"60000970000120000009533030413032","cap_gb":1}]`)
	vs, err := parseVolumes(raw, "000120000001")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"00032": false, "00A00": true, "00A01": false, "00A02": false}
	for _, v := range vs {
		if v.Borrowed != want[v.ID] {
			t.Errorf("%s borrowed %v", v.ID, v.Borrowed)
		}
	}
	if vs[1].NAA != "naa.60000970000120000001533030303032" {
		t.Errorf("R2 NAA %q, want the effective WWN", vs[1].NAA)
	}
}

// No WWN attribute: the NAA is built from array serial + device id; another
// *wwn* attribute is used when present.
func TestParseVolumesNAAVariants(t *testing.T) {
	raw := []byte(`{"count":3,"volumes":[{"id":"00050"},{"id":"00051","volume_wwn":"60000970000197900049533030303531"},{"id":"0A0B","effective_wwn":""}]}`)
	vs, err := parseVolumes(raw, "000197900049")
	if err != nil {
		t.Fatal(err)
	}
	want := []struct{ naa, from string }{
		{"naa.60000970000197900049533030303530", "derived"},
		{"naa.60000970000197900049533030303531", "volume_wwn"},
		{"naa.60000970000197900049533030413042", "derived"},
	}
	for i, w := range want {
		if vs[i].NAA != w.naa || vs[i].NAAFrom != w.from {
			t.Errorf("%s: %s from %s, want %s from %s", vs[i].ID, vs[i].NAA, vs[i].NAAFrom, w.naa, w.from)
		}
	}
	if got := volumeSelectFrom([]byte(`[{"name":"id"},{"name":"wwn"},{"name":"cap_gb"},{"name":"storage_groups"},{"name":"effective_wwn"},{"name":"foo_wwn"}]`)); got != "id,wwn,effective_wwn,cap_gb,storage_groups.id,foo_wwn" {
		t.Errorf("select %q", got)
	}
}
