package powerflex

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/probe"
)

func TestNum(t *testing.T) {
	for _, c := range []struct {
		in   string
		want float64
		ok   bool
	}{
		{`104857600`, 104857600, true},
		{`1.048576e+08`, 104857600, true},
		{`"104857600"`, 104857600, true},
		{`"1,024"`, 1024, true},
		{`" 12 "`, 12, true},
		{`"100 KB"`, 100, true},
		{`13.5`, 13.5, true},
		{`null`, 0, false}, // was read as 0: a pool with 0 capacity, a volume with 0 IOPS
		{``, 0, false},
		{`""`, 0, false},
		{`"N/A"`, 0, false},
		{`"-"`, 0, false},
		{`"NaN"`, 0, false},
		{`"Inf"`, 0, false},
		{`true`, 0, false},
		{`{"a":1}`, 0, false},
	} {
		got, ok := num(json.RawMessage(c.in))
		if got != c.want || ok != c.ok {
			t.Errorf("num(%s) = %v, %v; want %v, %v", c.in, got, ok, c.want, c.ok)
		}
	}
	var n lnum
	json.Unmarshal([]byte(`1e30`), &n)
	if n.Int() != math.MaxInt64 {
		t.Errorf("1e30 -> %d, want clamped", n.Int())
	}
}

func TestBWCLenient(t *testing.T) {
	for _, c := range []struct {
		name     string
		in       string
		iops, bp float64
		ok       bool
	}{
		{"numbers", `{"numOccured":100,"numSeconds":5,"totalWeightInKb":800}`, 20, 800 * 1024 / 5, true},
		{"strings", `{"numOccured":"100","numSeconds":"5","totalWeightInKb":"800"}`, 20, 800 * 1024 / 5, true},
		{"other spelling", `{"numOccurred":10,"numSeconds":1,"totalWeightInKb":0}`, 10, 0, true},
		{"idle window", `{"numOccured":0,"numSeconds":0,"totalWeightInKb":0}`, 0, 0, true},
		{"zero seconds with ops", `{"numOccured":3,"numSeconds":0,"totalWeightInKb":8}`, 0, 0, false},
		{"idle window, null weight", `{"numOccured":0,"numSeconds":0,"totalWeightInKb":null}`, 0, 0, false},
		{"null seconds", `{"numOccured":5,"numSeconds":null,"totalWeightInKb":1}`, 0, 0, false},
		{"null", `null`, 0, 0, false},
	} {
		var b BWC
		if err := json.Unmarshal([]byte(c.in), &b); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		iops, bps, ok := b.Rate()
		if iops != c.iops || bps != c.bp || ok != c.ok || math.IsNaN(iops) || math.IsNaN(bps) {
			t.Errorf("%s: %v %v %v", c.name, iops, bps, ok)
		}
		if _, ok := b.AvgLatencyUs(); c.name == "idle window" && ok {
			t.Errorf("latency of no operations")
		}
	}
}

func TestParseTime(t *testing.T) {
	want := time.Date(2025, 8, 25, 5, 24, 6, 0, time.UTC)
	for _, in := range []string{`"2025-08-25T05:24:06Z"`, `"2025-08-25T07:24:06+02:00"`, `"2025-08-25T05:24:06"`,
		`"2025-08-25 05:24:06"`, `1756099446`, `1756099446000`, `"1756099446"`} {
		if got := parseTime(json.RawMessage(in)); !got.Equal(want) {
			t.Errorf("%s -> %v", in, got)
		}
	}
	if got := parseTime(json.RawMessage(`"soon"`)); !got.IsZero() {
		t.Errorf("garbage -> %v", got)
	}
}

