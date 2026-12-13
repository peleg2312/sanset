package api

import (
	"net"
	"strings"
	"testing"
)

// The VM and LUN lists open slowest first. With the metrics database not answering they used to fail
// as a whole (HTTP 502, an empty page); now they list in name (NAA) order and say why. A latency floor
// (minlat) cannot be served without the numbers: still an error.
func TestListsOpenWhenMetricsDown(t *testing.T) {
	snaps := &Snapshots{}
	if err := snaps.LoadFile(fixtureDB(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	down := "http://" + ln.Addr().String()
	ln.Close()
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: down}}).Handler()
	plain := (&Server{Snaps: snaps}).Handler()
	type resp struct {
		Rows  []map[string]any
		Total int
		Note  string
	}
	for _, tc := range []struct{ path, plain, key, order string }{
		{"/api/vms?sort=-lat&limit=50", "/api/vms?sort=name&limit=50", "Name", "name order"},
		{"/api/vms?sort=-iops&limit=50&q=a", "/api/vms?sort=name&limit=50&q=a", "Name", "name order"},
		{"/api/luns?sort=-lat&limit=50", "/api/luns?sort=naa&limit=50", "NAA", "NAA order"},
	} {
		var got, want resp
		if code := get(t, h, tc.path, &got); code != 200 {
			t.Fatalf("%s: HTTP %d, want 200 with the list in plain order", tc.path, code)
		}
		get(t, plain, tc.plain, &want)
		if got.Total != want.Total || len(got.Rows) != len(want.Rows) || len(got.Rows) == 0 {
			t.Fatalf("%s: %d rows of %d, want %d of %d", tc.path, len(got.Rows), got.Total, len(want.Rows), want.Total)
		}
		for i := range got.Rows {
			if got.Rows[i][tc.key] != want.Rows[i][tc.key] {
				t.Fatalf("%s: row %d is %v, want %v", tc.path, i, got.Rows[i][tc.key], want.Rows[i][tc.key])
			}
		}
		if !strings.Contains(got.Note, "not answering") || !strings.Contains(got.Note, tc.order) || strings.Contains(got.Note, "dial tcp") {
			t.Errorf("%s: note %q", tc.path, got.Note)
		}
	}
	if code := get(t, h, "/api/vms?sort=name&minlat=5", nil); code != 502 {
		t.Errorf("minlat with metrics down: HTTP %d, want 502", code)
	}
}
