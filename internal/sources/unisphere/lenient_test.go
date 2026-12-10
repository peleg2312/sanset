package unisphere

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sched"
)

// sansim unisphere-perf-na: metric values as text, "NaN", "N/A", -1, null,
// and timestamps as text or seconds. Each unusable value is left out and
// counted; the rest of the row, instance and answer are kept.
func TestPerfValue(t *testing.T) {
	for _, tc := range []struct {
		in      string
		want    float64
		ok, bad bool
	}{
		{`12.5`, 12.5, true, false},
		{`0`, 0, true, false},
		{`"12.5"`, 12.5, true, false},
		{`"1,024.5"`, 1024.5, true, false},
		{`" 7 "`, 7, true, false},
		{`"NaN"`, 0, false, true},
		{`"N/A"`, 0, false, true},
		{`"-"`, 0, false, true},
		{`-1`, 0, false, true},
		{`"Infinity"`, 0, false, true},
		{`null`, 0, false, false},
		{``, 0, false, false},
		{`{"a":1}`, 0, false, false},
		{`true`, 0, false, false},
	} {
		f, ok, bad := perfValue(json.RawMessage(tc.in))
		if f != tc.want || ok != tc.ok || bad != tc.bad {
			t.Errorf("perfValue(%s) = %v %v %v, want %v %v %v", tc.in, f, ok, bad, tc.want, tc.ok, tc.bad)
		}
	}
}

func TestPerfTime(t *testing.T) {
	want := time.UnixMilli(1765087500000).UTC()
	for _, tc := range []struct {
		in string
		ok bool
	}{
		{`1765087500000`, true},
		{`1.7650875e12`, true},
		{`"1765087500000"`, true},
		{`1765087500`, true}, // epoch seconds
		{`"2025-12-07T06:05:00Z"`, true},
		{`"2025-12-07T08:05:00+02:00"`, true},
		{`"N/A"`, false},
		{`null`, false},
		{`0`, false},
	} {
		got, ok := perfTime(json.RawMessage(tc.in))
		if ok != tc.ok || ok && !got.Equal(want) {
			t.Errorf("perfTime(%s) = %v %v, want %v %v", tc.in, got, ok, want, tc.ok)
		}
	}
}

func TestToSamplesLenient(t *testing.T) {
	var m CategoryMetrics
	body := `{"id":"StorageGroup","metric_instances":[
	 {"id":"SG1","metrics":[{"Timestamp":"1765087500000","HostIOs":"1,520.5","ResponseTime":"NaN","HostMBs":-1,"ReadResponseTime":null}]},
	 {"id":"SG2","metrics":[{"Timestamp":1765087500,"HostIOs":10,"ResponseTime":0.5}]},
	 {"id":"SG3","metrics":[{"Timestamp":"N/A","HostIOs":3}]}]}`
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	samples, newest := toSamples("u", "A1", "StorageGroup", m, time.Time{})
	for _, s := range samples {
		got[s.Name+"/"+s.Labels[1].Value] = s.Value
	}
	want := map[string]float64{
		"sanset_powermax_storage_group_host_ios/SG1": 1520.5,
		"sanset_powermax_storage_group_host_ios/SG2": 10, "sanset_powermax_storage_group_response_time/SG2": 0.5,
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("samples %v, want %v", got, want)
	}
	if !newest.Equal(time.UnixMilli(1765087500000)) {
		t.Errorf("newest %v", newest)
	}
	b := scanBad("StorageGroup", m)
	if b.Values != 2 || b.Rows != 1 || !strings.Contains(b.String(), "2 values SANset cannot read") {
		t.Errorf("scanBad %+v %q", b, b.String())
	}
	if ts, ok := m.Newest(); !ok || !ts.Equal(newest) {
		t.Errorf("Newest %v %v", ts, ok)
	}
}

