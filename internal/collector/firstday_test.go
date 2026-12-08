package collector

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

// A kuparashit API that does not answer on install day must not keep the UI
// (and Settings > Sources, where it is fixed) closed forever: after
// inventoryWait the collector builds a topology without it.
func TestBuildWithoutExportsKuparashitDown(t *testing.T) {
	c := &Collector{
		cfg:  &config.Config{Collector: config.Collector{TopologyPath: filepath.Join(t.TempDir(), "topology.db")}},
		srcs: []config.Source{{Name: "kup", Type: config.TypeKuparashit}},
	}
	if c.buildWithoutExports(false, topology.Inputs{}, time.Minute) {
		t.Fatal("built at once: the first kuparashit download gets inventoryWait")
	}
	if !c.buildWithoutExports(false, topology.Inputs{}, inventoryWait) {
		t.Fatal("still waiting after inventoryWait: the UI would never open")
	}
	if c.buildWithoutExports(true, topology.Inputs{}, time.Hour) {
		t.Fatal("built without exports after reading some: an emptied folder is a hiccup")
	}
}
