package topology

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// A crash between Build's renames leaves one build's checksum beside
// another's file; RepairChecksum (run at collector start) makes them match,
// so API replicas do not download and reject the file over and over.
func TestRepairChecksum(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	db := filepath.Join(dir, "topology.db")
	if repaired, removed, err := RepairChecksum(db); repaired || removed || err != nil {
		t.Fatalf("no snapshot yet: %v %v %v", repaired, removed, err)
	}
	st, err := Build(context.Background(), db, ex, Inputs{})
	if err != nil {
		t.Fatal(err)
	}
	good, _ := os.ReadFile(db)
	for _, tc := range []struct {
		name     string
		crash    func() // what the crash left
		repaired bool
		removed  bool
	}{
		{"consistent", func() {}, false, false},
		{"other build's checksum", func() { os.WriteFile(db+".sha256", []byte(strings.Repeat("0", 64)+"  topology.db\n"), 0o644) }, true, false},
		{"checksum file missing", func() { os.Remove(db + ".sha256") }, true, false},
		{"checksum file empty", func() { os.WriteFile(db+".sha256", nil, 0o644) }, true, false},
		{"file cut short", func() { os.WriteFile(db, good[:len(good)/2], 0o644) }, false, true},
		{"file damaged", func() {
			b := append([]byte{}, good...)
			for i := 4096; i < 3*4096; i++ { // pages 2 and 3
				b[i] = 0xab
			}
			os.WriteFile(db, b, 0o644)
		}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			os.WriteFile(db, good, 0o644)
			os.WriteFile(db+".sha256", []byte(st.SHA256+"  topology.db\n"), 0o644)
			tc.crash()
			repaired, removed, err := RepairChecksum(db)
			if err != nil || repaired != tc.repaired || removed != tc.removed {
				t.Fatalf("repaired %v removed %v err %v, want %v %v", repaired, removed, err, tc.repaired, tc.removed)
			}
			f, sum, err := OpenSnapshot(db)
			if tc.removed {
				if err == nil {
					f.Close()
					t.Fatal("a damaged snapshot is still served")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			f.Close()
			if sum != st.SHA256 {
				t.Errorf("served checksum %s, file is %s", sum, st.SHA256)
			}
		})
	}
}
