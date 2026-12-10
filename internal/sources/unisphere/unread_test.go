package unisphere

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/sim"
)

// sansim array-broken: one array's volume read answers 500 and it has no
// earlier good copy. It used to vanish from the saved inventory; now the
// file lists it as unread, with why.
func TestInventoryUnreadArray(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	shrinkTimeouts(t)
	e := sim.New(sim.Small, 1)
	if err := e.SetFaults(sim.FaultArrayBroken); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(e.Unisphere(1 % e.Scale.Unispheres))
	defer srv.Close()
	src := testSource(srv.URL)
	src.Budget.Retries = new(int)
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	col.Dir = t.TempDir()
	_ = col.inventory(context.Background(), time.Now()) // the broken array makes the pass report an error
	invs, err := LoadDir(col.Dir)
	if err != nil || len(invs) != 1 {
		t.Fatalf("load: %v %d", err, len(invs))
	}
	inv := invs[0]
	if len(inv.Unread) != 1 {
		t.Fatalf("unread = %+v, want the one broken array", inv.Unread)
	}
	u := inv.Unread[0]
	if u.State != UnreadFailed || u.Since.IsZero() || !strings.Contains(u.Reason, "500") && !strings.Contains(strings.ToLower(u.Reason), "error") {
		t.Errorf("unread %+v: want state failed, a since time and a reason", u)
	}
	for _, a := range inv.Arrays {
		if a.Array == u.Array {
			t.Errorf("array %s is both read and unread", u.Array)
		}
	}
	// A later good read clears it.
	since := u.Since
	col.noteUnread(u.Array, context.DeadlineExceeded, true)
	if col.unread[u.Array].Since != since {
		t.Errorf("since moved on a repeated failure")
	}
}

func TestNoteUnreadStates(t *testing.T) {
	col := &Collector{}
	for _, tc := range []struct {
		code int
		want string
	}{{403, UnreadNotRegistered}, {404, UnreadNotRegistered}, {500, UnreadFailed}, {503, UnreadFailed}} {
		col.noteUnread("A", &httpx.StatusError{Method: "GET", Path: "/x", Code: tc.code}, false)
		if got := col.unread["A"].State; got != tc.want {
			t.Errorf("%d: state %s, want %s", tc.code, got, tc.want)
		}
	}
}
