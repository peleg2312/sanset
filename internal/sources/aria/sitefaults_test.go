package aria

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Site answers our simulator never gave (docs/simulation.md, aria-* modes).

func TestStatNum(t *testing.T) {
	tests := []struct {
		raw  string
		ok   bool
		want float64
	}{
		{`1.5`, true, 1.5},
		{`"1.5"`, true, 1.5},
		{`" 2 "`, true, 2},
		{`"1,024"`, true, 1024},
		{`1765087200000`, true, 1765087200000},
		{`null`, false, 0},
		{`"NaN"`, false, 0},
		{`"Infinity"`, false, 0},
		{`"-Infinity"`, false, 0},
		{`"N/A"`, false, 0},
		{`"-"`, false, 0},
		{`""`, false, 0},
		{`true`, false, 0},
		{`[1]`, false, 0},
	}
	for _, tc := range tests {
		t.Run(tc.raw, func(t *testing.T) {
			var n statNum
			if err := json.Unmarshal([]byte(tc.raw), &n); err != nil {
				t.Fatalf("decode error %v: one value must never fail the batch", err)
			}
			if n.ok != tc.ok || (tc.ok && n.v != tc.want) {
				t.Errorf("got %v ok=%v, want %v ok=%v", n.v, n.ok, tc.want, tc.ok)
			}
		})
	}
}

// Strings, null, "NaN", "Infinity", "N/A", timestamps as strings and in
// seconds: the readable points are kept, the rest left out and counted.
// Before, any of these failed the whole batch (and so the cycle).
func TestFlattenOddValues(t *testing.T) {
	b, err := os.ReadFile("testdata/stats_odd.json")
	if err != nil {
		t.Fatal(err)
	}
	var resp statsResponse
	if err := resp.DecodeStream(strings.NewReader(string(b))); err != nil {
		t.Fatalf("decode: %v", err)
	}
	a := flatten(resp)
	got := map[string]float64{}
	for _, s := range a.Samples {
		got[fmt.Sprintf("%s %s %d", s.ResourceID, s.Key, s.Time.Unix())] = s.Value
	}
	want := map[string]float64{
		"vm-1 virtualDisk|totalReadLatency_average 1765087200": 1.5,
		"vm-1 virtualDisk|totalReadLatency_average 1765087500": 2.25,
		"vm-1 virtualDisk|readLatency_peak 1765087800":         14,
		"vm-2 virtualDisk|totalReadLatency_average 1765087500": 1024, // timestamp in seconds
	}
	if len(got) != len(want) {
		t.Errorf("samples %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	if a.Skipped.Values != 4 || a.Skipped.ValueExample != "null" { // null, NaN, Infinity, N/A
		t.Errorf("skipped %+v", a.Skipped)
	}
	if l := a.Skipped.Lines(); len(l) != 1 || !strings.Contains(l[0], "4 values SANset cannot read") {
		t.Errorf("lines %q", l)
	}
	for _, id := range []string{"vm-1", "vm-2", "vm-3", "vm-4"} {
		if !a.Seen[id] {
			t.Errorf("%s not seen", id)
		}
	}
}

func TestStatsEmptyBody(t *testing.T) {
	for _, body := range []string{"", " \n", "{}", `{"values":[]}`} {
		var resp statsResponse
		if err := resp.DecodeStream(strings.NewReader(body)); err != nil {
			t.Errorf("%q: %v", body, err)
		}
	}
	var resp statsResponse
	if err := resp.DecodeStream(strings.NewReader("<html>")); err == nil {
		t.Error("an HTML page must stay an error")
	}
}

// statsServer answers the stats query for every asked id, refusing a whole
// batch with refuseCode when it holds an id in gone.
func statsServer(t *testing.T, refuseCode int, gone ...string) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case pathAcquire:
			w.Write([]byte(`{"token":"t0k"}`))
		case pathRelease:
		case pathQuery:
			calls.Add(1)
			var q statsQuery
			json.NewDecoder(r.Body).Decode(&q)
			for _, id := range q.ResourceID {
				for _, g := range gone {
					if id == g {
						http.Error(w, `{"message":"Resource `+g+` does not exist"}`, refuseCode)
						return
					}
				}
			}
			var vals []string
			for _, id := range q.ResourceID {
				vals = append(vals, `{"resourceId":"`+id+`","stat-list":{"stat":[{"timestamps":[1765087500000],"statKey":{"key":"k"},"data":[1]}]}}`)
			}
			w.Write([]byte(`{"values":[` + strings.Join(vals, ",") + `]}`))
		}
	}))
	return srv, &calls
}

