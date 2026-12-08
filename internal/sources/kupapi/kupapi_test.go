package kupapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/sim"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

func source(t *testing.T, url, token string) config.Source {
	tok := filepath.Join(t.TempDir(), "token")
	os.WriteFile(tok, []byte(token+"\n"), 0o600)
	c, err := config.Parse([]byte("sources:\n  - {name: kup, type: kuparashit, url: \"" + url + "\", token_file: " + tok + ", budget: {max_calls_per_second: 100}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	return c.Sources[0]
}

// TestEndToEndAgainstSim: every shape of the fake API ends as one file per
// vCenter that the Loader reads with the estate's hosts, VMs and datastores.
func TestEndToEndAgainstSim(t *testing.T) {
	e := sim.New(sim.Small, 1)
	wantVMs := map[string]int{}
	for _, v := range e.VMs {
		wantVMs[v.VC]++
	}
	wantHosts := map[string]int{}
	for _, h := range e.Hosts {
		wantHosts[h.VC]++
	}
	for _, shape := range sim.KupShapes {
		t.Run("shape "+shape, func(t *testing.T) {
			h, err := e.KuparashitAPI(shape, "good")
			if err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewTLSServer(h)
			defer srv.Close()
			cl, err := New(source(t, srv.URL, "good"), srv.Client().Transport)
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(t.TempDir(), "kup")
			col := NewCollector(cl, dir)
			r, err := col.Cycle(context.Background(), time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if !r.Changed || !r.Pull.OK || r.Pull.Progress != 1 || r.Pull.Calls != 3 || r.Pull.Bytes == 0 || len(r.State) == 0 {
				t.Errorf("pull %+v changed %v states %d", r.Pull, r.Changed, len(r.State))
			}
			ex, err := (&kuparashit.Loader{}).Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(ex) != len(wantHosts) {
				t.Fatalf("%d vCenter files, want %d", len(ex), len(wantHosts))
			}
			for _, x := range ex {
				if len(x.ESX) != wantHosts[x.VC] {
					t.Errorf("%s: hosts %d, want %d", x.VC, len(x.ESX), wantHosts[x.VC])
				}
				// Shape c is keyed by name alone: a VM name in two vCenters is one item.
				if shape != "c" && len(x.VMs) != wantVMs[x.VC] {
					t.Errorf("%s: VMs %d, want %d", x.VC, len(x.VMs), wantVMs[x.VC])
				}
				if len(x.DS) == 0 {
					t.Errorf("%s: no datastores", x.VC)
				}
			}
			// The same answer again changes nothing.
			if r, err := col.Cycle(context.Background(), time.Now()); err != nil || r.Changed {
				t.Errorf("second cycle: changed %v err %v", r.Changed, err)
			}
		})
	}
}

func TestWrongTokenWritesNothing(t *testing.T) {
	h, _ := sim.New(sim.Small, 1).KuparashitAPI("a", "good")
	srv := httptest.NewTLSServer(h)
	defer srv.Close()
	cl, _ := New(source(t, srv.URL, "bad"), srv.Client().Transport)
	dir := filepath.Join(t.TempDir(), "kup")
	r, err := NewCollector(cl, dir).Cycle(context.Background(), time.Now())
	var se *httpx.StatusError
	if !errors.As(err, &se) || se.Code != http.StatusUnauthorized {
		t.Fatalf("err %v, want 401", err)
	}
	if r.Pull.OK || r.Changed {
		t.Errorf("pull %+v", r.Pull)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "*.json")); len(m) != 0 {
		t.Errorf("files written: %v", m)
	}
}

func TestHeaderAndPrefix(t *testing.T) {
	var got string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path + " " + r.Header.Get("X-Auth-Token") + "|" + r.Header.Get("Authorization")
		w.Write([]byte(`[{"vc":"v","name":"x"}]`))
	}))
	defer srv.Close()
	src := source(t, srv.URL, "tok")
	src.Kup.TokenHeader, src.Kup.ESXPath = "X-Auth-Token", "/api/v2/esx"
	cl, _ := New(src, srv.Client().Transport)
	if _, err := cl.Fetch(context.Background(), kuparashit.KindESX); err != nil {
		t.Fatal(err)
	}
	if got != "/api/v2/esx tok|" {
		t.Errorf("got %q", got)
	}
}

func TestProbeReportsShapesAndFields(t *testing.T) {
	h, _ := sim.New(sim.Small, 1).KuparashitAPI("b", "good")
	srv := httptest.NewTLSServer(h)
	defer srv.Close()
	cl, _ := New(source(t, srv.URL, "good"), srv.Client().Transport)
	r := cl.Probe(context.Background(), time.Now())
	if r.Err != "" {
		t.Fatal(r.Err)
	}
	if !strings.HasPrefix(r.Notes["esx shape"], "rows in {data") || r.Notes["vcenters"] == "0" {
		t.Errorf("notes %v", r.Notes)
	}
	for _, f := range r.Fields {
		if f.Status != "found" {
			t.Errorf("field %s: %s", f.Field, f.Status)
		}
	}
	if len(r.Fields) != 10 {
		t.Errorf("%d fields", len(r.Fields))
	}
}