// sansim unisphere-string-sizes: cap_gb, allocated_percent and SRP
// capacity as text. A size SANset cannot read keeps the device, without size.
func TestParseVolumesStringSizes(t *testing.T) {
	raw := json.RawMessage(`[
	 {"id":"00001","wwn":"60000970000120000001533030303031","cap_gb":"1,024.00","allocated_percent":"25.0"},
	 {"id":"00002","wwn":"60000970000120000001533030303032","cap_gb":"12 GB"},
	 {"id":"00003","wwn":"60000970000120000001533030303033","cap_gb":"N/A","allocated_percent":"N/A"},
	 {"id":"00004","wwn":"60000970000120000001533030303034","cap_mb":"2048"},
	 {"id":"00005","wwn":"60000970000120000001533030303035","cap_gb":null}]`)
	vs, bad, err := parseVolumesBad(raw, "000120000001")
	if err != nil || len(vs) != 5 {
		t.Fatalf("%d volumes, %v", len(vs), err)
	}
	want := []int64{1024 << 30, 12 << 30, 0, 2048 << 20, 0}
	for i, v := range vs {
		if v.SizeBytes != want[i] {
			t.Errorf("%s size %d, want %d", v.ID, v.SizeBytes, want[i])
		}
	}
	if vs[0].AllocBytes == nil || *vs[0].AllocBytes != 256<<30 {
		t.Errorf("alloc %v", vs[0].AllocBytes)
	}
	if bad.Size != 1 || bad.Alloc != 1 || !strings.Contains(bad.String(), `1 volumes with a size SANset cannot read, 1 volumes with a used capacity SANset cannot read (00003 cap_gb N/A)`) {
		t.Errorf("bad %+v %q", bad, bad.String())
	}
}

func TestParseSRPStrings(t *testing.T) {
	for _, tc := range []struct {
		body        string
		total, used float64
		haveUsed    bool
	}{
		{`{"srp_capacity":{"usable_total_tb":"300.0","usable_used_tb":"252"}}`, 300 * tb, 252 * tb, true},
		{`{"srp_capacity":{"usable_total_tb":300,"usable_used_tb":null}}`, 300 * tb, 0, false},
		{`{"srp_capacity":{"usable_total_tb":"1,024.5","usable_used_tb":"N/A"}}`, 1024.5 * tb, 0, false},
		{`{"total_usable_cap_gb":"2048","total_allocated_cap_gb":1024}`, 2048 * gb, 1024 * gb, true},
		// Both forms: the TB form wins every time (was map order). _gb beside an srp_capacity that lacks it.
		{`{"srp_capacity":{"usable_total_tb":2,"usable_used_tb":1},"total_usable_cap_gb":2047,"total_allocated_cap_gb":1023}`, 2 * tb, 1 * tb, true},
		{`{"srp_capacity":{"snapshot_total_tb":1},"total_usable_cap_gb":2048,"total_allocated_cap_gb":1024}`, 2048 * gb, 1024 * gb, true},
	} {
		var obj map[string]json.RawMessage
		json.Unmarshal([]byte(tc.body), &obj)
		s := parseSRP("SRP_1", obj)
		if !s.HaveTotal || s.Total != tc.total || s.HaveUsed != tc.haveUsed || s.Used != tc.used {
			t.Errorf("%s: %+v", tc.body, s)
		}
	}
}

