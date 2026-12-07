package aria

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"
)

func TestCollectorCycle(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	var mu sync.Mutex
	var begins, ends []int64
	inner := fakeAria(t)
	defer inner.Close()
	// Wrap the fake to record each stats query window.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == pathQuery {
			var q statsQuery
			b := new(json.RawMessage)
			json.NewDecoder(r.Body).Decode(b)
			json.Unmarshal(*b, &q)
			mu.Lock()
			begins = append(begins, q.Begin)
			ends = append(ends, q.End)
			mu.Unlock()
			r.Body = http.NoBody
			r.Header.Set("Content-Length", "0")
			if q.RollUpType != "AVG" {
				http.Error(w, "bad", 400)
				return
			}
			// Answer only for the requested resources, like Aria does.
			raw, _ := os.ReadFile("testdata/stats.json")
			var all struct {
				Values []map[string]any `json:"values"`
			}
			json.Unmarshal(raw, &all)
			want := map[string]bool{}
			for _, id := range q.ResourceID {
				want[id] = true
			}
			var out []map[string]any
			for _, v := range all.Values {
				if want[v["resourceId"].(string)] {
					out = append(out, v)
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"values": out})
			return
		}
		proxy(inner.URL, w, r)
	}))
	defer srv.Close()

	c, err := New(testSource(srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	col.VCNames = func() []string { return []string{"vc01", "vc02"} }
	now := time.UnixMilli(1765087560000)
	res, err := col.Cycle(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Samples) != 4 {
		t.Errorf("%d samples, want 4", len(res.Samples))
	}
	// vm-3 has no data: re-fetched once (1 extra batch), still missing.
	if len(begins) != 3 {
		t.Errorf("%d stats queries, want 2 batches + 1 re-fetch", len(begins))
	}
	if res.Pull.Objects != 2 || !res.Pull.OK || res.Pull.Progress != 1 {
		t.Errorf("pull %+v", res.Pull)
	}
	// vm-1 and vm-2 are both app01, in two vCenters: their series differ by vc.
	vcOf := map[string]string{}
	for _, s := range res.Samples {
		l := map[string]string{}
		for _, x := range s.Labels {
			l[x.Name] = x.Value
		}
		if l["vm"] != "app01" {
			t.Errorf("labels %+v", s.Labels)
		}
		vcOf[l["aria_id"]] = l["vc"]
	}
	if vcOf["vm-1"] != "vc01" || vcOf["vm-2"] != "vc02" {
		t.Errorf("vc per resource %v, want vm-1 vc01 (VCURL host), vm-2 vc02 (bare VCURL)", vcOf)
	}
	if got := col.VC(col.byID["vm-3"]); got != "" {
		t.Errorf("vm-3 (no adapter) vc %q, want empty", got)
	}
	if res.Pull.Lag != time.Minute {
		t.Errorf("lag %v, want 1m", res.Pull.Lag)
	}

	// Second cycle, 20 minutes later (missed cycles): window starts one interval
	// before the newest stored sample, so the gap is refilled.
	begins = nil
	if _, err := col.Cycle(context.Background(), now.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	want := time.UnixMilli(1765087500000).Add(-5 * time.Minute).UnixMilli()
	if len(begins) == 0 || begins[0] != want {
		t.Errorf("refill begin %v, want %v", begins, want)
	}

	// The gap checker asks for a refill from 3 hours ago: the next window starts there.
	from := now.Add(-3 * time.Hour)
	col.RefillFrom(from)
	begins, ends = nil, nil
	if _, err := col.Cycle(context.Background(), now.Add(25*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if len(begins) == 0 || begins[0] != from.Add(-5*time.Minute).UnixMilli() {
		t.Errorf("gap refill begin %v, want %v", begins, from.Add(-5*time.Minute).UnixMilli())
	}
	// One catch-up step per cycle: the window is capped at RefillStep.
	if len(ends) == 0 || ends[0] != from.Add(25*time.Minute).UnixMilli() {
		t.Errorf("gap refill end %v, want begin + 30m", ends)
	}
}

func TestMetricName(t *testing.T) {
	tests := map[string]string{
		"virtualDisk|totalReadLatency_average": "sanset_vm_read_latency_ms",
		"disk|commandsAveraged_average":        "sanset_aria_disk_commandsaveraged_average",
	}
	for in, want := range tests {
		if got := MetricName(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

func proxy(base string, w http.ResponseWriter, r *http.Request) {
	req, _ := http.NewRequest(r.Method, base+r.URL.RequestURI(), r.Body)
	req.Header = r.Header.Clone()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	defer resp.Body.Close()
	for k, v := range resp.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(resp.StatusCode)
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		w.Write(buf[:n])
		if err != nil {
			return
		}
	}
}
