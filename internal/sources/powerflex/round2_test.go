package powerflex

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// staleGateway forgets the session after `after` authenticated calls, until
// the next login, and then answers as PowerFlex Manager's ingress does:
// code (403, 401) or, with code 0, the HTML login page with 200.
type staleGateway struct {
	*fakeGateway
	after int32
	code  int
	used  atomic.Int32
	stale atomic.Int32 // answers given with a forgotten session
}

func (g *staleGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/rest/auth/login" || r.URL.Path == "/api/login" {
		g.used.Store(0)
		g.fakeGateway.ServeHTTP(w, r)
		return
	}
	if g.used.Add(1) > g.after {
		g.stale.Add(1)
		if g.code != 0 {
			http.Error(w, "Forbidden", g.code)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("<!DOCTYPE html><html><body>PowerFlex Manager sign in</body></html>"))
		return
	}
	g.fakeGateway.ServeHTTP(w, r)
}

// An expired PowerFlex Manager session answered with 403 or the HTML login
// page (not 401) logs in again instead of failing every cycle until a restart.
func TestTokenExpiryNot401(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
		v3   bool
	}{{"403", http.StatusForbidden, false}, {"html", 0, false}, {"401", http.StatusUnauthorized, false}, {"3.x 403", http.StatusForbidden, true}} {
		t.Run(tc.name, func(t *testing.T) {
			g := &staleGateway{fakeGateway: &fakeGateway{t: t, v3: tc.v3}, after: 3, code: tc.code}
			srv := httptest.NewServer(g)
			defer srv.Close()
			c, _ := New(source(t, srv.URL), nil)
			col := NewCollector(c, "")
			now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
			for i := range 3 {
				r, err := col.Cycle(context.Background(), now.Add(time.Duration(i)*5*time.Minute))
				if err != nil || !r.Pull.OK {
					t.Fatalf("cycle %d: %v", i, err)
				}
			}
			if g.stale.Load() == 0 {
				t.Fatal("the session never expired: test does not test")
			}
		})
	}
}

// A 3.x gateway that answers the unknown 4.x login path with its HTML page
// (200) is still logged in through /api/login.
func TestLogin4HTMLFallsBackTo3(t *testing.T) {
	g := &fakeGateway{t: t, v3: true}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rest/auth/login" {
			w.Write([]byte("<html><body>Gateway</body></html>"))
			return
		}
		g.ServeHTTP(w, r)
	})
	srv := httptest.NewServer(h)
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	if err := c.Login(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c.mode != "basic" {
		t.Errorf("mode %q, want basic (3.x)", c.mode)
	}
}

// A volume list re-read after a delete (gone.go) keeps the last known size of
// a volume whose size the gateway now sends as "N/A", as the hourly read does.
func TestDeletedVolumeKeepsUnreadSizes(t *testing.T) {
	g := &fakeGateway{t: t}
	srv := httptest.NewServer(g)
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	col := NewCollector(c, t.TempDir())
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	if _, err := col.Cycle(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	const odd = "4a1b3c2d00000005"
	g.deleted, g.goneCode = map[string]bool{"4a1b3c2d00000006": true}, 500
	g.mutVol = func(vols []map[string]any) {
		for _, v := range vols {
			if v["id"] == odd {
				v["sizeInKb"] = "N/A"
			}
		}
	}
	r, err := col.Cycle(context.Background(), now.Add(5*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if r.Inventory == nil {
		t.Fatal("no changed inventory after the delete")
	}
	for _, v := range r.Inventory.Volumes {
		if v.ID == odd && v.SizeInKb != 1073741824 {
			t.Errorf("size of %s after the re-read: %d KB, want the last known 1073741824", odd, v.SizeInKb)
		}
	}
}

// A volume with no name (null, blanks) is named by its id, so unnamed volumes
// of one system do not share one "system/" key and label.
func TestUnnamedVolumes(t *testing.T) {
	g := &fakeGateway{t: t}
	g.mutVol = func(vols []map[string]any) {
		vols[0]["name"] = nil
		vols[1]["name"] = "  "
	}
	srv := httptest.NewServer(g)
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	vols, _, err := c.readVolumes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vols[:2] {
		if v.Name != v.ID {
			t.Errorf("volume %s: name %q, want its id", v.ID, v.Name)
		}
	}
	if vols[2].Name != "orphan" {
		t.Errorf("named volume: %q", vols[2].Name)
	}
}
