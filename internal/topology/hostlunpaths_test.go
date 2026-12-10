package topology

import (
	"context"
	"testing"
)

// Every host that sees a LUN is read (the LUN list's Hosts), VM hosts can be skipped, and the limit holds.
func TestHostLUNPaths(t *testing.T) {
	s, _ := buildFixture(t)
	ctx := context.Background()
	rows, err := s.db.QueryContext(ctx, "SELECT naa, host_count FROM luns WHERE host_count > 0")
	if err != nil {
		t.Fatal(err)
	}
	type lc struct {
		naa string
		n   int
	}
	var luns []lc
	for rows.Next() {
		var x lc
		if err := rows.Scan(&x.naa, &x.n); err != nil {
			t.Fatal(err)
		}
		luns = append(luns, x)
	}
	rows.Close()
	if len(luns) == 0 {
		t.Fatal("no LUN with hosts in the fixture")
	}
	for _, l := range luns {
		got, n, err := s.HostLUNPaths(ctx, l.naa, nil, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if n != l.n {
			t.Errorf("%s: %d hosts read, LUN list says %d", l.naa, n, l.n)
		}
		hosts := map[string]bool{}
		for _, r := range got {
			hosts[r.Host] = true
			if !r.HostSeesLUN || r.WWPN == "" {
				t.Errorf("%s: bad row %+v", l.naa, r)
			}
		}
		if l.n > 1 {
			_, n1, _ := s.HostLUNPaths(ctx, l.naa, nil, 1)
			if n1 != 1 {
				t.Errorf("%s: limit 1 read %d hosts", l.naa, n1)
			}
			for h := range hosts {
				_, n2, _ := s.HostLUNPaths(ctx, l.naa, map[string]bool{h: true}, 1000)
				if n2 != l.n-1 {
					t.Errorf("%s: skipping %s read %d hosts, want %d", l.naa, h, n2, l.n-1)
				}
				break
			}
		}
	}
}

// A host's VM list names the LUN behind each VMFS datastore, for the link to it.
func TestHostVMDatastoreNAA(t *testing.T) {
	s, _ := buildFixture(t)
	d, err := s.Host(context.Background(), "vc-a", "esx-a1")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, v := range d.VMList {
		if v.Datastore != "" && v.DatastoreNAA != "" {
			n++
		}
	}
	if n == 0 {
		t.Errorf("no VM with a datastore LUN: %+v", d.VMList)
	}
}
