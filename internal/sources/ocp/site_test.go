package ocp

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Quantities the API server keeps in the form they were written.
func TestParseQuantityForms(t *testing.T) {
	for _, tc := range []struct {
		q    string
		want int64
		ok   bool
	}{
		{"100Gi", 100 << 30, true},
		{"50G", 50e9, true},
		{"107374182400", 107374182400, true},
		{"1e3", 1000, true},
		{"1073741824e2", 107374182400, true},
		{"12E9", 12e9, true},
		{"500k", 500e3, true},
		{"500K", 500e3, true},
		{"1536Mi", 1536 << 20, true},
		{"1.5Gi", 3 << 29, true},
		{"1500000m", 1500, true},
		{" 10Gi ", 10 << 30, true},
		{"8E", 8e18, true},
		{"16Ei", 0, false}, // past int64
		{"N/A", 0, false},
		{"10 GB", 0, false},
		{"-", 0, false},
		{"1e400", 0, false},
	} {
		got, ok := parseQuantityOK(tc.q)
		if got != tc.want || ok != tc.ok {
			t.Errorf("%q: %d %v, want %d %v", tc.q, got, ok, tc.want, tc.ok)
		}
	}
}

// Static FC WWIDs as admins copy them.
func TestWWIDForms(t *testing.T) {
	const naa = "naa.60000970000120000001533030303032"
	for _, tc := range []struct{ in, want string }{
		{"360000970000120000001533030303032", naa},
		{"60000970000120000001533030303032", naa},
		{"scsi-360000970000120000001533030303032", naa},
		{"wwn-0x60000970000120000001533030303032", naa},
		{"naa.60000970000120000001533030303032", naa},
		{"NAA.60000970000120000001533030303032", naa},
		{"0x60000970000120000001533030303032", naa},
		{"60:00:09:70:00:01:20:00:00:01:53:30:30:30:30:32", naa},
		{"3600A0980383030523424457A4A695A51", "naa.600a0980383030523424457a4a695a51"},
		{"TBD", ""},
		{"", ""},
	} {
		if got := WWIDToNAA(tc.in); got != tc.want {
			t.Errorf("%q: %q, want %q", tc.in, got, tc.want)
		}
	}
}

// An expired continue token whose 410 carries a fresh one goes on with it
// (no restart, no page read twice), also when every token expires.
func TestListGoneWithToken(t *testing.T) { testListGone(t, "page2-fresh") }

// A token of a long namespace/pod key ends past the first 512 bytes of the
// Status: the restart of a cut token would read page 1 again.
func TestListGoneWithLongToken(t *testing.T) { testListGone(t, strings.Repeat("A", 700)+"-fresh") }

func testListGone(t *testing.T, fresh string) {
	inner := fakeAPI(t)
	defer inner.Close()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		q := r.URL.Query()
		if c := q.Get("continue"); c == "page2" {
			w.WriteHeader(http.StatusGone)
			fmt.Fprintf(w, `{"kind":"Status","apiVersion":"v1","metadata":{"continue":"%s"},"status":"Failure","message":"The provided continue parameter is too old to display a consistent list result. You can start a new list without the continue parameter, or use the continue token in this response to retrieve the remainder of the results. Continuing with the provided token results in an inconsistent list - objects that were created, modified, or deleted between the time the first chunk was returned and now may show up in the list.","reason":"Expired","code":410}`, fresh)
			return
		} else if c == fresh {
			q.Set("continue", "page2")
			r.URL.RawQuery = q.Encode()
		}
		proxyTo(inner.URL, w, r)
	}))
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	inv, err := c.ReadInventory(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.PVs) != 8 || calls.Load() != 6 {
		t.Errorf("%d PVs in %d calls, want 8 in 6 (classes, page 1, 410, page 2, pods, nodes)", len(inv.PVs), calls.Load())
	}
	if !strings.Contains(strings.Join(inv.Problems, ";"), "expired 1 time") {
		t.Errorf("problems %q", inv.Problems)
	}
}

// A server that ignores continue (same token back) stops the list at the
// second answer instead of calling until the deadline.
func TestListContinueIgnored(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"metadata":{"continue":"tok1"},"items":[{"metadata":{"name":"pv-a"}}]}`)
	}))
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	_, err := c.ReadInventory(context.Background(), time.Now())
	// Two calls for the storage classes (noted, not fatal), two for the PVs.
	if err == nil || !strings.Contains(err.Error(), "twice") || calls.Load() != 4 {
		t.Errorf("err %v after %d calls", err, calls.Load())
	}
}

// A 403 on pods keeps the PVs, and the collector carries the last read's
// pod links over instead of showing every claim unused.
func TestPodsForbiddenKeepsPVs(t *testing.T) {
	inner := fakeAPI(t)
	defer inner.Close()
	var forbid atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if forbid.Load() && r.URL.Path == "/api/v1/pods" {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"kind":"Status","reason":"Forbidden","code":403}`)
			return
		}
		proxyTo(inner.URL, w, r)
	}))
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	dir := t.TempDir()
	now := time.Now()
	col := NewCollector(c, dir)
	if _, err := col.Cycle(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	check := func(what string, col *Collector, at time.Time) {
		t.Helper()
		r, err := col.Cycle(context.Background(), at)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		inv := col.inv
		if r.Inventory != nil {
			inv = r.Inventory
		}
		by := map[string]PV{}
		for _, pv := range inv.PVs {
			by[pv.Name] = pv
		}
		if len(inv.PVs) != 8 || strings.Join(by["pvc-pmax-1"].Pods, ",") != "billing/db-0" || inv.Pods != 5 {
			t.Errorf("%s: %d PVs, pmax pods %v, pods %d", what, len(inv.PVs), by["pvc-pmax-1"].Pods, inv.Pods)
		}
	}
	forbid.Store(true)
	check("403 in memory", col, now.Add(time.Hour))
	check("403 after restart", NewCollector(c, dir), now.Add(2*time.Hour))
	// The probe says so in a plain line.
	if r := c.Probe(context.Background(), now); !strings.Contains(r.Notes["left out"], "pods cannot be listed") {
		t.Errorf("probe notes %v", r.Notes)
	}
}

// NaN and +Inf from Thanos are left out, the rest kept.
func TestParseVectorNonFinite(t *testing.T) {
	var v promVector
	v.Status = "success"
	for i, val := range []string{"10", "NaN", "+Inf", "-Inf", "20"} {
		v.Data.Result = append(v.Data.Result, struct {
			Metric map[string]string `json:"metric"`
			Value  [2]any            `json:"value"`
		}{map[string]string{"namespace": "ns", "persistentvolumeclaim": fmt.Sprint("c", i)}, [2]any{1.7e9, val}})
	}
	ss, err := ParseVector(&v, "sanset_pvc_used_bytes", "ocp-1")
	if err != nil || len(ss) != 2 {
		t.Fatalf("%d samples, err %v", len(ss), err)
	}
	for _, s := range ss {
		if math.IsNaN(s.Value) || math.IsInf(s.Value, 0) {
			t.Errorf("non-finite %v", s.Value)
		}
	}
}
