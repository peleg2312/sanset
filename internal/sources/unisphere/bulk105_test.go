package unisphere

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sched"
	"github.com/peleg2312/sanset/internal/sim"
)

func readU105(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "u105", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestVersion105(t *testing.T) {
	for _, tc := range []struct {
		v    string
		want bool
	}{{"V10.5.0.12", true}, {"T10.1.0.468", false}, {"V10.4.0.1", false}, {"V11.0.0.1", true}, {"", false}, {"V9.2.4.7", false}} {
		if got := (Version{Version: tc.v}).Version105(); got != tc.want {
			t.Errorf("%q: %v, want %v", tc.v, got, tc.want)
		}
	}
}

func TestParseBulk(t *testing.T) {
	for _, tc := range []struct {
		file   string
		cats   []string
		ok     []string // categories returned
		failed []string
		inst   map[string]int
	}{
		{"bulk.json", []string{"StorageGroup", "FEPort", "SRP", "Array"}, []string{"Array", "FEPort", "StorageGroup"}, []string{"SRP"}, map[string]int{"StorageGroup": 1, "FEPort": 1, "Array": 1}},
		{"bulk_list_only.json", []string{"StorageGroup"}, nil, nil, nil},
		{"bulk_bare.json", []string{"FEDirector"}, []string{"FEDirector"}, nil, map[string]int{"FEDirector": 1}},
		{"bulk_volume.json", []string{"Volume"}, []string{"Volume"}, nil, map[string]int{"Volume": 2}},
	} {
		t.Run(tc.file, func(t *testing.T) {
			b := &bulkAnswer{keep: bulkKeep(tc.cats)}
			if err := b.DecodeStream(bytes.NewReader(readU105(t, tc.file))); err != nil {
				t.Fatal(err)
			}
			var got, failed []string
			for k, m := range b.Cats {
				got = append(got, k)
				if m.Instances() != tc.inst[k] {
					t.Errorf("%s: %d instances, want %d", k, m.Instances(), tc.inst[k])
				}
			}
			for k := range b.Failed {
				failed = append(failed, k)
			}
			sort.Strings(got)
			sort.Strings(failed)
			if fmt.Sprint(got) != fmt.Sprint(tc.ok) || fmt.Sprint(failed) != fmt.Sprint(tc.failed) {
				t.Errorf("got %v failed %v, want %v failed %v", got, failed, tc.ok, tc.failed)
			}
		})
	}
	// Fields another category asked for are not kept on this one (same as its own read).
	b := &bulkAnswer{keep: bulkKeep([]string{"StorageGroup", "FEPort"})}
	if err := b.DecodeStream(bytes.NewReader(readU105(t, "bulk.json"))); err != nil {
		t.Fatal(err)
	}
	sg := b.Cats["StorageGroup"]
	trimFields("StorageGroup", &sg)
	if _, ok := sg.MetricInstances[0].Metrics[0]["PercentVPSpace"]; ok {
		t.Error("PercentVPSpace kept on StorageGroup")
	}
	if _, ok := sg.MetricInstances[0].Metrics[0]["HostIOs"]; !ok {
		t.Error("HostIOs dropped")
	}
}

func TestBulkDeviceRows(t *testing.T) {
	b := &bulkAnswer{keep: bulkKeep([]string{BulkCategory})}
	if err := b.DecodeStream(bytes.NewReader(readU105(t, "bulk_volume.json"))); err != nil {
		t.Fatal(err)
	}
	rows, err := bulkDeviceRows(b.Cats[BulkCategory])
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("%d rows", len(rows))
	}
	by := map[string]DeviceRow{}
	for _, r := range rows {
		by[r.Device] = r
	}
	if r := by["00123"]; r.Values["WriteResponseTime"] != 0.9 || r.Values["HostMBs"] != 5 {
		t.Errorf("00123: %v (HostMBs from MBRead+MBWritten)", r.Values)
	}
	if r := by["00ABC"]; r.Values["IoRate"] != 30 {
		t.Errorf("0ABC padded to 00ABC: %v", by)
	}
}

