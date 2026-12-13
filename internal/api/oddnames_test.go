package api

import (
	"context"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/topology"
)

// VM and host names as vCenter gives them on site: a "/" (or vSphere's own
// "%2f" for one), "%", "#", "?", a trailing space, Hebrew. Each page opens by
// its path-escaped name (the UI's encodeURIComponent) and search does not fail.
func TestOddNamesOpen(t *testing.T) {
	names := []string{"web/01", "50% off", "a#b?c", "trail ", "שרת", "x%2fy"}
	ex := &kuparashit.Export{VC: "vc-1", ESX: map[string]kuparashit.Host{"esx/1 ": {Cluster: "c 1"}},
		VMs: map[string]kuparashit.VM{}, DS: map[string]kuparashit.Datastore{}}
	for _, n := range names {
		ex.VMs[n] = kuparashit.VM{Hostname: "esx/1 "}
	}
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, []*kuparashit.Export{ex}, topology.Inputs{}); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps}).Handler()
	for _, n := range names {
		var d struct{ Name, Host string }
		if code := get(t, h, "/api/vms/vc-1/"+url.PathEscape(n), &d); code != 200 || d.Name != n || d.Host != "esx/1 " {
			t.Errorf("VM %q: %d %+v", n, code, d)
		}
	}
	if code := get(t, h, "/api/hosts/vc-1/"+url.PathEscape("esx/1 "), nil); code != 200 {
		t.Errorf("host: %d", code)
	}
	for _, q := range []string{"%", "_", `\`, "web/", "50%", "a#b", `"`, "*", "(", "-", "OR", "שרת", "x%2f", "'", "NEAR", "^", ":"} {
		if code := get(t, h, "/api/search?q="+url.QueryEscape(q), nil); code != 200 {
			t.Errorf("search %q: %d", q, code)
		}
		if code := get(t, h, "/api/vms?q="+url.QueryEscape(q), nil); code != 200 {
			t.Errorf("vms %q: %d", q, code)
		}
	}
}
