package topology

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ocp"
	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/ucs"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// An array reported by two Unisphere servers is stored once, and every
// storage group row points at an existing device.
func TestPowerMaxDuplicateArrayNoDanglingSGs(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	arr := func(sg string) []unisphere.ArrayInventory {
		return []unisphere.ArrayInventory{{Array: "000120000001", Volumes: []unisphere.Volume{
			{ID: "00031", NAA: "naa.60000970000120000001533030303031", SGs: []string{sg}},
			{ID: "00032", NAA: "naa.60000970000120000001533030303032", SGs: []string{"SG_DB01"}},
		}}}
	}
	invs := []*unisphere.Inventory{
		{Source: "u4p-1", Arrays: arr("SG_A")},
		{Source: "u4p-2", Arrays: arr("SG_B")},
		{Source: "u4p-3", Arrays: []unisphere.ArrayInventory{{Array: "000120000002", Volumes: []unisphere.Volume{{ID: "00001", SGs: []string{"SG_X"}}}}}},
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	st, err := Build(context.Background(), path, ex, Inputs{PowerMax: invs})
	if err != nil {
		t.Fatal(err)
	}
	if st.PowerMaxVolumes != 3 {
		t.Errorf("volumes %d, want 3", st.PowerMaxVolumes)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tests := []struct {
		q    string
		want int
	}{
		{"SELECT count(*) FROM pmax_vol_sgs g WHERE NOT EXISTS (SELECT 1 FROM pmax_volumes v WHERE v.id = g.volume)", 0},
		{"SELECT count(*) FROM pmax_vol_sgs g JOIN pmax_volumes v ON v.id = g.volume WHERE v.array='000120000002' AND g.sg='SG_X'", 1},
		{"SELECT count(*) FROM pmax_vol_sgs g JOIN pmax_volumes v ON v.id = g.volume WHERE v.dev_id='00031'", 2}, // SG_A and SG_B
	}
	for _, tc := range tests {
		var n int
		if err := db.QueryRow(tc.q).Scan(&n); err != nil || n != tc.want {
			t.Errorf("%s: %d (%v), want %d", tc.q, n, err, tc.want)
		}
	}
}

// A previous snapshot that is corrupt or from a newer schema does not stop
// the build; history restarts. The checksum file matches the db.
func TestBuildWithBadPrevious(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		prep func(t *testing.T, path string)
	}{
		{"corrupt file", func(t *testing.T, path string) {
			os.WriteFile(path, []byte("garbage, not sqlite"), 0o644)
		}},
		{"newer schema", func(t *testing.T, path string) {
			if _, err := Build(context.Background(), path, ex, Inputs{}); err != nil {
				t.Fatal(err)
			}
			db, _ := sql.Open("sqlite", "file:"+path)
			defer db.Close()
			if _, err := db.Exec("UPDATE meta SET value='999' WHERE key='schema_version'"); err != nil {
				t.Fatal(err)
			}
		}},
		{"good previous", func(t *testing.T, path string) {
			if _, err := Build(context.Background(), path, ex, Inputs{}); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "topology.db")
			tc.prep(t, path)
			st, err := Build(context.Background(), path, ex, Inputs{})
			if err != nil {
				t.Fatalf("build: %v", err)
			}
			if v, err := FileSchema(path); err != nil || v != SchemaVersion {
				t.Fatalf("schema %d %v", v, err)
			}
			f, sum, err := OpenSnapshot(path)
			if err != nil {
				t.Fatal(err)
			}
			f.Close()
			if sum != st.SHA256 || len(sum) != 64 {
				t.Errorf("served sum %q, built %q", sum, st.SHA256)
			}
			if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
				t.Errorf("temp file left: %v", err)
			}
			if s, err := Open(path); err != nil {
				t.Fatal(err)
			} else {
				s.Close()
			}
		})
	}
}

func TestInputsOnly(t *testing.T) {
	in := Inputs{
		Fabric:    []*mds.Inventory{{Switch: "mds-a"}, {Switch: "mds-gone"}},
		PowerFlex: []*powerflex.Inventory{{Name: "pf1"}},
		OpenShift: []*ocp.Inventory{{Cluster: "ocp-gone"}},
		PowerMax:  []*unisphere.Inventory{{Source: "u4p-1"}, {Source: "u4p-old"}},
		UCS:       []*ucs.Inventory{{Domain: "ucs-m"}, {Domain: "dom1", Source: "central"}, {Domain: "dom2", Source: "central-gone"}},
		ONTAP:     &ontap.Inventory{},
	}
	got := in.Only(map[string]bool{"mds-a": true, "pf1": true, "u4p-1": true, "ucs-m": true, "central": true})
	tests := []struct {
		name      string
		got, want int
	}{
		{"mds", len(got.Fabric), 1},
		{"powerflex", len(got.PowerFlex), 1},
		{"openshift", len(got.OpenShift), 0},
		{"powermax", len(got.PowerMax), 1},
		{"ucs", len(got.UCS), 2},
	}
	for _, tc := range tests {
		if tc.got != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, tc.got, tc.want)
		}
	}
	if got.ONTAP == nil {
		t.Error("ONTAP (Harvest) dropped")
	}
}
