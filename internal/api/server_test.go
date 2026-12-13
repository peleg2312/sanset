package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/topology"
)

func fixtureDB(t *testing.T) string {
	t.Helper()
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), p, ex, topology.Inputs{}); err != nil {
		t.Fatal(err)
	}
	return p
}

func get(t *testing.T, h http.Handler, path string, out any) int {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	if out != nil && rec.Code == 200 {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("%s: %v: %s", path, err, rec.Body.String())
		}
	}
	return rec.Code
}

func TestEndpoints(t *testing.T) {
	snaps := &Snapshots{}
	srv := &Server{Snaps: snaps, UI: fstest.MapFS{"index.html": {Data: []byte("<html>ui</html>")}, "assets/app.js": {Data: []byte("x")}}}
	h := srv.Handler()

	if code := get(t, h, "/api/vms", nil); code != 503 {
		t.Fatalf("before load: %d, want 503", code)
	}
	if err := snaps.LoadFile(fixtureDB(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)

	var vms struct {
		Rows  []topology.VMRow
		Total int
	}
	if get(t, h, "/api/vms?sort=-name&limit=2", &vms); vms.Total != 5 || len(vms.Rows) != 2 || vms.Rows[0].Name != "mixed" {
		t.Errorf("vms %+v", vms)
	}
	if get(t, h, "/api/vms?problems=1", &vms); vms.Total != 2 {
		t.Errorf("problems %+v", vms)
	}
	var vm topology.VMDetail
	if code := get(t, h, "/api/vms/vc-a/db01", &vm); code != 200 || vm.Host != "esx-a1" || len(vm.Paths) != 4 {
		t.Errorf("vm %d %+v", code, vm)
	}
	if code := get(t, h, "/api/vms/vc-a/nope", nil); code != 404 {
		t.Errorf("missing vm: %d", code)
	}
	var lun topology.LUNDetail
	if get(t, h, "/api/luns/naa.600009700001200000015330303030ff", &lun); lun.Delete.Verdict != "check_first" { // seen by a host, but no array SANset reads vouches for who else sees it
		t.Errorf("lun %+v", lun)
	}
	var luns struct{ Total int }
	if get(t, h, "/api/luns?kind=conflict", &luns); luns.Total != 1 {
		t.Errorf("luns %+v", luns)
	}
	var hosts struct{ Total int }
	if get(t, h, "/api/hosts?vc=vc-a", &hosts); hosts.Total != 2 {
		t.Errorf("hosts %+v", hosts)
	}
	var search struct {
		Hits []topology.Hit
		More bool
	}
	// The host, plus the VM that runs on it (search covers related names too).
	if get(t, h, "/api/search?q=esx-b", &search); len(search.Hits) != 2 || search.More {
		t.Errorf("search %+v", search)
	}
	// One of two: the answer says there are more.
	if get(t, h, "/api/search?q=esx-b&limit=1", &search); len(search.Hits) != 1 || !search.More {
		t.Errorf("search limit=1 %+v", search)
	}
	var sum struct{ Summary topology.Summary }
	if get(t, h, "/api/summary", &sum); sum.Summary.VMs != 5 {
		t.Errorf("summary %+v", sum)
	}
	var im struct{ LoseAccessCount int }
	if code := get(t, h, "/api/impact?kind=host&value=vc-a/esx-a1", &im); code != 200 || im.LoseAccessCount == 0 {
		t.Errorf("impact %d %+v", code, im)
	}
	if code := get(t, h, "/api/impact?kind=rack&value=x", nil); code != 400 {
		t.Errorf("bad impact kind: %d", code)
	}
	// kind=portchannel is kind=port (a port-channel is a port of its switch): not refused as a kind
	if code := get(t, h, "/api/impact?kind=portchannel&value=nosw/port-channel9", nil); code == 400 {
		t.Errorf("impact kind=portchannel refused: %d", code)
	}
	if code := get(t, h, "/api/fabric/nope", nil); code != 404 {
		t.Errorf("missing switch: %d", code)
	}
	var rc reclaimResp
	if code := get(t, h, "/api/reclaim?kind=lun&limit=1", &rc); code != 200 || rc.Total < 1 || len(rc.Rows) != 1 || rc.Rows[0].Kind != "lun" {
		t.Errorf("reclaim: %d %+v", code, rc)
	}
	if code := get(t, h, "/api/capacity", nil); code != 503 {
		t.Errorf("capacity without metrics store: %d", code)
	}
	if code := get(t, h, "/api/vms/vc-a/db01/latency", nil); code != 503 {
		t.Errorf("latency without metrics store: %d", code)
	}

	// UI: real file, then client-side route falls back to index.html.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/vms/vc-a/db01", nil))
	if !strings.Contains(rec.Body.String(), "ui") {
		t.Errorf("spa fallback: %d %q", rec.Code, rec.Body.String())
	}
}

func TestLatency(t *testing.T) {
	var mu sync.Mutex // the five series are queried side by side
	queries := map[string]bool{}
	nocache := 0
	fresh := false
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries[r.FormValue("query")] = true
		if r.FormValue("nocache") == "1" {
			nocache++
		}
		if e, _ := strconv.ParseInt(r.FormValue("end"), 10, 64); e > time.Now().Unix() {
			t.Errorf("end %d is in the future", e)
		}
		isFresh := fresh
		mu.Unlock()
		vals := `[1765087500,"2.5"],[1765087800,"3"]`
		if isFresh { // every step of the range, the newest 10 min late
			st, _ := strconv.ParseInt(r.FormValue("start"), 10, 64)
			e, _ := strconv.ParseInt(r.FormValue("end"), 10, 64)
			var b strings.Builder
			for ts := st; ts <= e-600; ts += 300 {
				fmt.Fprintf(&b, `[%d,"3"],`, ts)
			}
			vals = strings.TrimSuffix(b.String(), ",")
		}
		fmt.Fprintf(w, `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"vm":"db\"01"},"values":[%s]}]}}`, vals)
	}))
	defer vm.Close()
	snaps := &Snapshots{}
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()
	var out struct {
		Series map[string][]Series
	}
	if code := get(t, h, `/api/vms/vc-a/db%2201/latency?range=1h`, &out); code != 200 {
		t.Fatalf("code %d", code)
	}
	s := out.Series["sanset_vm_write_latency_ms"]
	if len(s) != 1 || len(s[0].Points) != 2 || s[0].Points[1][1] != 3 {
		t.Errorf("series %+v", out)
	}
	// vCenter + name: no snapshot here, so no name-only fallback (vc="").
	// Every sample of the step counts (avg over exactly the step).
	if !queries[`max(avg_over_time(sanset_vm_write_latency_ms{vc="vc-a",vm="db\"01"}[5m0s]))`] {
		t.Errorf("query not escaped: %v", queries)
	}
	// The answer ends a year ago: short, asked again past the cache.
	if nocache == 0 {
		t.Error("a short answer was not asked again with nocache=1")
	}
	mu.Lock()
	fresh, nocache = true, 0
	mu.Unlock()
	if code := get(t, h, `/api/vms/vc-a/db%2201/latency?range=1h`, &out); code != 200 {
		t.Fatalf("code %d", code)
	}
	if nocache != 0 {
		t.Errorf("a fresh answer was asked again past the cache (%d queries)", nocache)
	}
}

