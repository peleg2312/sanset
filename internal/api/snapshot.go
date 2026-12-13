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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/topology"
)

// Snapshots holds the topology snapshot this replica serves and swaps in new
// ones atomically. A request pins the snapshot it uses with Acquire and lets
// go of it with Release; a replaced snapshot is closed (and its file removed)
// once nothing holds it any more, or after MaxHold at the latest.
type Snapshots struct {
	cur atomic.Pointer[current]
	Dir string // where downloads are kept
	// MaxHold is how long a replaced snapshot may stay open for requests
	// still holding it (default 15 minutes); then it is closed anyway.
	MaxHold time.Duration
	// MinHold keeps a replaced snapshot open at least this long even when no
	// request holds it: handlers that only Get() it, and background cache
	// refreshes, may still read it for a moment. The API sets 2 minutes.
	MinHold time.Duration

	mu   sync.Mutex // guards open and refs, retired and closed of every current
	open map[*topology.Snapshot]*current

	rejected map[string]bool // checksums whose download could not be opened (guarded by mu)
	// badSum: checksums whose download arrived with another checksum than the
	// collector named (guarded by mu). Each failure doubles the wait before
	// the same one is fetched again, so a file that never matches (a stale
	// .sha256 beside it) is not downloaded in full every 5 or 30 seconds.
	badSum map[string]badSum
	// onSwap runs after each new snapshot is in (SetOnSwap).
	onSwap atomic.Pointer[func()]

	// why: the last fetch error while nothing is loaded, said with "no
	// topology snapshot loaded yet" (a collector of another version said
	// only "waiting for the first snapshot", which never comes).
	why atomic.Pointer[string]
}

type current struct {
	snap *topology.Snapshot
	sha  string
	path string
	at   time.Time

	refs    int  // requests holding it
	retired bool // replaced: close when refs reach 0 (and MinHold has passed)
	early   bool // refs reached 0 before MinHold: the MinHold timer closes it
	closed  bool
	remove  string // file to delete after close ("" keeps it)
	timer   *time.Timer
}

// ErrNoSnapshot means nothing has been loaded yet.
var ErrNoSnapshot = errors.New("no topology snapshot loaded yet")

// errSnapshotGone means a background load asked for a snapshot that has
// already been replaced and closed.
var errSnapshotGone = errors.New("topology snapshot was replaced")

// Get returns the live snapshot without pinning it: for a quick check only
// (health, tests). Anything that queries it uses Acquire.
func (s *Snapshots) Get() (*topology.Snapshot, error) {
	c := s.cur.Load()
	if c == nil {
		return nil, s.noSnapshot()
	}
	return c.snap, nil
}

// SnapRef is a pinned snapshot: it stays open until Release.
type SnapRef struct {
	Snap *topology.Snapshot
	SHA  string // identity of the snapshot, for cache keys
	s    *Snapshots
	c    *current
	once sync.Once
}

// Release lets go of the snapshot. Safe to call more than once.
func (r *SnapRef) Release() {
	if r == nil || r.c == nil {
		return
	}
	r.once.Do(func() { r.s.unref(r.c) })
}

// Acquire pins the live snapshot for one request.
func (s *Snapshots) Acquire() (*SnapRef, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.cur.Load()
	if c == nil {
		return nil, s.noSnapshot()
	}
	c.refs++
	return &SnapRef{Snap: c.snap, SHA: c.sha, s: s, c: c}, nil
}

// Hold pins t for work that outlives the request that acquired it (a
// cache refresh that runs in the background). It fails when t has already
// been closed.
func (s *Snapshots) Hold(t *topology.Snapshot) (release func(), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.open[t]
	if c == nil || c.closed {
		return nil, false
	}
	c.refs++
	var once sync.Once
	return func() { once.Do(func() { s.unref(c) }) }, true
}

// held wraps a cache load that reads t so it holds t while it runs: a load
// may run in the background after its request has released the snapshot.
func held[T any](s *Snapshots, t *topology.Snapshot, load func() (T, error)) func() (T, error) {
	return func() (T, error) {
		release, ok := s.Hold(t)
		if !ok {
			var zero T
			return zero, errSnapshotGone
		}
		defer release()
		return load()
	}
}

func (s *Snapshots) unref(c *current) {
	s.mu.Lock()
	c.refs--
	done := c.retired && c.refs == 0 && !c.closed && !c.early
	if done {
		c.closed = true
	}
	s.mu.Unlock()
	if done {
		s.closeOld(c, false)
	}
}

// closeOld closes a replaced snapshot that is no longer held (or held too
// long) and removes its file. The caller has set c.closed under s.mu.
func (s *Snapshots) closeOld(c *current, forced bool) {
	s.mu.Lock()
	delete(s.open, c.snap)
	s.mu.Unlock()
	if c.timer != nil {
		c.timer.Stop()
	}
	if forced {
		slog.Warn("closing a replaced topology snapshot still in use", "sha256", short(c.sha), "after", s.maxHold())
	}
	c.snap.Close()
	if c.remove != "" {
		os.Remove(c.remove)
	}
}

