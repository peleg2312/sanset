package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// copyDB gives each snapshot its own file, as downloads do.
func copyDB(t *testing.T, src, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func openSnap(t *testing.T, path string) *current {
	t.Helper()
	snap, err := topology.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return &current{snap: snap, sha: filepath.Base(path), path: path, at: time.Now()}
}

func usable(snap *topology.Snapshot) error {
	_, err := snap.Search(context.Background(), "a", 1)
	return err
}

// A replaced snapshot stays open while a request holds it and is closed
// (and its file removed) when the last one lets go, or after MaxHold.
func TestSnapshotRefcount(t *testing.T) {
	fixture := fixtureDB(t)
	for _, tc := range []struct {
		name      string
		hold      bool          // a request holds the old snapshot across the swap
		maxHold   time.Duration // the safety limit
		wait      time.Duration // before checking, still holding
		openAfter bool          // old still open after the wait
	}{
		{"not held: closed at once", false, time.Hour, 0, false},
		{"held: open until released", true, time.Hour, 50 * time.Millisecond, true},
		{"held too long: closed anyway", true, 20 * time.Millisecond, 300 * time.Millisecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			s := &Snapshots{Dir: dir, MaxHold: tc.maxHold}
			oldPath := copyDB(t, fixture, dir, "topology-old.db")
			s.swap(openSnap(t, oldPath), true)
			var ref *SnapRef
			if tc.hold {
				var err error
				if ref, err = s.Acquire(); err != nil {
					t.Fatal(err)
				}
			}
			s.swap(openSnap(t, copyDB(t, fixture, dir, "topology-new.db")), true)
			time.Sleep(tc.wait)
			if tc.hold {
				err := usable(ref.Snap)
				if tc.openAfter && err != nil {
					t.Fatalf("old snapshot closed while held: %v", err)
				}
				if !tc.openAfter && (err == nil || !strings.Contains(err.Error(), "closed")) {
					t.Fatalf("old snapshot still open past MaxHold: %v", err)
				}
				rel, ok := s.Hold(ref.Snap)
				if ok != tc.openAfter {
					t.Fatalf("Hold on old snapshot: %v", ok)
				}
				if ok {
					rel()
				}
				ref.Release()
				ref.Release() // twice is harmless
			}
			if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
				t.Fatalf("old file not removed: %v", err)
			}
			if _, ok := s.Hold(ref.snapOrNil()); ok {
				t.Fatal("Hold succeeded on a closed snapshot")
			}
			cur, err := s.Acquire()
			if err != nil {
				t.Fatal(err)
			}
			defer cur.Release()
			if err := usable(cur.Snap); err != nil {
				t.Fatalf("live snapshot: %v", err)
			}
		})
	}
}

func (r *SnapRef) snapOrNil() *topology.Snapshot {
	if r == nil {
		return nil
	}
	return r.Snap
}

// Requests running across many swaps never see a closed database (go test -race).
func TestSnapshotSwapUnderLoad(t *testing.T) {
	fixture := fixtureDB(t)
	dir := t.TempDir()
	s := &Snapshots{Dir: dir, MaxHold: time.Hour}
	paths := make([]string, 6)
	for i := range paths {
		paths[i] = copyDB(t, fixture, dir, "topology-"+string(rune('a'+i))+".db")
	}
	s.swap(openSnap(t, paths[0]), false)
	stop := make(chan struct{})
	errs := make(chan error, 64)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				ref, err := s.Acquire()
				if err != nil {
					errs <- err
					return
				}
				// a background load pins it again past the request
				if rel, ok := s.Hold(ref.Snap); ok {
					go func() { defer rel(); _ = usable(ref.Snap) }()
				}
				if err := usable(ref.Snap); err != nil {
					errs <- err
				}
				ref.Release()
			}
		}()
	}
	for _, p := range paths[1:] {
		time.Sleep(5 * time.Millisecond)
		s.swap(openSnap(t, p), true)
	}
	close(stop)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	// every replaced file is gone once nothing holds it
	deadline := time.Now().Add(2 * time.Second)
	for {
		files, _ := filepath.Glob(filepath.Join(dir, "topology-*.db"))
		if len(files) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("files left: %v", files)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A replaced snapshot nobody holds stays open for MinHold (Get callers and
// background refreshes may still read it), then closes.
func TestSnapshotMinHold(t *testing.T) {
	fixture := fixtureDB(t)
	dir := t.TempDir()
	s := &Snapshots{Dir: dir, MaxHold: time.Hour, MinHold: 150 * time.Millisecond}
	s.swap(openSnap(t, copyDB(t, fixture, dir, "topology-old.db")), true)
	old, _ := s.Get()
	s.swap(openSnap(t, copyDB(t, fixture, dir, "topology-new.db")), true)
	if err := usable(old); err != nil {
		t.Fatalf("closed before MinHold: %v", err)
	}
	time.Sleep(400 * time.Millisecond)
	if err := usable(old); err == nil {
		t.Fatal("still open after MinHold")
	}
}

// An api waiting for the collector's first topology polls every 5 s: the
// same error is logged once, then every 10 minutes, not 720 times an hour.
func TestFetchLogQuiet(t *testing.T) {
	var l fetchLog
	now := time.Now()
	e := errors.New("collector: HTTP 503")
	logged := 0
	for i := 0; i < 120; i++ { // 10 minutes at 5 s
		if l.log(e, now.Add(time.Duration(i)*5*time.Second)) {
			logged++
		}
	}
	if logged != 1 {
		t.Errorf("logged %d times in 10 minutes, want 1", logged)
	}
	if !l.log(e, now.Add(11*time.Minute)) {
		t.Error("not logged again after 10 minutes")
	}
	if !l.log(errors.New("other"), now.Add(11*time.Minute+5*time.Second)) {
		t.Error("a new error not logged")
	}
	l.log(nil, now.Add(12*time.Minute))
	if !l.log(e, now.Add(12*time.Minute+5*time.Second)) {
		t.Error("a failure after recovery not logged")
	}
}