// A VM deleted between the hourly list and the 5-minute stats makes Aria
// refuse its whole batch. Split once: the half without it is kept, the
// half with it is left out. Both halves refused: the batch is an error.
func TestQueryBatchSplit(t *testing.T) {
	ids := []string{"a", "b", "c", "d"}
	tests := []struct {
		name        string
		code        int
		gone        []string
		wantSamples int
		wantRefused []string
		wantCalls   int64
		wantErr     bool
	}{
		{"all fine", 404, nil, 4, nil, 1, false},
		{"one gone, 404", 404, []string{"c"}, 2, []string{"c", "d"}, 3, false},
		{"one gone, 400", 400, []string{"a"}, 2, []string{"a", "b"}, 3, false},
		{"one gone, 500", 500, []string{"d"}, 2, []string{"c", "d"}, 3, false},
		{"one in each half", 404, []string{"a", "d"}, 0, nil, 3, true},
		{"403 is about all of it: no split", 403, []string{"a"}, 0, nil, 1, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SANSET_TEST_ARIA_PW", "pw")
			srv, calls := statsServer(t, tc.code, tc.gone...)
			defer srv.Close()
			src := testSource(srv.URL)
			src.Budget.Retries = new(int) // 0: count our calls, not the client's retries
			c, _ := New(src, nil)
			c.Login(context.Background())
			var noSplit atomic.Bool
			a, err := c.QueryBatch(context.Background(), ids, time.UnixMilli(1765087200000), time.UnixMilli(1765087560000), &noSplit)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err %v, wantErr %v", err, tc.wantErr)
			}
			if len(a.Samples) != tc.wantSamples || fmt.Sprint(a.Refused) != fmt.Sprint(tc.wantRefused) {
				t.Errorf("samples %d refused %v, want %d %v", len(a.Samples), a.Refused, tc.wantSamples, tc.wantRefused)
			}
			if calls.Load() != tc.wantCalls {
				t.Errorf("%d calls, want %d", calls.Load(), tc.wantCalls)
			}
			if tc.wantErr && tc.code == 404 && !noSplit.Load() {
				t.Error("a split that failed whole must stop further splits this cycle")
			}
		})
	}
}

// The collector leaves a refused VM out until the next complete list: one
// split once, not every cycle; the cycle itself succeeds.
func TestCollectorRefusedVM(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	stats, calls := statsServer(t, 404, "vm-2")
	defer stats.Close()
	inner := fakeAria(t)
	defer inner.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == pathQuery {
			proxy(stats.URL, w, r)
			return
		}
		proxy(inner.URL, w, r)
	}))
	defer srv.Close()
	src := testSource(srv.URL)
	src.Aria.BatchSize = 3
	c, _ := New(src, nil)
	col := NewCollector(c)
	now := time.UnixMilli(1765087560000)
	r, err := cycleCommit(col, now)
	if err != nil || !r.Pull.OK {
		t.Fatalf("one deleted VM failed the cycle: %v", err)
	}
	// vm-1, vm-2, vm-3 in one batch: refused, split [vm-1] [vm-2 vm-3].
	if len(r.Samples) != 1 || !strings.Contains(fmt.Sprint(r.Samples[0].Labels), "vm-1") {
		t.Errorf("samples %v", r.Samples)
	}
	if calls.Load() != 3 {
		t.Errorf("%d stats calls, want 3 (batch + 2 halves)", calls.Load())
	}
	if !col.refused["vm-2"] || !col.refused["vm-3"] {
		t.Errorf("refused %v", col.refused)
	}
	calls.Store(0)
	if _, err := cycleCommit(col, now.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Errorf("next cycle: %d stats calls, want 1 (refused VMs not asked again)", calls.Load())
	}
	// The hourly list asks every VM again (vm-2 is still gone: split again).
	calls.Store(0)
	cycleCommit(col, now.Add(time.Hour))
	if !col.refused["vm-2"] || calls.Load() < 3 {
		t.Errorf("after the hourly list: %d calls, refused %v", calls.Load(), col.refused)
	}
}

