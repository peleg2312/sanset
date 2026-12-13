package topology

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/ucs"
)

// TestUCSTwoSourcesSameVHBA: UCS Central and the domain's own UCS Manager both
// list a vHBA. One row, counted once; the second fills the FI the first lacks.
func TestUCSTwoSourcesSameVHBA(t *testing.T) {
	const w1 = "20:00:00:25:b5:00:00:01"
	a := &ucs.Inventory{Domain: "a-central", VHBAs: []ucs.VHBA{{WWPN: w1, Name: "v1"}}}
	b := &ucs.Inventory{Domain: "b-ucsm", VHBAs: []ucs.VHBA{{WWPN: w1, FI: "A", Name: "v1", Profile: "p1"}}}
	e, err := kuparashit.Parse([]byte(`{"vc":"vc-a","esx":{},"vms":{},"ds":{}}`), "vc-a")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	st, err := Build(context.Background(), path, []*kuparashit.Export{e}, Inputs{UCS: []*ucs.Inventory{a, b}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var fi, profile string
	var n int
	if err := s.db.QueryRow(`SELECT count(*), max(fi), max(coalesce(profile,'')) FROM ucs_vhbas`).Scan(&n, &fi, &profile); err != nil {
		t.Fatal(err)
	}
	if st.VHBAs != 1 || n != 1 || fi != "A" || profile != "p1" {
		t.Errorf("stat %d rows %d fi %q profile %q: want 1 row, counted once, FI filled from the second", st.VHBAs, n, fi, profile)
	}
}
