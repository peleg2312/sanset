package mds

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A saved inventory that was lost or broken (power loss, full disk) comes
// back on the next hourly read even when the switch did not change: one
// unreadable inventory file stops every topology build.
func TestCycleResavesBrokenInventory(t *testing.T) {
	srv := httptest.NewServer(&fakeSwitch{t: t})
	defer srv.Close()
	c, err := New(testSource(t, srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	col := NewCollector(c, dir)
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	if _, err := col.Cycle(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	now = now.Add(5 * time.Minute) // the hardware read, not in the health cycle
	if _, err := col.Cycle(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(dir, "mds-mds-a1.json")
	for i, broken := range []func(){
		func() { os.WriteFile(f, nil, 0o644) },                  // empty after a crash
		func() { os.WriteFile(f, []byte(`{"switch":`), 0o644) }, // torn
		func() { os.Remove(f) },                                 // lost
	} {
		broken()
		// A broken file is left out (it no longer stops the whole topology build).
		if got, err := LoadDir(dir); err != nil || len(got) != 0 {
			t.Fatalf("case %d: broken file: %d loaded, %v", i, len(got), err)
		}
		now = now.Add(time.Hour)
		r, err := col.Cycle(context.Background(), now)
		if err != nil {
			t.Fatal(err)
		}
		if r.Inventory != nil {
			t.Errorf("case %d: unchanged inventory reported as changed", i)
		}
		saved, err := LoadDir(dir)
		if err != nil || len(saved) != 1 || len(saved[0].Ports) == 0 {
			t.Fatalf("case %d: after the hourly read: %v %v", i, saved, err)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(left) > 0 {
		t.Errorf("temporary files left: %v", left)
	}
}
