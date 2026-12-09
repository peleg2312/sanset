package powerflex

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
)

func TestIsGone(t *testing.T) {
	for _, c := range []struct {
		code int
		body string
		want bool
	}{
		{500, `{"message":"Could not find the volume","httpStatusCode":500,"errorCode":79}`, true},
		{400, `{"message":"Volume 4a1b3c2d00000006 not found"}`, true},
		{404, `{"message":"The object does not exist"}`, true},
		{400, `{"message":"Invalid volume ID"}`, true},
		{404, `404 page not found`, false}, // a gateway without the bulk path: per-type fallback
		{400, `{"message":"Invalid property name userDataReadBwc"}`, false},
		{500, `{"message":"Internal error"}`, false},
		{401, `{"message":"Could not find the session"}`, false},
	} {
		err := error(&httpx.StatusError{Code: c.code, Body: c.body})
		if got := IsGone(err); got != c.want {
			t.Errorf("%d %s: gone=%v, want %v", c.code, c.body, got, c.want)
		}
		if got := IsGone(errors.Join(errors.New("x"), err)); got != c.want {
			t.Errorf("wrapped %d %s: gone=%v, want %v", c.code, c.body, got, c.want)
		}
	}
}

// A volume deleted after the hourly inventory must neither fail the cycle
// nor cost the other volumes their numbers, whether the gateway refuses the
// whole call (500/400 "Could not find the volume") or leaves the volume out.
func TestDeletedVolume(t *testing.T) {
	const gone = "4a1b3c2d00000006"
	for _, code := range []int{0, 500, 400} {
		g := &fakeGateway{t: t}
		srv := httptest.NewServer(g)
		c, _ := New(source(t, srv.URL), nil)
		dir := t.TempDir()
		col := NewCollector(c, dir)
		now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
		if _, err := col.Cycle(context.Background(), now); err != nil {
			t.Fatalf("code %d: first cycle: %v", code, err)
		}
		g.deleted, g.goneCode = map[string]bool{gone: true}, code
		calls0, lists0 := g.calls.Load(), g.listGets.Load()
		r, err := col.Cycle(context.Background(), now.Add(5*time.Minute))
		if err != nil {
			t.Fatalf("code %d: cycle after the delete failed: %v", code, err)
		}
		if !r.Pull.OK || r.Pull.Progress != 1 {
			t.Errorf("code %d: pull ok=%v progress=%v, want ok and 1", code, r.Pull.OK, r.Pull.Progress)
		}
		if r.Inventory == nil || len(r.Inventory.Volumes) != 3 {
			t.Fatalf("code %d: want a changed inventory of 3 volumes, got %+v", code, r.Inventory)
		}
		for _, v := range r.Inventory.Volumes {
			if v.ID == gone {
				t.Errorf("code %d: deleted volume still in the inventory", code)
			}
		}
		if got := missingObjects(t, r.State); got != 0 {
			t.Errorf("code %d: missing %v, want 0", code, got)
		}
		vols, pools := map[string]bool{}, 0
		for _, s := range r.Samples {
			for _, l := range s.Labels {
				if l.Name == "volume_id" {
					vols[l.Value] = true
				}
			}
			if s.Name == "sanset_powerflex_pool_capacity_bytes" {
				pools++
			}
		}
		if len(vols) == 0 || vols[gone] || pools != 1 {
			t.Errorf("code %d: samples for volumes %v (deleted one must be absent), pool capacity %d (want 1)", code, vols, pools)
		}
		// Light on the gateway: one list GET, a refused 500 is not retried.
		if n := g.listGets.Load() - lists0; n != 1 {
			t.Errorf("code %d: %d volume list reads, want 1", code, n)
		}
		if n := g.calls.Load() - calls0; n > 5 {
			t.Errorf("code %d: %d calls in the cycle, want at most 5", code, n)
		}
		if c.perType {
			t.Errorf("code %d: a deleted volume switched the client to per-type queries", code)
		}
		if l := loadFile(dir + "/powerflex-pflex-dc1.json"); l == nil || len(l.Volumes) != 3 {
			t.Errorf("code %d: saved inventory not updated", code)
		}
		// Next cycle: nothing gone any more, no extra list read.
		lists0 = g.listGets.Load()
		if _, err := col.Cycle(context.Background(), now.Add(10*time.Minute)); err != nil {
			t.Errorf("code %d: next cycle: %v", code, err)
		}
		if n := g.listGets.Load() - lists0; n != 0 {
			t.Errorf("code %d: %d list reads in a clean cycle", code, n)
		}
		srv.Close()
	}
}

// A volume that exists and reports nothing re-reads the list at most once per RecheckEvery.
func TestSilentVolumeRecheckSpaced(t *testing.T) {
	g := &fakeGateway{t: t, silent: map[string]bool{"4a1b3c2d00000008": true}}
	srv := httptest.NewServer(g)
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	col := NewCollector(c, "")
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	col.Cycle(context.Background(), now)
	l0 := g.listGets.Load()
	for i := 1; i <= 6; i++ { // 30 minutes
		col.Cycle(context.Background(), now.Add(time.Duration(i)*5*time.Minute))
	}
	if n := g.listGets.Load() - l0; n != 2 {
		t.Errorf("%d list re-reads in 30 minutes, want 2", n)
	}
}

// A volume deleted between the list and the space query of the hourly
// inventory: the space is read again for the rest.
func TestDeletedDuringInventory(t *testing.T) {
	g := &fakeGateway{t: t, goneCode: 500}
	srv := httptest.NewServer(g)
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	// The list says 4 volumes; by the space query one is gone.
	g.deleteOnList = []string{"4a1b3c2d00000005", "77a1000000000005"} // the volume and its VTree
	l0 := g.listGets.Load()
	inv, err := c.ReadInventory(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// The rest of the fixture shares one VTree (no own space): the check is
	// that the list was read again and the gone volume left out.
	if len(inv.Volumes) != 3 || g.listGets.Load()-l0 != 2 {
		t.Errorf("volumes %d, list reads %d (want 3, 2)", len(inv.Volumes), g.listGets.Load()-l0)
	}
}