// Close closes every snapshot still open, the live one included (shutdown,
// tests): their files and page caches are let go at once. Reads after it
// fail; background loads that Hold one are refused.
func (s *Snapshots) Close() {
	s.mu.Lock()
	var cs []*current
	for _, c := range s.open {
		if !c.closed {
			c.closed = true
			cs = append(cs, c)
		}
	}
	s.mu.Unlock()
	for _, c := range cs {
		s.closeOld(c, false)
	}
}

func (s *Snapshots) maxHold() time.Duration {
	if s.MaxHold > 0 {
		return s.MaxHold
	}
	return 15 * time.Minute
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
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

// SetOnSwap sets a function run after every new snapshot is swapped in.
func (s *Snapshots) SetOnSwap(f func()) { s.onSwap.Store(&f) }

func (s *Snapshots) swap(n *current, removeOld bool) {
	// PowerFlex systems of one name at two sites: the metrics reader joins
	// their series by instance to the snapshot's qualified names.
	metrics.SetPFShared(n.snap.PFShared(context.Background()))
	metrics.SetUCSShared(n.snap.UCSShared(context.Background()))
	if f := s.onSwap.Load(); f != nil {
		defer (*f)()
	}
	s.mu.Lock()
	if s.open == nil {
		s.open = map[*topology.Snapshot]*current{}
	}
	s.open[n.snap] = n
	old := s.cur.Swap(n)
	if old == nil {
		s.mu.Unlock()
		return
	}
	old.retired = true
	if removeOld && old.path != n.path {
		old.remove = old.path
	}
	if old.refs == 0 && s.MinHold <= 0 {
		old.closed = true
		s.mu.Unlock()
		s.closeOld(old, false)
		return
	}
	if s.MinHold > 0 {
		// Not before MinHold; then at once if nothing holds it.
		old.early = true
		time.AfterFunc(s.MinHold, func() {
			s.mu.Lock()
			old.early = false
			done := old.refs == 0 && !old.closed
			if done {
				old.closed = true
			}
			s.mu.Unlock()
			if done {
				s.closeOld(old, false)
			}
		})
	}
	old.timer = time.AfterFunc(s.maxHold(), func() {
		s.mu.Lock()
		if old.closed {
			s.mu.Unlock()
			return
		}
		old.closed = true
		s.mu.Unlock()
		s.closeOld(old, true)
	})
	s.mu.Unlock()
}

// noSnapshot is ErrNoSnapshot with the reason the fetch fails, if any.
func (s *Snapshots) noSnapshot() error {
	if w := s.why.Load(); w != nil && *w != "" {
		return fmt.Errorf("%w: %s", ErrNoSnapshot, *w)
	}
	return ErrNoSnapshot
}

// noteFetch keeps why the last fetch failed, in words for the pages.
func (s *Snapshots) noteFetch(err error, collectorURL string) {
	if err == nil {
		s.why.Store(nil)
		return
	}
	w := fetchWhy(err, collectorURL)
	s.why.Store(&w)
}

// fetchWhy says what a failed snapshot fetch means for the person waiting.
func fetchWhy(err error, collectorURL string) string {
	m := err.Error()
	switch {
	case strings.Contains(m, "schema"):
		return fmt.Sprintf("the collector runs another SANset version (%s). Finish the upgrade so the collector and the API run the same version (helm upgrade rolls both), or roll the API back", m)
	case strings.Contains(m, "connection refused"), strings.Contains(m, "no such host"), strings.Contains(m, "timeout"), strings.Contains(m, "deadline exceeded"):
		return fmt.Sprintf("the collector at %s does not answer (%s). Check that the collector pods run (kubectl -n sanset get pods)", collectorURL, m)
	case strings.Contains(m, "HTTP 503"):
		return "the collector has not built its first topology yet (it needs the vCenter exports from kuparashit); see the collector log"
	}
	return "fetching it from the collector fails: " + m
}

// Follow polls the collector's /topology.db every interval. A new snapshot is
// downloaded beside the old one, its sha256 checked against the collector's
// header, then opened and swapped in. A failed download changes nothing.
func (s *Snapshots) Follow(ctx context.Context, collectorURL string, interval time.Duration, client *http.Client) {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute, Transport: &http.Transport{Proxy: nil}}
	}
	s.resume()
	var quiet fetchLog
	for {
		err := s.fetch(ctx, collectorURL, client)
		if ctx.Err() == nil {
			quiet.log(err, time.Now())
			s.noteFetch(err, collectorURL)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(followWait(interval, s.cur.Load() == nil)):
		}
	}
}

// fetchLog keeps a failing fetch from logging every 5 s (an api waiting for
// the collector's first build polls that often): the same error is logged
// once, then every fetchLogEvery while it lasts, and a recovery once.
type fetchLog struct {
	last   string
	at     time.Time
	repeat int
}

const fetchLogEvery = 10 * time.Minute

