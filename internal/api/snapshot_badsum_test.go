package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// A collector whose .sha256 does not match its file (a crash between the two
// renames) names the same checksum every time. The api must not pull the
// whole file again at every poll (5 s while it has no snapshot).
func TestBadChecksumBacksOff(t *testing.T) {
	data, _ := os.ReadFile(fixtureDB(t))
	coll := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Sanset-SHA256", strings.Repeat("a", 64))
		w.Write(data)
	}))
	defer coll.Close()
	s := &Snapshots{Dir: t.TempDir(), MaxHold: time.Millisecond}
	for i := range 4 {
		err := s.fetch(context.Background(), coll.URL, coll.Client())
		if err == nil {
			t.Fatal("bad download accepted")
		}
		// The first fetch downloads and fails the checksum; the others
		// stop at the headers.
		if again := strings.Contains(err.Error(), "trying again"); again != (i > 0) {
			t.Errorf("fetch %d: %v", i, err)
		}
	}
	// After the wait, one more try; the next wait is longer.
	s.mu.Lock()
	b := s.badSum[strings.Repeat("a", 64)]
	b.until = time.Now().Add(-time.Second)
	s.badSum[strings.Repeat("a", 64)] = b
	s.mu.Unlock()
	if err := s.fetch(context.Background(), coll.URL, coll.Client()); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Errorf("after the wait: %v", err)
	}
	if w := s.badSumWait(strings.Repeat("a", 64), time.Now()); w < 50*time.Second {
		t.Errorf("second wait %s, want about a minute", w)
	}
}
