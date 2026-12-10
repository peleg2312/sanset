package unisphere

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// One array failing, or answering no volumes, keeps its last good inventory
// and never stops the other array; invAt always advances.
func TestInventoryPerArray(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	inner := fakeUnisphere(t, "version.json")
	defer inner.Close()
	u, _ := url.Parse(inner.URL)
	proxy := httputil.NewSingleHostReverseProxy(u)
	var mode atomic.Value // "", "500", "empty"
	mode.Store("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/systems/000120000002/volumes") {
			switch mode.Load() {
			case "500":
				http.Error(w, "boom", 500)
				return
			case "empty":
				w.Write([]byte(`[]`))
				return
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	defer srv.Close()
	src := testSource(srv.URL)
	src.Unisphere.Categories = []string{"StorageGroup"}
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	col := NewCollector(c)
	col.Dir = dir
	now := time.UnixMilli(1765087560000)
	vols := func() map[string]int {
		invs, _ := LoadDir(dir)
		out := map[string]int{}
		for _, a := range invs[0].Arrays {
			out[a.Array] = len(a.Volumes)
		}
		return out
	}
	if _, err := col.Cycle(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mode    string
		restart bool
		wantErr bool
		want2   int
	}{
		{"500", false, true, 3},
		{"500", true, true, 3}, // new leader: the saved file is the last good
		{"empty", false, false, 3},
		{"", false, false, 3},
	} {
		mode.Store(tc.mode)
		if tc.restart {
			col = NewCollector(c)
			col.Dir = dir
		}
		now = now.Add(time.Hour)
		before := col.invAt
		res, err := col.Cycle(context.Background(), now)
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: err %v", tc.mode, err)
		}
		if v := vols(); v["000120000001"] != 3 || v["000120000002"] != tc.want2 {
			t.Errorf("%s: saved volumes %v", tc.mode, v)
		}
		if len(col.arrays) != 2 {
			t.Errorf("%s: arrays %v, want both (perf goes on)", tc.mode, col.arrays)
		}
		if !col.invAt.After(before) {
			t.Errorf("%s: invAt did not advance", tc.mode)
		}
		if res.Pull.Progress != 1 {
			t.Errorf("%s: progress %v", tc.mode, res.Pull.Progress)
		}
	}
}

func TestLocalOnly(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:] {
		case "A1":
			w.Write([]byte(`{"symmetrixId":"A1","local":true}`))
		case "A2":
			w.Write([]byte(`{"symmetrixId":"A2","local":false}`))
		case "A3":
			w.Write([]byte(`{"symmetrixId":"A3"}`))
		default:
			http.Error(w, "x", 404)
		}
	}))
	defer srv.Close()
	c, _ := New(testSource(srv.URL), nil)
	col := NewCollector(c)
	for range 2 {
		got := col.localOnly(context.Background(), "101", []string{"A1", "A2", "A3", "A4"})
		if strings.Join(got, ",") != "A1,A3,A4" {
			t.Errorf("got %v", got)
		}
	}
	// 4 the first time (A4 fails on sloprovisioning and on system/symmetrix),
	// A4 (failed) both ways once more; the others come from the cache.
	if n := calls.Load(); n != 7 {
		t.Errorf("%d calls, want 7 (answers are cached)", n)
	}
}
