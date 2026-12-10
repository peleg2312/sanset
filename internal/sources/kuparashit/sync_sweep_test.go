package kuparashit

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A second collector pod may be mid-write: the first sync of this pod must
// not remove its young temp file, only old leftovers.
func TestSweepTempKeepsOtherPodsWrite(t *testing.T) {
	dir := t.TempDir()
	young, old := filepath.Join(dir, ".vc1.json.tmp123"), filepath.Join(dir, ".vc2.json.tmp456")
	os.WriteFile(young, []byte("x"), 0o644)
	os.WriteFile(old, []byte("x"), 0o644)
	past := time.Now().Add(-2 * time.Hour)
	os.Chtimes(old, past, past)
	(&Syncer{Dir: dir}).sweepTemp()
	if _, err := os.Stat(young); err != nil {
		t.Error("young temp file removed")
	}
	if _, err := os.Stat(old); err == nil {
		t.Error("old temp file kept")
	}
}
