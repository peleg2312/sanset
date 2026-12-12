package topology

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// A build that fails after the file is written (disk full while writing the
// checksum file; here the checksum path is a directory) must not leave its
// full-size temp file behind: the name is unique per build.
func TestBuildFailureRemovesTemp(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "topology.db")
	if err := os.MkdirAll(filepath.Join(path+".sha256", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Build(context.Background(), path, ex, Inputs{}); err == nil {
		t.Fatal("want an error: the checksum file cannot be written")
	}
	left, _ := filepath.Glob(path + ".tmp-*")
	if len(left) != 0 {
		t.Fatalf("temp files left behind: %v", left)
	}
}

// A rename that fails after the new checksum was written must put the old
// checksum back: the old db stays, and replicas verify downloads against it.
func TestBuildRenameFailureKeepsOldChecksum(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "topology.db")
	// the db path is a non-empty directory: renaming a file onto it fails
	if err := os.MkdirAll(filepath.Join(path, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := []byte("0123456789012345678901234567890123456789012345678901234567890123  topology.db\n")
	if err := os.WriteFile(path+".sha256", old, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Build(context.Background(), path, ex, Inputs{}); err == nil {
		t.Fatal("want an error: the rename cannot succeed")
	}
	got, err := os.ReadFile(path + ".sha256")
	if err != nil || string(got) != string(old) {
		t.Fatalf("checksum file = %q, %v; want the old one back", got, err)
	}
	if left, _ := filepath.Glob(path + ".tmp-*"); len(left) != 0 {
		t.Fatalf("temp files left behind: %v", left)
	}
}
