package topology

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// idsExport reads one export document the way the loader does.
func idsExport(t *testing.T, doc, vc, file string) *kuparashit.Export {
	t.Helper()
	e, err := kuparashit.Parse([]byte(doc), vc)
	if err != nil {
		t.Fatal(err)
	}
	e.File = file
	return e
}

func idsCount(t *testing.T, path, q string, args ...any) int {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A PowerFlex device is eui.<32 hex> in a direct vCenter read and bare hex in
// kuparashit. With NO PowerFlex source loaded (canonPFDevices has nothing to
// learn the eui form from) the two spellings became two LUNs: the device was
// counted twice and the host "saw" both.
func TestSameDeviceTwoSpellingsNoPowerFlexSource(t *testing.T) {
	const hex = "8c40194f563e090f2902b2d500000010"
	kup := idsExport(t, `{"vc":"vc-a","esx":{"esx1":{"pwwns":["20:00:00:25:b5:00:00:01"],"luns":["`+hex+`"],"cluster":"C"}},
 "vms":{"app1":{"hostname":"esx1","datastore":"ds1","naas":["`+hex+`"]}},"ds":{"ds1":{"naa":"`+hex+`","size":10}}}`, "vc-a", "/x/vc-a.json")
	dir := idsExport(t, `{"vc":"VC-A","esx":{"esx1":{"pwwns":["20:00:00:25:b5:00:00:01"],"luns":["eui.`+hex+`"],"cluster":"C"}},
 "vms":{"app1":{"hostname":"esx1","datastore":"ds1","naas":["eui.`+hex+`"]}},"ds":{"ds1":{"naa":"eui.`+hex+`","size":10}}}`, "VC-A", "/x/"+kuparashit.DirectDir+"/VC-A.json")
	merged := kuparashit.MergeDirect([]*kuparashit.Export{kup, dir})
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, merged, Inputs{}); err != nil {
		t.Fatal(err)
	}
	if n := idsCount(t, path, "SELECT count(*) FROM luns"); n != 1 {
		t.Errorf("one device in two spellings became %d LUNs", n)
	}
}