func TestParseFPIN(t *testing.T) {
	evs, ok := parseFPIN(readU105(t, "fpin.json"))
	if !ok {
		t.Fatal("not a list")
	}
	type row struct {
		typ, wwn, det, port, reason string
		n                           int
	}
	var got []row
	for _, e := range evs {
		got = append(got, row{e.Type, e.WWN, e.DetectingWWN, e.Port, e.Reason, e.Count})
	}
	want := []row{
		{FPINCongestion, "10:00:00:90:fa:00:00:01", "20:01:00:3a:9c:00:00:01", "OR-4C:0", "credit stall", 5},
		{FPINDelivery, "10:00:00:90:fa:00:00:01", "", "", "", 1},
		{FPINLinkIntegrity, "10:00:00:90:fa:00:00:02", "20:02:00:3a:9c:00:00:02", "OR-4C:1", "invalid crc", 1},
		{FPINPeerCongestion, "10:00:00:90:fa:00:00:03", "", "OR-5C:0", "", 1},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got\n%v\nwant\n%v", got, want)
	}
	if _, ok := parseFPIN([]byte(`"nope"`)); ok {
		t.Error("a string is not a list")
	}
	s, newest := fpinSamples("u", "000120000001", evs, evs[0].Time.Add(-time.Second))
	if len(s) != 4 || !newest.Equal(evs[len(evs)-1].Time) {
		t.Errorf("%d samples newest %v", len(s), newest)
	}
	for _, x := range s {
		if x.Name != FPINMetric || sampleLabel(x, "array") != "000120000001" {
			t.Errorf("sample %v", x)
		}
	}
	if s, _ := fpinSamples("u", "a", evs, newest); len(s) != 0 {
		t.Errorf("events at or before the last stored one written again: %d", len(s))
	}
}