// sansim unisphere-sg-gone: a storage group deleted since the hourly
// inventory makes Unisphere refuse the whole "id in (...)" re-fetch. The
// batch is split (bounded), the groups that exist come back, and the gone
// one is not asked again until the next inventory.
func TestRefetchSplitsRefusedBatch(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		f := r.URL.Query().Get("filter")
		_, list, _ := strings.Cut(f, "id in (")
		ids := strings.Split(strings.TrimSuffix(list, ")"), ";")
		var inst []string
		for _, id := range ids {
			if id == "SG_GONE" {
				http.Error(w, `{"message":"Storage Group SG_GONE not found"}`, http.StatusBadRequest)
				return
			}
			inst = append(inst, `{"id":"`+id+`","metrics":[{"Timestamp":1765087500000,"HostIOs":1}]}`)
		}
		w.Write([]byte(`{"id":"StorageGroup","metric_instances":[` + strings.Join(inst, ",") + `]}`))
	}))
	defer srv.Close()
	c, err := New(testSource(srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	var miss []string
	for i := range 60 {
		miss = append(miss, fmt.Sprintf("SG_%02d", i))
	}
	miss[7] = "SG_GONE"
	got, err := col.refetch(context.Background(), "A1", "StorageGroup", nil, miss)
	if err != nil || len(got) != 59 {
		t.Fatalf("first: %d instances, %v", len(got), err)
	}
	// Bounded: each refused call is asked twice (once without
	// metric_type=All, category()), each split adds two calls.
	first := calls
	if limit := 2*(1+2*maxRefetchSplits) + 1; first > limit {
		t.Errorf("%d calls, want at most %d", first, limit)
	}
	got, _ = col.refetch(context.Background(), "A1", "StorageGroup", nil, miss)
	if len(got) != 59 || calls-first != 2 { // 50 + 9 ids, SG_GONE left out
		t.Errorf("second: %d instances in %d calls, want 59 in 2", len(got), calls-first)
	}
}

// sansim unisphere-perf-refused: one array refuses performance data (not
// registered for performance, or 401/403 for a role missing on that array).
// The other array is read; the cycle is partial, so the breaker never
// opens for the whole server.
func TestCycleOneArrayRefused(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	inner := fakeUnisphere(t, "version.json")
	defer inner.Close()
	u, _ := url.Parse(inner.URL)
	proxy := httputil.NewSingleHostReverseProxy(u)
	for _, code := range []int{http.StatusForbidden, http.StatusUnauthorized, http.StatusBadRequest, http.StatusNotFound} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/systems/000120000002/performance-categories/") {
				http.Error(w, `{"message":"Performance is not enabled for this array"}`, code)
				return
			}
			proxy.ServeHTTP(w, r)
		}))
		c, err := New(testSource(srv.URL), nil)
		if err != nil {
			t.Fatal(err)
		}
		col := NewCollector(c)
		r, err := col.Cycle(context.Background(), time.UnixMilli(1765087560000))
		srv.Close()
		if err == nil || !sched.IsPartial(err) {
			t.Errorf("%d: err %v, want partial", code, err)
		}
		if len(r.Samples) == 0 || r.Pull.Progress != 0.5 {
			t.Errorf("%d: %d samples, progress %v", code, len(r.Samples), r.Pull.Progress)
		}
	}
}

// sansim unisphere-array-503 (inventory): the first array answers 503 on
// every call. The arrays after it still get their hourly inventory; the
// server counts as busy only when a second array answers 503 too.
func TestInventoryOneArray503(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	inner := fakeUnisphere(t, "version.json")
	defer inner.Close()
	u, _ := url.Parse(inner.URL)
	proxy := httputil.NewSingleHostReverseProxy(u)
	bad := []string{"000120000001"}
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		b := bad
		mu.Unlock()
		for _, a := range b {
			if strings.Contains(r.URL.Path, "/systems/"+a+"/") {
				w.Header().Set("Retry-After", "0")
				http.Error(w, "busy", http.StatusServiceUnavailable)
				return
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	defer srv.Close()
	src := testSource(srv.URL)
	src.Budget.Retries = new(int)
	c, _ := New(src, nil)
	col := NewCollector(c)
	err := col.inventory(context.Background(), time.Now())
	if err == nil || col.invBusy {
		t.Errorf("one array 503: err %v, busy %v", err, col.invBusy)
	}
	if len(col.sgIDs["000120000002"]) == 0 || col.counts["000120000002"][0] == 0 {
		t.Errorf("array after the 503 not read: %v %v", col.sgIDs, col.counts)
	}
	mu.Lock()
	bad = []string{"000120000001", "000120000002"}
	mu.Unlock()
	if col.inventory(context.Background(), time.Now()); !col.invBusy {
		t.Error("two arrays 503: want the server busy")
	}
}
