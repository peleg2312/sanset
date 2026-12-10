package topology

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// Snapshots built by older releases (real files, built by the code at that
// commit from the same kuparashit test data) must carry into a build of this
// version: the change history continues (no "not carried over" warning),
// and the same inventory shows no changes at all.
func TestBuildOverOldSnapshots(t *testing.T) {
	files, _ := filepath.Glob("testdata/oldsnap/*.db")
	if len(files) == 0 {
		t.Skip("no old snapshots")
	}
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "topology.db")
			b, _ := os.ReadFile(f)
			os.WriteFile(path, b, 0o644)
			var logs bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			defer slog.SetDefault(old)
			st, err := Build(context.Background(), path, ex, Inputs{})
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(logs.String(), "not carried over") || strings.Contains(logs.String(), "unreadable") {
				t.Errorf("history dropped: %s", logs.String())
			}
			if st.Changes != 0 {
				s, _ := Open(path)
				t.Errorf("%d spurious changes against an old snapshot of the same inventory", st.Changes)
				_ = s
				_ = io.Discard
			}
		})
	}
}