// pagedServer serves n resources. total: announce totalCount. cap: the
// server's largest page (0: as asked). ignorePage: always page 0.
func pagedServer(n int, total bool, cap int, ignorePage bool) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case pathAcquire:
			w.Write([]byte(`{"token":"t0k"}`))
		case pathList:
			var page, size int
			fmt.Sscan(r.URL.Query().Get("page"), &page)
			fmt.Sscan(r.URL.Query().Get("pageSize"), &size)
			if cap > 0 && size > cap {
				size = cap
			}
			if ignorePage {
				page = 0
			}
			var list []string
			for i := page * size; i < min(n, (page+1)*size); i++ {
				list = append(list, fmt.Sprintf(`{"identifier":"vm-%d","resourceKey":{"name":"n%d"}}`, i, i))
			}
			pi := `"page":` + fmt.Sprint(page)
			if total {
				pi += `,"totalCount":` + fmt.Sprint(n)
			}
			fmt.Fprintf(w, `{"pageInfo":{%s},"resourceList":[%s]}`, pi, strings.Join(list, ","))
		}
	}))
}

func TestListPaging(t *testing.T) {
	tests := []struct {
		name       string
		n, ask     int
		total      bool
		cap        int
		ignorePage bool
		wantN      int
		wantErr    bool
		maxCalls   int64
	}{
		{"total, as asked", 25, 10, true, 0, false, 25, false, 3},
		{"no totalCount", 25, 10, false, 0, false, 25, false, 3},
		{"no totalCount, exact pages", 20, 10, false, 0, false, 20, false, 3},
		{"server caps page size", 25, 10, true, 4, false, 25, false, 7},
		{"server caps, no totalCount", 25, 10, false, 4, false, 25, false, 8},
		{"no totalCount, fewer than a page", 3, 10, false, 0, false, 3, false, 2},
		{"server ignores page: stops", 25, 10, true, 0, true, 10, true, 2},
		{"server ignores page, no total: stops", 25, 10, false, 0, true, 10, true, 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := pagedServer(tc.n, tc.total, tc.cap, tc.ignorePage)
			defer srv.Close()
			src := testSource(srv.URL)
			src.Aria.PageSize = tc.ask
			c, _ := New(src, nil)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			res, total, err := c.ListResources(ctx)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err %v, wantErr %v", err, tc.wantErr)
			}
			if len(res) != tc.wantN {
				t.Errorf("%d resources, want %d", len(res), tc.wantN)
			}
			if !tc.wantErr && total != len(res) {
				t.Errorf("total %d for %d resources: the collector would call it incomplete", total, len(res))
			}
			if calls := c.http.Stats().Calls; calls > tc.maxCalls {
				t.Errorf("%d calls, want at most %d", calls, tc.maxCalls)
			}
		})
	}
}

