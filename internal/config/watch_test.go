package config

import (
	"context"
	"os"
	"path/filepath"
	"sync"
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

// A rotated Secret (its ..data symlink swapped, config.yaml unchanged)
// is a change: apply runs so parts that read a file once rebuild.
func TestWatchSeesRotatedSecretFiles(t *testing.T) {
	dir := t.TempDir()
	sec := filepath.Join(dir, "secrets")
	os.MkdirAll(filepath.Join(sec, "..v1"), 0o755)
	os.MkdirAll(filepath.Join(sec, "..v2"), 0o755)
	os.WriteFile(filepath.Join(sec, "..v1", "pw"), []byte("one"), 0o600)
	os.WriteFile(filepath.Join(sec, "..v2", "pw"), []byte("two"), 0o600)
	os.Symlink("..v1", filepath.Join(sec, "..data"))
	os.Symlink("..data/pw", filepath.Join(sec, "pw"))
	pw := filepath.Join(sec, "pw")
	path := filepath.Join(dir, "config.yaml")
	os.WriteFile(path, []byte("sources:\n  - {name: u1, type: unisphere, url: \"https://u\", username: u, password_file: "+pw+"}\n"), 0o644)

	st, _ := LoadState(path)
	cfg, err := Effective(st.Raw)
	if err != nil {
		t.Fatal(err)
	}
	before, srcBefore := FileStamp(cfg), FileStamp(cfg.Sources[0])
	if before == "" || srcBefore == "" {
		t.Fatal("no file stamp for a config that names a password file")
	}

	got := make(chan *Config, 4)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go Watch(ctx, path, 10*time.Millisecond, func(c *Config) { got <- c })
	time.Sleep(30 * time.Millisecond)
	select {
	case <-got:
		t.Fatal("applied with nothing changed")
	default:
	}
	tmp := filepath.Join(sec, "..data_tmp")
	os.Symlink("..v2", tmp)
	os.Rename(tmp, filepath.Join(sec, "..data"))
	select {
	case c := <-got:
		if FileStamp(c.Sources[0]) == srcBefore {
			t.Error("source stamp did not change with its password file")
		}
	case <-time.After(time.Second):
		t.Fatal("rotated password file not seen")
	}
}

func TestFileStamp(t *testing.T) {
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	s := Source{Name: "a", CAFile: ca}
	missing := FileStamp(s)
	os.WriteFile(ca, []byte("x"), 0o644)
	if FileStamp(s) == missing {
		t.Error("a file that appears must change the stamp")
	}
	if FileStamp(Source{Name: "a"}) != "" {
		t.Error("no file: empty stamp")
	}
	// Metrics: keys and CA names, not paths; only the CA folder file counts.
	if got := FileStamp(MetricsLive{RemoteAuth: RemoteAuth{PasswordKey: "vm-pw"}}); got != "" {
		t.Errorf("password key alone (read per call) stamped %q", got)
	}
	if FileStamp(MetricsLive{RemoteAuth: RemoteAuth{CAFile: "vm.pem"}}) == "" {
		t.Error("metrics CA not stamped")
	}
}

// An invalid edit is reported through ReloadStatus every time, also when the
// same edit is made again after a revert, and nil once the config is good.
func TestWatchReportsRejectedEdits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	good := "sources: []\n"
	bad := "sources: [{name: x, type: nope}]\n"
	os.WriteFile(path, []byte(good), 0o644)
	var mu sync.Mutex
	var seq []bool
	ReloadStatus = func(err error) { mu.Lock(); seq = append(seq, err != nil); mu.Unlock() }
	defer func() { ReloadStatus = nil }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go Watch(ctx, path, 5*time.Millisecond, func(*Config) {})
	step := func(content string, wantLast bool) {
		time.Sleep(30 * time.Millisecond)
		os.WriteFile(path, []byte(content), 0o644)
		time.Sleep(60 * time.Millisecond)
		mu.Lock()
		defer mu.Unlock()
		if len(seq) == 0 || seq[len(seq)-1] != wantLast {
			t.Fatalf("after %q: statuses %v, last should be rejected=%v", content, seq, wantLast)
		}
	}
	step(bad, true)
	step(good, false) // reverted: the running config is back
	step(bad, true)   // the same bad edit again is reported again
}