func (l *fetchLog) log(err error, now time.Time) bool {
	if err == nil {
		if l.last != "" {
			slog.Info("topology fetch working again", "failed_times", l.repeat+1)
		}
		*l = fetchLog{}
		return false
	}
	msg := err.Error()
	if msg == l.last && now.Sub(l.at) < fetchLogEvery {
		l.repeat++
		return false
	}
	slog.Warn("topology fetch failed", "err", msg, "repeats", l.repeat)
	l.last, l.at, l.repeat = msg, now, 0
	return true
}

// noSnapshotPoll is how often an api with no snapshot asks again: it gets no
// traffic until it has one (a new pod in a rolling update holds the rollout
// back), and an answer without a file (304, 409, 503) costs the collector nothing.
const noSnapshotPoll = 5 * time.Second

func followWait(interval time.Duration, empty bool) time.Duration {
	if empty && interval > noSnapshotPoll {
		return noSnapshotPoll
	}
	return interval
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
			// The name carries the start of the checksum the download was
			// verified against: a file cut short or damaged on disk since
			// (node crash, full disk) is not served, even until the
			// collector answers. SQLite would open it and fail page by page.
			sum, err := fileSum(f)
			if err == nil && !strings.HasPrefix(sum, strings.TrimSuffix(strings.TrimPrefix(filepath.Base(f), "topology-"), ".db")) {
				err = errors.New("checksum does not match the file name")
			}
			if err == nil {
				var snap *topology.Snapshot
				if snap, err = topology.Open(f); err == nil {
					s.swap(&current{snap: snap, sha: sum, path: f, at: time.Now()}, true)
					slog.Info("serving the previous topology snapshot until the collector answers", "file", filepath.Base(f))
					continue
				}
			}
			slog.Warn("previous topology snapshot dropped", "file", filepath.Base(f), "err", err)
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
	// Only a snapshot this build can open: mid-upgrade or rollback the
	// collector may hold one of another schema, and answers 409 instead.
	req.Header.Set("X-Sanset-Schema", strconv.Itoa(topology.SchemaVersion))
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotModified:
		return nil
	case http.StatusOK:
	case http.StatusConflict:
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		return fmt.Errorf("collector has no snapshot of schema %d yet (%s); the loaded one, if any, stays", topology.SchemaVersion, strings.TrimSpace(string(b)))
	default:
		// Say why (a standby whose leader does not answer, no snapshot yet).
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		if m := strings.TrimSpace(string(b)); m != "" {
			return fmt.Errorf("collector: HTTP %d: %s", resp.StatusCode, m)
		}
		return fmt.Errorf("collector: HTTP %d", resp.StatusCode)
	}
	want := resp.Header.Get("X-Sanset-SHA256")
	if len(want) != 64 {
		return errors.New("collector sent no checksum")
	}
	// A snapshot of another schema (collector and API on different versions
	// during an upgrade) cannot be opened: skip it without downloading.
	if v := resp.Header.Get("X-Sanset-Schema"); v != "" && v != strconv.Itoa(topology.SchemaVersion) {
		return fmt.Errorf("collector snapshot has schema %s, this API reads %d; keeping the current one", v, topology.SchemaVersion)
	}
	if wait := s.badSumWait(want, time.Now()); wait > 0 {
		return fmt.Errorf("snapshot %s did not match its checksum; trying again in %s", want[:12], wait.Round(time.Second))
	}
	if s.isRejected(want) {
		return fmt.Errorf("snapshot %s was rejected before; waiting for a new build", want[:12])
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
		s.noteBadSum(want, time.Now())
		return fmt.Errorf("checksum mismatch: got %s, collector says %s", got[:12], want[:12])
	}
	final := filepath.Join(s.Dir, "topology-"+want[:16]+".db")
	if err := os.Rename(tmp.Name(), final); err != nil {
		return err
	}
	snap, err := topology.Open(final)
	if err != nil {
		os.Remove(final)
		s.reject(want) // the same file would fail again: do not download it every 30 s
		return err
	}
	s.swap(&current{snap: snap, sha: want, path: final, at: time.Now()}, true)
	slog.Info("topology snapshot swapped in", "sha256", want[:12])
	return nil
}

type badSum struct {
	until time.Time
	n     int
}

const badSumMax = 10 * time.Minute

// noteBadSum records a download that did not match checksum want: the next
// try waits 30 s, then 1 min, 2 min ... up to 10 min.
func (s *Snapshots) noteBadSum(want string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.badSum == nil || len(s.badSum) > 100 {
		s.badSum = map[string]badSum{}
	}
	b := s.badSum[want]
	b.n++
	d := 30 * time.Second << min(b.n-1, 5)
	b.until = now.Add(min(d, badSumMax))
	s.badSum[want] = b
}

// badSumWait is how long a snapshot with checksum want still waits.
func (s *Snapshots) badSumWait(want string, now time.Time) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.badSum[want].until.Sub(now)
}

// reject remembers a checksum whose file could not be opened.
func (s *Snapshots) reject(sum string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rejected == nil || len(s.rejected) > 100 {
		s.rejected = map[string]bool{}
	}
	s.rejected[sum] = true
}

func (s *Snapshots) isRejected(sum string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rejected[sum]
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
