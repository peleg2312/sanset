package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
	"github.com/peleg2312/sanset/internal/topology"
)

// An array a source lists but SANset could not read is a row on /api/arrays
// (state, reason, since; sizes and counts null), its page answers 200 with
// what ESXi sees, and its LUNs say "not read" on the list and the LUN page.
func TestArraysUnread(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	const bad = "000120000001"
	pm := &unisphere.Inventory{Source: "u4p-1", Unread: []unisphere.UnreadArray{
		{Array: bad, State: unisphere.UnreadNotRegistered, Reason: "no role on it", Since: time.Now()}}}
	p := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), p, ex, topology.Inputs{PowerMax: []*unisphere.Inventory{pm}}); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(p); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	vm := httptest.NewServer(fakeVM{})
	defer vm.Close()
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()

	var list arraysResp
	if code := get(t, h, "/api/arrays?platform=powermax", &list); code != 200 || len(list.Arrays) != 1 {
		t.Fatalf("list %d %+v", code, list)
	}
	a := list.Arrays[0]
	if a.Name != bad || a.Label != "PowerMax "+bad || a.NotRead == nil || a.NotRead.State != "not_registered" || a.NotRead.Reason != "no role on it" || a.NotRead.Since == "" || a.NotRead.Source != "u4p-1" {
		t.Fatalf("row %+v", a)
	}
	var raw struct{ Arrays []map[string]any }
	if code := get(t, h, "/api/arrays", &raw); code != 200 {
		t.Fatal(code)
	}
	for _, f := range []string{"Volumes", "Bytes", "Used", "Total", "Hosts", "LUNs"} {
		if v, ok := raw.Arrays[0][f]; !ok || v != nil {
			t.Errorf("%s of a not-read array must be null, got %v", f, v)
		}
	}
	var q arraysResp
	if get(t, h, "/api/arrays?q=no+role", &q); len(q.Arrays) != 1 {
		t.Errorf("search by reason: %+v", q.Arrays)
	}

	var pg struct {
		NotRead         *topology.ArrayUnread
		UnreadLUNs      []topology.UnreadLUN
		UnreadLUNsTotal int
		HostsTotal      int
		Volumes         *int
	}
	if code := get(t, h, "/api/arrays/"+bad, &pg); code != 200 {
		t.Fatalf("page %d", code)
	}
	if pg.NotRead == nil || pg.NotRead.Array != bad || pg.UnreadLUNsTotal == 0 || len(pg.UnreadLUNs) == 0 || pg.HostsTotal == 0 || pg.Volumes != nil {
		t.Errorf("page %+v", pg)
	}

	var luns struct{ Rows []topology.LUNRow }
	if code := get(t, h, "/api/luns?array="+bad, &luns); code != 200 || len(luns.Rows) == 0 || luns.Rows[0].NotRead == nil {
		t.Errorf("LUN list %d %+v", code, luns)
	}
}

func TestUnreadWords(t *testing.T) {
	for _, c := range []struct {
		name string
		in   []topology.ArrayUnread
		want string
	}{
		{"none", nil, ""},
		{"pending only", []topology.ArrayUnread{{Platform: "powermax", Array: "1", State: "pending"}}, ""},
		{"one", []topology.ArrayUnread{{Platform: "powermax", Array: "000120000001", State: "failed"}}, "1 array not read (PowerMax 000120000001)"},
		{"two", []topology.ArrayUnread{{Platform: "powermax", Array: "1", State: "failed"}, {Platform: "ontap", Array: "na2", State: "no_inventory"}}, "2 arrays not read (PowerMax 1, NetApp na2)"},
	} {
		if got := unreadWords(c.in); !strings.HasPrefix(got, c.want) || (c.want == "") != (got == "") {
			t.Errorf("%s: %q", c.name, got)
		}
	}
	// Arrays order: poor health, then not read, then the rest.
	rows := []ArrayRow{{}, {NotRead: &topology.ArrayUnread{}}, {Color: "poor"}}
	if arrayOrder(rows[1], rows[0]) >= 0 || arrayOrder(rows[2], rows[1]) >= 0 {
		t.Error("order: poor, not read, rest")
	}
}
