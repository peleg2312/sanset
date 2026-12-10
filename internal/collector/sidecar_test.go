package collector

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

// A new leader keeps a snapshot on disk through the warm-up only when its
// .sha256 file matches. A crash between Build's two renames leaves a pair
// whose every download fails the API's checksum, so it builds at once.
func TestNewLeaderChecksumFileMismatch(t *testing.T) {
	for _, tc := range []struct {
		name      string
		spoil     bool
		wantBuild bool
	}{{"matching pair stays", false, false}, {"stale checksum file builds at once", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			src, _ := os.ReadFile("../sources/kuparashit/testdata/vc-a.json")
			os.WriteFile(filepath.Join(dir, "vc-a.json"), src, 0o644)
			cfg := &config.Config{}
			cfg.Collector.TopologyPath = filepath.Join(t.TempDir(), "topology.db")
			cfg.Collector.RefillMax.Duration = time.Hour
			cfg.Collector.TopologyGap.Duration = 5 * time.Minute
			cfg.Collector.TopologyWarmup.Duration = 6 * time.Minute
			c, err := New(cfg, &memSink{})
			if err != nil {
				t.Fatal(err)
			}
			inv := t.TempDir()
			now := time.Now()
			if err := c.topologyJob(dir, inv)(context.Background(), now); err != nil {
				t.Fatal(err)
			}
			if tc.spoil {
				os.WriteFile(cfg.Collector.TopologyPath+".sha256", []byte("0000000000000000000000000000000000000000000000000000000000000000  topology.db\n"), 0o644)
			}
			before, _ := os.ReadFile(cfg.Collector.TopologyPath + ".sha256")
			// A new leader process: a fresh job inside its warm-up.
			if err := c.topologyJob(dir, inv)(context.Background(), now.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			after, _ := os.ReadFile(cfg.Collector.TopologyPath + ".sha256")
			if rebuilt := string(before) != string(after); rebuilt != tc.wantBuild {
				t.Errorf("rebuilt=%v, want %v", rebuilt, tc.wantBuild)
			}
		})
	}
}