// A null at the end of a metric's values is no value: the newest number before it is kept.
func TestGen2ParseNullsAndEpoch(t *testing.T) {
	var a gen2Answer
	err := json.Unmarshal([]byte(`{"timestamps":[1756099146000,1756099446000],"resources":[
		{"id":"v1","metrics":[{"name":"host_read_iops","values":[7,null]},{"name":"host_write_iops","values":"3"},
		{"name":"avg_host_read_latency","values":[null,null]}]}]}`), &a)
	if err != nil {
		t.Fatal(err)
	}
	out := gen2Values{}
	at := a.parse(out)
	if at.Unix() != 1756099446 {
		t.Errorf("time %v", at)
	}
	if out["v1"]["host_read_iops"] != 7 || out["v1"]["host_write_iops"] != 3 {
		t.Errorf("values %v", out["v1"])
	}
	if _, ok := out["v1"]["avg_host_read_latency"]; ok {
		t.Errorf("all-null metric read as a value")
	}
}

func TestMajor(t *testing.T) {
	for in, want := range map[string]int{
		"DellEMC PowerFlex Version: R4_6.0.0":     4,
		"R4_6.x":                                  4,
		"DellEMC PowerFlex Version: R3_6.700.103": 3,
		"5.0.0.100":                               5,
		"R5_0.0.100":                              5,
		"EMC ScaleIO Version: R2_6.11000.113":     2,
		"":                                        0,
		"unknown":                                 0,
	} {
		if got := major(in); got != want {
			t.Errorf("major(%q) = %d, want %d", in, got, want)
		}
	}
}

// oddGateway answers like a real site gateway: numbers as strings and
// floats, nulls, an SDC with no name, one volume that does not decode.
type oddGateway struct {
	size string // the sizeInKb of volume v3
}

func (g *oddGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/rest/auth/login" {
		io.WriteString(w, `{"access_token":"t"}`)
		return
	}
	if r.Method == http.MethodPost {
		var q struct {
			List []selected `json:"selectedStatisticsList"`
		}
		json.NewDecoder(r.Body).Decode(&q)
		out := map[string]map[string]any{}
		for _, s := range q.List {
			out[s.Type] = map[string]any{}
			for _, id := range s.IDs {
				switch s.Type {
				case "Volume":
					out[s.Type][id] = map[string]any{
						"userDataReadBwc":        map[string]any{"numOccured": "100", "numSeconds": "5", "totalWeightInKb": "800"},
						"userDataWriteBwc":       map[string]any{"numOccured": 0, "numSeconds": 0, "totalWeightInKb": 0},
						"userDataSdcReadLatency": nil}
				case "StoragePool":
					out[s.Type][id] = map[string]any{"maxCapacityInKb": "1,000", "capacityInUseInKb": nil, "degradedHealthyCapacityInKb": "N/A"}
				default:
					out[s.Type][id] = map[string]any{}
				}
			}
		}
		json.NewEncoder(w).Encode(out)
		return
	}
	body := map[string]string{
		"System":      `[{"id":"7b2f7c3a3fa1e00f","name":"pflex-odd","systemVersionName":"R4_6.x"}]`,
		"StoragePool": `[{"id":"p1","name":"SP1","protectionDomainId":"pd1","sparePercentage":"13"},{"id":"p2","name":"SP2","sparePercentage":12.0}]`,
		"Volume": `[{"id":"v1","name":"a","sizeInKb":"104857600","storagePoolId":"p1","mappedSdcInfo":null},
			{"id":"v2","name":"b","sizeInKb":1.048576e+08,"storagePoolId":"p1","mappedSdcInfo":[{"sdcId":"s1"},{"sdcId":"s1"},{"sdcId":""}]},
			{"id":"v3","name":"c","sizeInKb":` + g.size + `,"storagePoolId":"p1","mappedSdcInfo":[]},
			{"id":"v4","name":{"bad":1},"sizeInKb":1}]`,
		"Sdc":              `[{"id":"s1","name":null,"sdcIp":"10.0.0.1"},{"id":"s2","name":"esx01","sdcIp":"10.0.0.2"}]`,
		"Sds":              `[{"id":"sds1","name":"sds-1"}]`,
		"Device":           `[{"id":"d1","sdsId":"sds1","storagePoolId":"p1","maxCapacityInKb":"1,024"}]`,
		"ProtectionDomain": `{"id":"pd1","name":"PD1"}`,
	}[strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/types/"), "/instances")]
	if body == "" {
		http.NotFound(w, r)
		return
	}
	io.WriteString(w, body)
}

