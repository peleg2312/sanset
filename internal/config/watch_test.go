package config

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	os.WriteFile(path, []byte("sources: []\n"), 0o644)
	got := make(chan *Config, 4)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go Watch(ctx, path, 10*time.Millisecond, func(c *Config) { got <- c })

	time.Sleep(30 * time.Millisecond)
	os.WriteFile(path, []byte("sources: [{name: x, type: nope}]\n"), 0o644) // invalid: ignored
	time.Sleep(30 * time.Millisecond)
	select {
	case <-got:
		t.Fatal("an invalid config was applied")
	default:
	}
	os.WriteFile(path, []byte("sources:\n  - {name: a1, type: aria, url: \"https://a\", username: u, password_env: P}\n"), 0o644)
	select {
	case c := <-got:
		if len(c.Sources) != 1 || c.Sources[0].Name != "a1" {
			t.Fatalf("applied %+v", c.Sources)
		}
	case <-time.After(time.Second):
		t.Fatal("valid change not applied")
	}
}
