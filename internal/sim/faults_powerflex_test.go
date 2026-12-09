package sim

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

func pfSource(url string) config.Source {
	src := config.Source{Name: "pf", Type: config.TypePowerFlex, URL: url, Username: "ro", PasswordEnv: "SIM_PW"}
	src.Budget = config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}
	src.Interval.Duration = 5 * time.Minute
	return src
}

func pfAnswer(t *testing.T, h http.Handler, method, path, body string) string {
	t.Helper()
	srv := httptest.NewServer(h)
	defer srv.Close()
	req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

// Each PowerFlex mode changes what the fake gateway answers.
func TestSimPFFaultModesChangeAnswer(t *testing.T) {
	stats := `{"selectedStatisticsList":[{"type":"StoragePool","ids":["a1b2c3d400000001"],"properties":["maxCapacityInKb","primaryReadBwc"]}]}`
	for _, tc := range []struct {
		mode, method, path, body, want string
		gen2                           bool
	}{
		{FaultPFOddTypes, "GET", "/api/types/Volume/instances", "", `"sizeInKb":"104857600"`, false},
		{FaultPFOddTypes, "GET", "/api/types/StoragePool/instances", "", `"sparePercentage":"13"`, false},
		{FaultPFOddTypes, "POST", "/api/instances/querySelectedStatistics", stats, `"maxCapacityInKb":"17,179,869,184"`, false},
		{FaultPFBadItem, "GET", "/api/types/Volume/instances", "", `"sizeInKb":"N/A"`, false},
		{FaultPFBadItem, "GET", "/api/types/Volume/instances", "", `"name":{"broken":true}`, false},
		{FaultPFBadItem, "GET", "/api/types/Sdc/instances", "", `"name":null`, false},
		{FaultPFGen2Nulls, "POST", "/dtapi/rest/v1/metrics/query", `{"resource_type":"volume","ids":["x"],"metrics":["host_read_iops"]}`, `,null]`, true},
	} {
		e := New(Small, 1)
		if tc.gen2 {
			e.PFGen2 = "all"
		}
		before := pfAnswer(t, e.PowerFlex(0), tc.method, tc.path, tc.body)
		if err := e.SetFaults(tc.mode); err != nil {
			t.Fatal(err)
		}
		after := pfAnswer(t, e.PowerFlex(0), tc.method, tc.path, tc.body)
		if strings.Contains(before, tc.want) || !strings.Contains(after, tc.want) {
			t.Errorf("%s %s: want %s only with the mode:\nbefore %.300s\nafter %.300s", tc.mode, tc.path, tc.want, before, after)
		}
	}
}

func pfCycle(t *testing.T, e *Estate, idx int) (powerflex.Result, error) {
	t.Helper()
	srv := httptest.NewServer(e.PowerFlex(idx))
	t.Cleanup(srv.Close)
	c, err := powerflex.New(pfSource(srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	return powerflex.NewCollector(c, "").Cycle(context.Background(), time.Now())
}

func sampleNames(r powerflex.Result) map[string]int {
	out := map[string]int{}
	for _, s := range r.Samples {
		out[s.Name]++
	}
	return out
}

// pflex-odd-types: the same numbers read as without it (3.6 and 4.6 systems).
func TestSimPFOddTypes(t *testing.T) {
	t.Setenv("SIM_PW", "x")
	for _, idx := range []int{0, 1} {
		plain, err := pfCycle(t, New(Small, 1), idx)
		if err != nil {
			t.Fatal(err)
		}
		e := New(Small, 1)
		e.SetFaults(FaultPFOddTypes)
		odd, err := pfCycle(t, e, idx)
		if err != nil {
			t.Fatalf("system %d: %v", idx, err)
		}
		if len(odd.Inventory.Problems) != 0 || odd.Inventory.Volumes[1].SizeInKb != plain.Inventory.Volumes[1].SizeInKb ||
			odd.Inventory.Pools[0].SparePct != pflexSparePct || odd.Inventory.Devices[0].MaxKb != pflexRawKb/48 {
			t.Fatalf("system %d: inventory %+v problems %q", idx, odd.Inventory.Pools, odd.Inventory.Problems)
		}
		pn, on := sampleNames(plain), sampleNames(odd)
		for n, k := range pn {
			if on[n] != k {
				t.Errorf("system %d: %s %d samples, %d without the mode", idx, n, on[n], k)
			}
		}
	}
}

// pflex-bad-item: one bad volume is left out and reported; the others and
// the size of the volume with "N/A" (0 on a first read) stay; no NaN.
func TestSimPFBadItem(t *testing.T) {
	t.Setenv("SIM_PW", "x")
	plain, _ := pfCycle(t, New(Small, 1), 0)
	e := New(Small, 1)
	e.SetFaults(FaultPFBadItem)
	r, err := pfCycle(t, e, 0)
	if err != nil {
		t.Fatal(err)
	}
	inv := r.Inventory
	if len(inv.Volumes) != len(plain.Inventory.Volumes) || len(inv.Problems) != 2 {
		t.Fatalf("volumes %d (want %d), problems %q", len(inv.Volumes), len(plain.Inventory.Volumes), inv.Problems)
	}
	if !strings.Contains(inv.Problems[1], `"N/A"`) || !strings.Contains(inv.Problems[0], "1 volumes SANset cannot read") {
		t.Errorf("problems %q", inv.Problems)
	}
	for _, s := range r.Samples {
		if s.Value != s.Value {
			t.Fatalf("NaN in %s", s.Name)
		}
	}
	on, pn := sampleNames(r), sampleNames(plain)
	if on["sanset_powerflex_volume_write_iops"] != pn["sanset_powerflex_volume_write_iops"]-1 || on["sanset_powerflex_pool_raw_used_bytes"] != 0 || on["sanset_powerflex_pool_capacity_bytes"] != 1 {
		t.Errorf("samples %v", on)
	}
}

// pflex-gen2-nulls: a null newest value and epoch-ms timestamps still give numbers.
func TestSimPFGen2Nulls(t *testing.T) {
	t.Setenv("SIM_PW", "x")
	e := New(Small, 1)
	e.PFGen2 = "all"
	e.SetFaults(FaultPFGen2Nulls)
	r, err := pfCycle(t, e, 1)
	if err != nil {
		t.Fatal(err)
	}
	n := sampleNames(r)
	if n["sanset_powerflex_volume_read_latency_ms"] == 0 || n["sanset_powerflex_pool_capacity_bytes"] == 0 {
		t.Fatalf("samples %v", n)
	}
	if r.Pull.Lag > time.Minute || r.Samples[0].Time.IsZero() {
		t.Errorf("lag %v", r.Pull.Lag)
	}
}