func TestFPINType(t *testing.T) {
	for in, want := range map[string]string{
		"Congestion": FPINCongestion, "FPIN-CN": FPINCongestion, "Peer Congestion": FPINPeerCongestion, "PEER_CONGESTION": FPINPeerCongestion,
		"Link Integrity": FPINLinkIntegrity, "LI": FPINLinkIntegrity, "Delivery Disruption": FPINDelivery, "weird": FPINOther, "": "",
	} {
		if got := FPINType(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// counting serves h and counts calls per path (query left out).
type counting struct {
	h  http.Handler
	mu sync.Mutex
	n  map[string]int
	// drop: a function that may answer instead of h (fault injection).
	drop func(w http.ResponseWriter, r *http.Request) bool
}

func (c *counting) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	if c.n == nil {
		c.n = map[string]int{}
	}
	c.n[r.Method+" "+r.URL.Path]++
	c.mu.Unlock()
	if c.drop != nil && c.drop(w, r) {
		return
	}
	c.h.ServeHTTP(w, r)
}

func (c *counting) reset() { c.mu.Lock(); c.n = nil; c.mu.Unlock() }

func (c *counting) total(match func(string) bool) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for k, v := range c.n {
		if match == nil || match(k) {
			n += v
		}
	}
	return n
}

func isPerf(k string) bool {
	return strings.Contains(k, "performance") || strings.Contains(k, "fabric-notifications")
}

// simCollector runs two cycles (inventory, then a steady one) of a
// collector against sansim's Unisphere 0 in the given version mode.
func simCollector(t *testing.T, e *sim.Estate, drop func(w http.ResponseWriter, r *http.Request) bool) (*Collector, *counting, []Result) {
	t.Helper()
	cnt := &counting{h: e.Unisphere(0), drop: drop}
	srv := httptest.NewServer(cnt)
	t.Cleanup(srv.Close)
	src := testSource(srv.URL)
	src.Name = "u4p-105" // deepOff and learned paths are per source name
	src.Unisphere.Categories = []string{"StorageGroup", "FEPort", "SRP", "FEDirector"}
	src.Unisphere.DeviceMetrics = true
	src.Unisphere.DeviceRange = 200
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	var out []Result
	now := time.Now()
	for i := 0; i < 2; i++ {
		if i == 1 {
			cnt.reset()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		r, err := col.Cycle(ctx, now)
		cancel()
		if err != nil && !sched.IsPartial(err) {
			t.Fatalf("cycle %d: %v", i, err)
		}
		r.Commit()
		out = append(out, r)
	}
	return col, cnt, out
}

func seriesKey(s metrics.Sample) string {
	ls := make([]string, 0, len(s.Labels))
	for _, l := range s.Labels {
		ls = append(ls, l.Name+"="+l.Value)
	}
	sort.Strings(ls)
	return s.Name + "{" + strings.Join(ls, ",") + "}"
}

// samplesOf: series -> time -> value, for the performance series both paths write.
func samplesOf(rs []Result) map[string]map[int64]float64 {
	out := map[string]map[int64]float64{}
	for _, r := range rs {
		for _, s := range r.Samples {
			if s.Name == FPINMetric {
				continue
			}
			k := seriesKey(s)
			if out[k] == nil {
				out[k] = map[int64]float64{}
			}
			out[k][s.Time.UnixMilli()] = s.Value
		}
	}
	return out
}

// The bulk read (10.5) writes the same series, at the same source times,
// with the same values as the per-category and ranged reads, in fewer calls.
func TestBulkEqualsOldPath(t *testing.T) {
	if testing.Short() {
		t.Skip("two collectors against sansim")
	}
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	old := sim.New(sim.Small, 1)
	neu := sim.New(sim.Small, 1)
	neu.UniVersion = "10.5"
	_, cOld, rOld := simCollector(t, old, nil)
	colNew, cNew, rNew := simCollector(t, neu, nil)
	if !colNew.c.BulkOn() || colNew.c.PerfPath(colNew.arrays[0]) != "bulk (10.5)" {
		t.Fatalf("bulk not used: on %v path %q", colNew.c.BulkOn(), colNew.c.PerfPath(colNew.arrays[0]))
	}
	a, b := samplesOf(rOld), samplesOf(rNew)
	if len(a) == 0 {
		t.Fatal("no samples")
	}
	missing, extra, diff, common := 0, 0, 0, 0
	for k, ts := range a {
		bt, ok := b[k]
		if !ok {
			if missing++; missing < 5 {
				t.Errorf("only the old path wrote %s", k)
			}
			continue
		}
		for tm, v := range ts {
			w, ok := bt[tm]
			if !ok {
				continue // an interval that closed between the two runs
			}
			common++
			if math.Abs(v-w) > 1e-9 {
				if diff++; diff < 5 {
					t.Errorf("%s at %d: %v vs %v", k, tm, v, w)
				}
			}
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			if extra++; extra < 5 {
				t.Errorf("only the bulk path wrote %s", k)
			}
		}
	}
	if common < len(a) {
		t.Errorf("only %d common samples over %d series", common, len(a))
	}
	po, pn := cOld.total(isPerf), cNew.total(isPerf)
	t.Logf("steady cycle performance calls: per category %d, bulk %d (FPIN included); all calls %d vs %d", po, pn, cOld.total(nil), cNew.total(nil))
	for _, c := range []*counting{cOld, cNew} {
		for k, n := range c.n {
			t.Logf("  %3d %s", n, k)
		}
	}
	if pn >= po {
		t.Errorf("bulk made %d performance calls, per category %d", pn, po)
	}
	// FPIN: the 10.5 server's planted host is read; the old one has none.
	fp := 0
	for _, r := range rNew {
		for _, s := range r.Samples {
			if s.Name == FPINMetric {
				fp++
			}
		}
	}
	if fp == 0 {
		t.Error("no FPIN samples from the 10.5 server")
	}
}

// 404 on the bulk path: per category in the same cycle, bulk off for an hour.
// A bulk answer missing a category: that category read on its own.
func TestBulkFallback(t *testing.T) {
	if testing.Short() {
		t.Skip("collectors against sansim")
	}
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	bulkPath := func(r *http.Request) bool {
		return strings.HasSuffix(r.URL.Path, "/performance-categories") && r.URL.Query().Get("categories") != ""
	}
	for _, tc := range []struct {
		name   string
		drop   func(w http.ResponseWriter, r *http.Request) bool
		bulkOn bool
		single string // a category also read on its own
	}{
		{"404", func(w http.ResponseWriter, r *http.Request) bool {
			if bulkPath(r) {
				http.NotFound(w, r)
				return true
			}
			return false
		}, false, ""},
		{"400", func(w http.ResponseWriter, r *http.Request) bool {
			if bulkPath(r) {
				http.Error(w, `{"message":"Invalid query parameter categories"}`, http.StatusBadRequest)
				return true
			}
			return false
		}, false, ""},
		{"list-only", func(w http.ResponseWriter, r *http.Request) bool {
			if bulkPath(r) {
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"categoryName":["StorageGroup","FEPort"]}`))
				return true
			}
			return false
		}, false, ""},
		{"partial", func(w http.ResponseWriter, r *http.Request) bool {
			if bulkPath(r) && strings.Contains(r.URL.Query().Get("categories"), "SRP") {
				q := r.URL.Query()
				var keep []string
				for _, c := range strings.Split(q.Get("categories"), ",") {
					if c != "SRP" {
						keep = append(keep, c)
					}
				}
				q.Set("categories", strings.Join(keep, ","))
				r.URL.RawQuery = q.Encode()
			}
			return false
		}, true, "/performance-categories/SRP"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := sim.New(sim.Small, 1)
			e.UniVersion = "10.5"
			col, cnt, rs := simCollector(t, e, tc.drop)
			if col.c.BulkOn() != tc.bulkOn {
				t.Errorf("bulk on %v, want %v", col.c.BulkOn(), tc.bulkOn)
			}
			got := map[string]bool{}
			for _, s := range rs[1].Samples {
				got[s.Name] = true
			}
			for _, n := range []string{"sanset_powermax_storage_group_response_time", "sanset_powermax_srp_response_time", "sanset_powermax_fe_port_percent_busy", "sanset_powermax_device_write_response_time"} {
				if !got[n] {
					// the steady cycle may have nothing new for a key; look at both
					found := false
					for _, s := range rs[0].Samples {
						found = found || s.Name == n
					}
					if !found {
						t.Errorf("no %s", n)
					}
				}
			}
			if tc.single != "" && cnt.total(func(k string) bool { return strings.HasSuffix(k, tc.single) }) == 0 {
				t.Errorf("%s not read on its own", tc.single)
			}
		})
	}
}

// The old Unisphere (10.1) is never asked the bulk path or FPIN.
func TestNo105Calls(t *testing.T) {
	if testing.Short() {
		t.Skip("collector against sansim")
	}
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	e := sim.New(sim.Small, 1)
	_, cnt, _ := simCollector(t, e, nil)
	if n := cnt.total(func(k string) bool {
		return strings.HasSuffix(k, "/performance-categories") || strings.Contains(k, "fabric-notifications") || strings.Contains(k, "fpin")
	}); n != 0 {
		t.Errorf("%d 10.5 calls to a 10.1 server", n)
	}
}

// TestMeter105 measures one steady cycle of Unisphere 0 at full scale, per
// category against bulk (docs/source-load.md). SANSET_METER105=1 to run.
func TestMeter105(t *testing.T) {
	if os.Getenv("SANSET_METER105") == "" {
		t.Skip("SANSET_METER105=1: full-scale estate, one Unisphere")
	}
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	for _, v := range []string{"", "10.5"} {
		e := sim.New(sim.Full, 1)
		e.UniVersion = v
		_, cnt, rs := simCollector(t, e, nil)
		var bytes int64
		_ = bytes
		t.Logf("version %q: steady cycle %d calls (%d performance), %d samples", v, cnt.total(nil), cnt.total(isPerf), len(rs[1].Samples))
		cnt.mu.Lock()
		for k, n := range cnt.n {
			t.Logf("  %4d %s", n, k)
		}
		cnt.mu.Unlock()
	}
}
