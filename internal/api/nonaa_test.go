package api

import (
	"context"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/topology"
)

// A NetApp LUN without a serial is in the LUN list and its page opens by its
// ontap.<cluster>:<svm>:<volume>:<lun> key.
func TestNetAppLUNWithoutSerialAPI(t *testing.T) {
	inv := &ontap.Inventory{Volumes: []ontap.Volume{{Cluster: "ntap-01", SVM: "svm_san", Name: "vol_a"}},
		LUNs: []ontap.LUN{{Cluster: "ntap-01", SVM: "svm_san", Volume: "vol_a", Name: "lun_0"}}}
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, nil, topology.Inputs{ONTAP: inv}); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps}).Handler()
	var l listResp[topology.LUNRow]
	if code := get(t, h, "/api/luns?sort=naa&offset=0&limit=10", &l); code != 200 || l.Total != 1 || l.Rows[0].System != "ntap-01" {
		t.Fatalf("list %d %+v", code, l)
	}
	var d topology.LUNDetail
	key := topology.ONTAPKey("ntap-01", "svm_san", "vol_a", "lun_0")
	if code := get(t, h, "/api/luns/"+url.PathEscape(key), &d); code != 200 || d.NetApp == nil || d.Kind != topology.KindNoNAA {
		t.Fatalf("page %d %+v", code, d)
	}
}
