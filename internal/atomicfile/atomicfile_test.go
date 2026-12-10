package atomicfile

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTempPathUnique(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		p := TempPath("/data/topology.db")
		if seen[p] || !strings.HasPrefix(p, "/data/topology.db.tmp-") || strings.Contains(p[len("/data/"):], "/") {
			t.Fatalf("bad or repeated temp name %q", p)
		}
		seen[p] = true
	}
	if !strings.Contains(TempPath("/d/x"), "-"+strconv.Itoa(os.Getpid())+"-") {
		t.Error("pid not in the name")
	}
}

// Several writers on one file (two pods on a shared volume): every read sees
// one writer's whole content, never a mix or a half file, and no temp is left.
func TestWriteFileConcurrent(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "inv.json")
	a, b := bytes.Repeat([]byte("A"), 1<<20), bytes.Repeat([]byte("B"), 1<<19)
	if err := WriteFile(p, a, 0o644); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for _, c := range [][]byte{a, b} {
		wg.Add(1)
		go func(c []byte) {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				if err := WriteFile(p, c, 0o644); err != nil {
					t.Error(err)
					return
				}
			}
		}(c)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			got, err := os.ReadFile(p)
			if err != nil || !(bytes.Equal(got, a) || bytes.Equal(got, b)) {
				t.Errorf("reader saw a half or mixed file: %d bytes, %v", len(got), err)
				return
			}
		}
	}()
	wg.Wait()
	close(stop)
	<-done
	if m, _ := filepath.Glob(p + ".tmp*"); len(m) != 0 {
		t.Errorf("temp files left: %v", m)
	}
}

func TestRemoveStaleKeepsYoung(t *testing.T) {
	p := filepath.Join(t.TempDir(), "topology.db")
	young, old, legacy := p+".tmp-podb-1-1", p+".tmp-poda-9-1", p+".tmp"
	for _, f := range []string{young, old, legacy} {
		os.WriteFile(f, []byte("x"), 0o644)
	}
	past := time.Now().Add(-3 * time.Hour)
	os.Chtimes(old, past, past)
	os.Chtimes(legacy, past, past)
	RemoveStale(p, time.Hour)
	if _, err := os.Stat(young); err != nil {
		t.Error("another pod's young temp file was removed")
	}
	for _, f := range []string{old, legacy} {
		if _, err := os.Stat(f); err == nil {
			t.Errorf("stale %s kept", f)
		}
	}
}
