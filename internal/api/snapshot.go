package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// Snapshots holds the topology snapshot this replica serves and swaps in new
// ones atomically. Readers call Get per request; an old snapshot is closed
// a while after it was replaced, when no request can still be using it.
type Snapshots struct {
	cur   atomic.Pointer[current]
	Dir   string // where downloads are kept
	Grace time.Duration
}

type current struct {
	snap *topology.Snapshot
	sha  string
	path string
	at   time.Time
}

// ErrNoSnapshot means nothing has been loaded yet.
var ErrNoSnapshot = errors.New("no topology snapshot loaded yet")

// Get returns the live snapshot.
func (s *Snapshots) Get() (*topology.Snapshot, error) {
	c := s.cur.Load()
	if c == nil {
		return nil, ErrNoSnapshot
	}
	return c.snap, nil
}

// Info returns the live snapshot's checksum and load time.
func (s *Snapshots) Info() (sha string, loaded time.Time) {
	if c := s.cur.Load(); c != nil {
		return c.sha, c.at
	}
	return "", time.Time{}
}

// LoadFile opens a local snapshot file and swaps it in (local mode, tests).
func (s *Snapshots) LoadFile(path string) error {
	snap, err := topology.Open(path)
	if err != nil {
		return err
	}
	sum, _ := fileSum(path)
	s.swap(&current{snap: snap, sha: sum, path: path, at: time.Now()}, false)
	return nil
}

func (s *Snapshots) swap(n *current, removeOld bool) {
	old := s.cur.Swap(n)
	if old == nil {
		return
	}
	grace := s.Grace
	if grace == 0 {
		grace = 2 * time.Minute
	}
	time.AfterFunc(grace, func() {
		old.snap.Close()
		if removeOld && old.path != n.path {
			os.Remove(old.path)
		}
	})
}

// Follow polls the collector's /topology.db every interval. A new snapshot is
// downloaded beside the old one, its sha256 checked against the collector's
// header, then opened and swapped in. A failed download changes nothing.
func (s *Snapshots) Follow(ctx context.Context, collectorURL string, interval time.Duration, client *http.Client) {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute, Transport: &http.Transport{Proxy: nil}}
	}
	s.resume()
	for {
		if err := s.fetch(ctx, collectorURL, client); err != nil && ctx.Err() == nil {
			slog.Warn("topology fetch failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

// resume serves the newest snapshot a previous run left in Dir until the
// collector answers, so a restarted API replica has data even while the
// collector is down, and deletes every other leftover (each is ~100 MB at
// full scale; they used to pile up on every restart).
func (s *Snapshots) resume() {
	files, _ := filepath.Glob(filepath.Join(s.Dir, "topology-*"))
	sort.Slice(files, func(i, j int) bool { return modTime(files[i]).After(modTime(files[j])) })
	for _, f := range files {
		if s.cur.Load() == nil && strings.HasSuffix(f, ".db") {
			if snap, err := topology.Open(f); err == nil {
				sum, _ := fileSum(f)
				s.swap(&current{snap: snap, sha: sum, path: f, at: time.Now()}, true)
				slog.Info("serving the previous topology snapshot until the collector answers", "file", filepath.Base(f))
				continue
			}
		}
		os.Remove(f)
	}
}

func modTime(path string) time.Time {
	fi, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime()
}

func (s *Snapshots) fetch(ctx context.Context, base string, client *http.Client) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/topology.db", nil)
	if err != nil {
		return err
	}
	if sha, _ := s.Info(); sha != "" {
		req.Header.Set("If-None-Match", `"`+sha+`"`)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotModified:
		return nil
	case http.StatusOK:
	default:
		return fmt.Errorf("collector: HTTP %d", resp.StatusCode)
	}
	want := resp.Header.Get("X-Sanset-SHA256")
	if len(want) != 64 {
		return errors.New("collector sent no checksum")
	}
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.Dir, "topology-*.part")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, h), resp.Body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("checksum mismatch: got %s, collector says %s", got[:12], want[:12])
	}
	final := filepath.Join(s.Dir, "topology-"+want[:16]+".db")
	if err := os.Rename(tmp.Name(), final); err != nil {
		return err
	}
	snap, err := topology.Open(final)
	if err != nil {
		os.Remove(final)
		return err
	}
	s.swap(&current{snap: snap, sha: want, path: final, at: time.Now()}, true)
	slog.Info("topology snapshot swapped in", "sha256", want[:12])
	return nil
}

func fileSum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