func TestFollowVerifiesChecksum(t *testing.T) {
	db := fixtureDB(t)
	data, _ := os.ReadFile(db)
	sum, _ := fileSum(db)
	bad := false
	coll := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"`+sum+`"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if bad {
			w.Header().Set("X-Sanset-SHA256", strings.Repeat("0", 64))
		} else {
			w.Header().Set("X-Sanset-SHA256", sum)
		}
		w.Write(data)
	}))
	defer coll.Close()

	s := &Snapshots{Dir: t.TempDir(), MaxHold: time.Millisecond}
	bad = true
	if err := s.fetch(context.Background(), coll.URL, coll.Client()); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("corrupt download accepted: %v", err)
	}
	if _, err := s.Get(); err == nil {
		t.Fatal("snapshot loaded from a bad download")
	}
	bad = false
	if err := s.fetch(context.Background(), coll.URL, coll.Client()); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Info(); got != sum {
		t.Fatalf("loaded %s", got)
	}
	if err := s.fetch(context.Background(), coll.URL, coll.Client()); err != nil { // 304 path
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(s.Dir, "*"))
	if len(files) != 1 {
		t.Errorf("leftover files: %v", files)
	}
}

// A restarted replica serves the newest snapshot it left behind and deletes
// the rest. A file whose content no longer matches the checksum in its name
// (cut short or damaged on disk) is never served, not even until the
// collector answers.
func TestSnapshotResume(t *testing.T) {
	data, _ := os.ReadFile(fixtureDB(t))
	sum := sha256.Sum256(data)
	name := "topology-" + hex.EncodeToString(sum[:8]) + ".db"
	damaged := append(append([]byte{}, data[:len(data)-10]...), make([]byte, 10)...)
	for _, tc := range []struct {
		name   string
		newest []byte // content of the newest leftover, named by the good checksum
		served bool
	}{
		{"good", data, true},
		{"cut short", data[:len(data)/2], false},
		{"damaged", damaged, false},
		{"empty", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			newest := filepath.Join(dir, name)
			stale := filepath.Join(dir, "topology-aaaa.db")
			os.WriteFile(stale, []byte("not a db"), 0o600)
			os.WriteFile(filepath.Join(dir, "topology-x.part"), []byte("half"), 0o600)
			os.WriteFile(newest, tc.newest, 0o600)
			old := time.Now().Add(-time.Hour)
			os.Chtimes(stale, old, old)
			s := &Snapshots{Dir: dir, MaxHold: time.Millisecond}
			s.resume()
			files, _ := filepath.Glob(filepath.Join(dir, "*"))
			_, err := s.Get()
			if served := err == nil; served != tc.served {
				t.Fatalf("served %v, want %v", served, tc.served)
			}
			if tc.served && (len(files) != 1 || files[0] != newest) || !tc.served && len(files) != 0 {
				t.Errorf("files after resume: %v", files)
			}
		})
	}
}
