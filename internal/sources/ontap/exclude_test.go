package ontap

import (
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
)

func TestLoadDropsExcluded(t *testing.T) {
	dir := t.TempDir()
	inv := &Inventory{Collected: time.Now(),
		Volumes: []Volume{{Cluster: "a", SVM: "s1", Name: "v1"}, {Cluster: "a", SVM: "s2", Name: "v2"}, {Cluster: "b", SVM: "s1", Name: "v3"}},
		LUNs:    []LUN{{Cluster: "a", SVM: "s1", Volume: "v1", Name: "l1"}, {Cluster: "b", SVM: "s1", Volume: "v3", Name: "l3"}},
		Stale:   map[string]StaleCluster{"b": {}},
	}
	if err := inv.Save(dir); err != nil {
		t.Fatal(err)
	}
	metrics.SetNetAppExclude([]config.NetAppExclude{{Cluster: "b"}, {Cluster: "a", SVM: "s2"}})
	defer metrics.SetNetAppExclude(nil)
	got, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Volumes) != 1 || got.Volumes[0].Name != "v1" || len(got.LUNs) != 1 || len(got.Stale) != 0 {
		t.Errorf("kept %+v", got)
	}
	// An excluded cluster missing from a new read is not kept as stale.
	cur := &Inventory{Collected: time.Now(), Volumes: []Volume{{Cluster: "a", SVM: "s1", Name: "v1"}}}
	Merge(got, cur, time.Now())
	if _, bad := cur.Stale["b"]; bad || len(cur.Volumes) != 1 {
		t.Errorf("merge kept %+v", cur)
	}
}