// Odd types read, one bad volume left out and reported, never the whole list.
func TestReadInventoryOddTypes(t *testing.T) {
	g := &oddGateway{size: "104857600"}
	srv := httptest.NewServer(g)
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	col := NewCollector(c, t.TempDir())
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	r, err := col.Cycle(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	inv := r.Inventory
	if inv == nil || len(inv.Volumes) != 3 {
		t.Fatalf("inventory %+v", inv)
	}
	for _, v := range inv.Volumes {
		if v.SizeInKb != 104857600 {
			t.Errorf("%s size %d", v.ID, v.SizeInKb)
		}
	}
	if s := inv.Volumes[1].SDCs; len(s) != 1 || s[0] != "s1" {
		t.Errorf("v2 sdcs %q", s)
	}
	if inv.Volumes[0].SDCs != nil || inv.Volumes[2].SDCs != nil {
		t.Errorf("null and [] mappings: %q %q", inv.Volumes[0].SDCs, inv.Volumes[2].SDCs)
	}
	if inv.Pools[0].SparePct != 13 || inv.Pools[1].SparePct != 12 || len(inv.PDs) != 1 || len(inv.Devices) != 1 || inv.Devices[0].MaxKb != 1024 || len(inv.SDCs) != 2 {
		t.Errorf("pools %+v pds %+v devices %+v", inv.Pools, inv.PDs, inv.Devices)
	}
	if len(inv.Problems) != 1 || !strings.Contains(inv.Problems[0], "1 volumes SANset cannot read") || !strings.Contains(inv.Problems[0], "v4") {
		t.Errorf("problems %q", inv.Problems)
	}
	has := map[string]float64{}
	for _, s := range r.Samples {
		has[s.Name] = s.Value
	}
	if has["sanset_powerflex_volume_read_iops"] != 20 {
		t.Errorf("read iops %v", has)
	}
	// An all-zero 0-second window is an idle volume: a real 0, not a gap.
	if v, ok := has["sanset_powerflex_volume_write_iops"]; !ok || v != 0 {
		t.Errorf("idle write window: %v %v", v, ok)
	}
	for _, n := range []string{"sanset_powerflex_volume_read_latency_ms", "sanset_powerflex_pool_raw_used_bytes", "sanset_powerflex_pool_degraded_bytes", "sanset_powerflex_pool_used_bytes"} {
		if _, ok := has[n]; ok {
			t.Errorf("%s written from a null, N/A or 0-second value", n)
		}
	}
	if has["sanset_powerflex_pool_raw_capacity_bytes"] != 1000*1024 {
		t.Errorf("raw capacity %v", has["sanset_powerflex_pool_raw_capacity_bytes"])
	}

	// Next hour v3's size is "N/A": kept at the last known size, reported.
	g.size = `"N/A"`
	r, err = col.Cycle(context.Background(), now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if col.inv.Volumes[2].SizeInKb != 104857600 {
		t.Errorf("v3 size not kept: %d", col.inv.Volumes[2].SizeInKb)
	}
	if !strings.Contains(strings.Join(col.inv.Problems, "\n"), `1 volumes with a size SANset cannot read (c="N/A")`) {
		t.Errorf("problems %q", col.inv.Problems)
	}
	var unread float64 = -1
	for _, s := range r.State {
		if s.Name == "sanset_pull_unreadable_objects" {
			unread = s.Value
		}
	}
	if unread != 2 {
		t.Errorf("unreadable objects %v", unread)
	}

	// The probe prints each problem as a plain WARN line.
	rep := c.Probe(context.Background(), now)
	n := 0
	for _, ch := range rep.Checks {
		if ch.Level == probe.Warn && ch.Name == "unreadable data" {
			n++
		}
	}
	if n != 2 {
		t.Errorf("probe checks %+v", rep.Checks)
	}
}
