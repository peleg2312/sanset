package kupapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sim"
)

// One vCenter missing from the vm download, or every vCenter's VM list cut
// to a tenth: the files keep the last VMs (and say so) instead of wiping
// them from the topology.
func TestKupThinDownloadsHeld(t *testing.T) {
	for _, mode := range []string{sim.FaultKupVCMissing, sim.FaultKupThin} {
		for _, shape := range sim.KupShapes {
			t.Run(mode+"/"+shape, func(t *testing.T) {
				e := sim.New(sim.Small, 1)
				dir := t.TempDir()
				base := runKup(t, e, shape, "", dir)
				if base.err != nil || base.vms == 0 {
					t.Fatalf("baseline: %v %d", base.err, base.vms)
				}
				r := runKup(t, e, shape, mode, dir)
				if r.err != nil {
					t.Fatalf("thin cycle: %v", r.err)
				}
				if r.vms != base.vms || len(r.exports) != len(base.exports) {
					t.Errorf("VMs %d of %d, vCenters %d of %d", r.vms, base.vms, len(r.exports), len(base.exports))
				}
				if len(r.held) == 0 {
					t.Errorf("nothing said held")
				}
			})
		}
	}
}

// Same data with a new ETag every time and no 304: no file is rewritten and
// the topology is not rebuilt.
func TestKupETagChurnRewritesNothing(t *testing.T) {
	e := sim.New(sim.Small, 1)
	dir := t.TempDir()
	if r := runKup(t, e, "a", sim.FaultKupETagChurn, dir); r.err != nil {
		t.Fatal(r.err)
	}
	r := runKup(t, e, "a", sim.FaultKupETagChurn, dir)
	if r.err != nil || r.changed {
		t.Fatalf("second: %v changed %v", r.err, r.changed)
	}
}

// A Last-Modified days old is the inventory's age: Lag says it, whatever
// the time the files were written.
func TestKupStaleLag(t *testing.T) {
	e := sim.New(sim.Small, 1)
	r := runKup(t, e, "a", sim.FaultKupStale, t.TempDir())
	if r.err != nil {
		t.Fatal(r.err)
	}
	if r.lag < 71*time.Hour {
		t.Errorf("lag %s, want about 72h", r.lag)
	}
	r = runKup(t, e, "a", sim.FaultKupETagChurn, t.TempDir()) // Last-Modified = now: built on request
	if r.lag > time.Minute {
		t.Errorf("churn lag %s, want ~0 (files just written)", r.lag)
	}
}

// Datastore sizes as plain GB numbers come out the same as "1.65TB".
func TestKupPlainSizes(t *testing.T) {
	e := sim.New(sim.Small, 1)
	base := runKup(t, e, "a", "", t.TempDir())
	r := runKup(t, e, "a", sim.FaultKupPlainSizes, t.TempDir())
	if r.err != nil {
		t.Fatal(r.err)
	}
	for i, x := range r.exports {
		for n, d := range x.DS {
			want := base.exports[i].DS[n].Size
			if diff := float64(d.Size-want) / float64(want); want > 0 && (diff > 0.01 || diff < -0.01) {
				t.Errorf("%s/%s: %d, want ~%d", x.VC, n, d.Size, want)
			}
		}
	}
}

// 304s are trusted for FullEvery only: then the download is asked in full.
func TestFullEvery(t *testing.T) {
	e := sim.New(sim.Small, 1)
	h, _ := e.KuparashitAPI("a", "good")
	var mu sync.Mutex
	codes := map[int]int{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRec{ResponseWriter: w, code: 200}
		h.ServeHTTP(rec, r)
		mu.Lock()
		codes[rec.code]++
		mu.Unlock()
	}))
	defer srv.Close()
	cl, _ := New(source(t, srv.URL, "good"), srv.Client().Transport)
	col := NewCollector(cl, t.TempDir())
	old := FullEvery
	defer func() { FullEvery = old }()
	FullEvery = time.Hour
	col.Cycle(context.Background(), time.Now())
	col.Cycle(context.Background(), time.Now())
	FullEvery = 0
	col.Cycle(context.Background(), time.Now())
	if codes[304] != 3 || codes[200] != 6 {
		t.Errorf("codes %v, want 3 x 304 and 6 x 200", codes)
	}
}

// A token file that is gone fails with that reason, without a call.
func TestMissingTokenFile(t *testing.T) {
	calls := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer srv.Close()
	src := source(t, srv.URL, "good")
	os.Remove(src.TokenFile)
	cl, _ := New(src, srv.Client().Transport)
	_, err := NewCollector(cl, t.TempDir()).Cycle(context.Background(), time.Now())
	if err == nil || !strings.Contains(err.Error(), "no token to sign in with") || calls != 0 {
		t.Errorf("err %v, calls %d", err, calls)
	}
}

// A refused token says so in plain words.
func TestRefusedTokenSaysWhy(t *testing.T) {
	e := sim.New(sim.Small, 1)
	h, _ := e.KuparashitAPI("a", "good")
	srv := httptest.NewTLSServer(h)
	defer srv.Close()
	cl, _ := New(source(t, srv.URL, "bad"), srv.Client().Transport)
	_, err := NewCollector(cl, t.TempDir()).Cycle(context.Background(), time.Now())
	if err == nil || !strings.Contains(err.Error(), "refused the sign-in (HTTP 401") {
		t.Errorf("err %v", err)
	}
}

// Failing since a restart: the lag is the age of the files on disk, so a
// kuparashit down for days shows its old inventory as stale.
func TestLagFromFilesWhenFailing(t *testing.T) {
	dir := t.TempDir()
	f := dir + "/vc01.json"
	os.WriteFile(f, []byte(`{"vc":"vc01","esx":{},"vms":{},"ds":{}}`), 0o644)
	old := time.Now().Add(-50 * time.Hour)
	os.Chtimes(f, old, old)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer srv.Close()
	cl, _ := New(source(t, srv.URL, "good"), srv.Client().Transport)
	r, err := NewCollector(cl, dir).Cycle(context.Background(), time.Now())
	if err == nil || r.Pull.Lag < 49*time.Hour {
		t.Errorf("err %v lag %s", err, r.Pull.Lag)
	}
}
