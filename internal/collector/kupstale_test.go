package collector

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestKupStale(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name  string
		files map[string]time.Duration // name -> age
		want  bool
	}{
		{"empty folder", nil, true},
		{"fresh file", map[string]time.Duration{"vc1.json": time.Minute}, false},
		{"only old files", map[string]time.Duration{"vc1.json": 2 * time.Hour}, true},
		{"one fresh among old", map[string]time.Duration{"vc1.json": 2 * time.Hour, "vc2.json": time.Minute}, false},
		{"fresh non-json ignored", map[string]time.Duration{"x.tmp": time.Minute}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for n, age := range tc.files {
				p := filepath.Join(dir, n)
				os.WriteFile(p, []byte("{}"), 0o644)
				os.Chtimes(p, now.Add(-age), now.Add(-age))
			}
			if got := kupStale(dir, time.Hour, now); got != tc.want {
				t.Errorf("got %v", got)
			}
		})
	}
}