// The token goes away mid-cycle (expiry, an Aria node restart): log in
// again once and go on, also with batches running in parallel.
func TestReloginMidCycle(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	var mu sync.Mutex
	tok, uses, logins := 0, 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case pathAcquire:
			tok++
			uses = 0
			logins++
			fmt.Fprintf(w, `{"token":"t%d"}`, tok)
			return
		case pathRelease:
			return
		}
		if r.Header.Get("Authorization") != fmt.Sprintf("OpsToken t%d", tok) || uses >= 2 {
			http.Error(w, "token expired", http.StatusUnauthorized)
			return
		}
		uses++
		w.Write([]byte(`{"values":[{"resourceId":"x","stat-list":{"stat":[{"timestamps":[1765087500000],"statKey":{"key":"k"},"data":[1]}]}}]}`))
	}))
	defer srv.Close()
	c, _ := New(testSource(srv.URL), nil)
	ctx := context.Background()
	if err := c.Login(ctx); err != nil {
		t.Fatal(err)
	}
	for i := range 6 {
		if _, err := c.QueryStats(ctx, []string{"x"}, time.Unix(0, 0), time.Unix(1, 0)); err != nil {
			t.Fatalf("query %d: %v", i, err)
		}
	}
	if c.Relogins() != 2 || logins != 3 {
		t.Errorf("relogins %d, logins %d; want 2 and 3", c.Relogins(), logins)
	}
	// Parallel batches meeting the same 401 share one login.
	mu.Lock()
	uses = 2
	mu.Unlock()
	before := c.Relogins()
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.QueryStats(ctx, []string{"x"}, time.Unix(0, 0), time.Unix(1, 0))
		}()
	}
	wg.Wait()
	if n := c.Relogins() - before; n != 1 {
		t.Errorf("%d re-logins for 2 parallel 401s, want 1", n)
	}
}

// An adapter instance added or removed while paging: the adapters that
// came still map their vCenters (before: none did, every VM had vc="").
func TestListAdaptersShort(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") != "0" {
			w.Write([]byte(`{"pageInfo":{"totalCount":3},"resourceList":[]}`))
			return
		}
		w.Write([]byte(`{"pageInfo":{"totalCount":3},"resourceList":[
			{"identifier":"a1","resourceKey":{"name":"vc01","resourceIdentifiers":[{"identifierType":{"name":"VMEntityVCID"},"value":"U1"}]}},
			{"identifier":"a2","resourceKey":{"name":"vc02","resourceIdentifiers":[{"identifierType":{"name":"VMEntityVCID"},"value":"U2"}]}}]}`))
	}))
	defer srv.Close()
	src := testSource(srv.URL)
	src.Aria.PageSize = 10
	c, _ := New(src, nil)
	ads, err := c.ListAdapters(context.Background())
	if err != nil || len(ads) != 2 {
		t.Fatalf("%d adapters, err %v", len(ads), err)
	}
}

// Error JSON under HTTP 200 (a gateway rewrote the status): a list answer
// without resourceList and pageInfo is an error, not an empty VM list; a
// stats answer naming httpStatusCode 500 splits like a real 500.
func TestErrorJSONUnder200(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	errBody := `{"message":"Internal Server Error","httpStatusCode":500,"apiErrorCode":500}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case pathAcquire:
			w.Write([]byte(`{"token":"t"}`))
		case pathList:
			w.Write([]byte(errBody))
		case pathQuery:
			var q statsQuery
			json.NewDecoder(r.Body).Decode(&q)
			if len(q.ResourceID) > 1 {
				w.Write([]byte(errBody))
				return
			}
			fmt.Fprintf(w, `{"values":[{"resourceId":%q,"stat-list":{"stat":[{"timestamps":[1765087500000],"statKey":{"key":"k"},"data":[1]}]}}]}`, q.ResourceID[0])
		}
	}))
	defer srv.Close()
	c, _ := New(testSource(srv.URL), nil)
	ctx := context.Background()
	if err := c.Login(ctx); err != nil {
		t.Fatal(err)
	}
	if res, _, err := c.ListResources(ctx); err == nil {
		t.Errorf("error JSON read as a resource list of %d", len(res))
	}
	a, err := c.QueryBatch(ctx, []string{"a", "b"}, time.Unix(0, 0), time.Unix(1, 0), nil)
	if err != nil || len(a.Samples) != 2 || !a.Seen["a"] || !a.Seen["b"] {
		t.Errorf("split after error JSON: %+v, %v", a, err)
	}
}
