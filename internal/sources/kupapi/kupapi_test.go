package kupapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/sim"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

func init() { TokenRetryWait = time.Millisecond } // a refused token is tried again at once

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
	wantMulti := map[string]bool{} // roadmap #19: vc01 lists data disks' datastores
	for _, v := range e.VMs {
		wantVMs[v.VC]++
		wantMulti[v.VC] = wantMulti[v.VC] || len(v.DataDS) > 0
	}
	if !wantMulti["vc01"] {
		t.Fatal("sim: no vc01 VM with a second datastore")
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
				if shape != "c" && x.MultiDatastore() != wantMulti[x.VC] {
					t.Errorf("%s: several datastores per VM %v, want %v", x.VC, x.MultiDatastore(), wantMulti[x.VC])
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

// TestPagedDownload: next links are followed (relative, absolute on the same
// host, under a base path); links elsewhere, loops and short totals fail.
func TestPagedDownload(t *testing.T) {
	var srvURL string
	pages := map[string]string{
		"/api/vm":        `{"data":[{"vc":"v","name":"a"}],"next":"vm?page=2","total":3}`,
		"/api/vm?page=2": `{"data":[{"vc":"v","name":"b"}],"next":"{{srv}}/api/vm?page=3","total":3}`,
		"/api/vm?page=3": `{"data":[{"vc":"w","name":"שרת 1"}],"next":null,"total":3}`,
		"/api/esx":       `{"data":[{"vc":"v","name":"a"}],"next":"https://elsewhere.example/esx?page=2"}`,
		"/api/ds":        `{"data":[{"vc":"v","name":"a"}],"next":"/api/ds"}`,
		"/api/short":     `{"data":[{"vc":"v","name":"a"}],"total":2}`,
		"/api/out":       `{"data":[{"vc":"v","name":"a"}],"next":"/other/ds?page=2"}`,
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := pages[r.URL.RequestURI()]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(strings.ReplaceAll(b, "{{srv}}", srvURL)))
	}))
	defer srv.Close()
	srvURL = srv.URL
	src := source(t, srv.URL+"/api", "tok")
	src.Kup.VMsPath, src.Kup.ESXPath, src.Kup.DSPath = "/vm", "/esx", "/ds"
	cl, _ := New(src, srv.Client().Transport)
	d, err := cl.Fetch(context.Background(), kuparashit.KindVM)
	if err != nil {
		t.Fatal(err)
	}
	if d.Count() != 3 || len(d.Items["w"]) != 1 {
		t.Errorf("count %d items %v", d.Count(), d.Items)
	}
	for kind, want := range map[string]string{kuparashit.KindESX: "leaves", kuparashit.KindDS: "does not end"} {
		if _, err := cl.Fetch(context.Background(), kind); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err %v, want %q", kind, err, want)
		}
	}
	src.Kup.DSPath = "/short"
	cl, _ = New(src, srv.Client().Transport)
	if _, err := cl.Fetch(context.Background(), kuparashit.KindDS); err == nil || !strings.Contains(err.Error(), "1 of the 2") {
		t.Errorf("short: %v", err)
	}
	src.Kup.DSPath = "/out"
	cl, _ = New(src, srv.Client().Transport)
	if _, err := cl.Fetch(context.Background(), kuparashit.KindDS); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Errorf("out: %v", err)
	}
}

// TestTokenRotatedMidDownload: the token expires between two pages; the
// new one is in the token file by the time the page is asked again. The
// first page also starts with a UTF-8 BOM.
func TestTokenRotatedMidDownload(t *testing.T) {
	var mu sync.Mutex
	cur, refused := "old", 0
	var tokFile string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+cur {
			refused++
			os.WriteFile(tokFile, []byte(cur+"\n"), 0o600) // the operator's rotation lands
			http.Error(w, "token expired", http.StatusUnauthorized)
			return
		}
		if r.URL.Query().Get("page") == "" {
			cur = "new" // the old token expires after the first page
			w.Write([]byte("\xEF\xBB\xBF" + `{"data":[{"vc":"v","name":"a"}],"next":"?page=2"}`))
			return
		}
		w.Write([]byte(`{"data":[{"vc":"v","name":"b"}]}`))
	}))
	defer srv.Close()
	src := source(t, srv.URL, "old")
	tokFile = src.TokenFile
	cl, _ := New(src, srv.Client().Transport)
	d, err := cl.Fetch(context.Background(), kuparashit.KindVM)
	if err != nil {
		t.Fatal(err)
	}
	if d.Count() != 2 || refused != 1 {
		t.Errorf("count %d refused %d", d.Count(), refused)
	}
}
