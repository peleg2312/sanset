package kupapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// A vCenter whose export file stopped changing while another's did is
// reported every cycle as sanset_kuparashit_vcenter_stale 1 (the API turns it
// into a "check first" on removal answers); the other vCenter reports 0. It
// comes back to 0 when the file changes again.
func TestStaleVCenterSeries(t *testing.T) {
	bodies := map[string]string{
		"esx": `{"vc-1":{"esx-1":{"cluster":"c1"}},"vc-2":{"esx-2":{"cluster":"c2"}}}`,
		"vm":  `{"vc-1":{"vm-1":{"hostname":"esx-1"}},"vc-2":{"vm-2":{"hostname":"esx-2"}}}`,
		"ds":  `{"vc-1":{"ds-1":{"naa":"naa.1"}},"vc-2":{"ds-2":{"naa":"naa.2"}}}`,
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, bodies[strings.TrimPrefix(r.URL.Path, "/")])
	}))
	defer srv.Close()
	cl, err := New(source(t, srv.URL, "good"), srv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "kup")
	col := NewCollector(cl, dir)
	stale := func(r Result) map[string]float64 {
		out := map[string]float64{}
		for _, s := range r.State {
			if s.Name != "sanset_kuparashit_vcenter_stale" {
				continue
			}
			for _, l := range s.Labels {
				if l.Name == "vc" {
					out[l.Value] = s.Value
				}
			}
		}
		return out
	}
	now := time.Now()
	r, err := col.Cycle(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	if got := stale(r); len(got) != 2 || got["vc-1"] != 0 || got["vc-2"] != 0 {
		t.Fatalf("fresh: %v", got)
	}
	// vc-2's file is three days old; vc-1's is current (and the data unchanged).
	old := now.Add(-3 * 24 * time.Hour)
	for _, f := range []string{kuparashit.FileName("vc-2")} {
		if err := os.Chtimes(filepath.Join(dir, f), old, old); err != nil {
			t.Fatal(err)
		}
	}
	r, err = col.Cycle(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	if got := stale(r); got["vc-2"] != 1 || got["vc-1"] != 0 {
		t.Fatalf("vc-2 stopped changing: %v (sync stale %v)", got, r.Sync.Stale)
	}
}
