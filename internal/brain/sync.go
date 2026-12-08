package brain

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
)

// Syncer keeps the brain from GitLab, on the active collector only (one
// poller per source). Budget: one branch call every brain.every (default
// 15 minutes, with jitter), one archive download per new commit, never two
// checks at once, "Sync now" at most once a minute. A 429/503 pauses the
// checks for GitLab's Retry-After (at least 5 minutes), doubling while it
// stays busy. The last good bundle is kept on disk and served until a newer
// one reads cleanly, so a GitLab outage never empties the brain.
type Syncer struct {
	Path string // brain.json beside topology.db

	mu       sync.Mutex
	cfg      config.Brain
	st       State
	enc      []byte // st as served
	etag     string
	running  bool
	lastTry  time.Time
	pause    time.Time
	busyWait time.Duration
	calls    int64
	bytes    int64
	kick     chan struct{}
	// needTokens: the bundle came from disk, without the MCP servers' tokens.
	needTokens bool

	// SharedKeyFile is the secret both pods have (the session key file)
	// for the access key when there is no GitLab token (Key).
	SharedKeyFile string
	// ReadToken reads the token file (tests replace it).
	ReadToken func(path string) (string, error)
	// HTTP overrides the client (tests).
	HTTP *http.Client
}

// NewSyncer loads what an earlier run kept at path.
func NewSyncer(path string, c config.Brain) *Syncer {
	s := &Syncer{Path: path, cfg: c.WithDefaults(), kick: make(chan struct{}, 1), ReadToken: readToken}
	if st, err := Load(path); err == nil {
		s.st = *st
		// The copy on disk has no MCP tokens (see finish): read the archive
		// again at the first check to get them back into memory.
		s.needTokens = st.Bundle != nil && len(st.Bundle.Servers) > 0
	}
	s.refreshStatus()
	return s
}

func readToken(p string) (string, error) {
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil // no token: a project GitLab lets anyone on the network read
	}
	return strings.TrimSpace(string(b)), err
}

// AccessKey is what an api replica shows the collector to read the brain
// (it holds the MCP servers' tokens): a hash of the GitLab token both
// mount, so no extra Secret. "" = no token, no check.
func AccessKey(token string) string {
	if token == "" {
		return ""
	}
	h := sha256.Sum256([]byte("sanset-brain\x00" + token))
	return hex.EncodeToString(h[:])
}

// Key is the access key the api replicas send for /brain.json and
// /brain/sync: from the GitLab token, or, when there is none (a project
// that needs no token), from the secret in sharedFile (the sign-in session
// key, mounted in both pods by the chart), so the brain MCP servers'
// tokens are never served to anyone who merely reaches the collector port.
// "" only with neither (dev): then /brain.json is open.
func Key(token, sharedFile string) string {
	if token = strings.TrimSpace(token); token != "" {
		return AccessKey(token)
	}
	if sharedFile == "" {
		return ""
	}
	b, err := os.ReadFile(sharedFile)
	if err != nil {
		return ""
	}
	if sec := strings.TrimSpace(string(b)); sec != "" {
		return AccessKey("shared\x00" + sec)
	}
	return ""
}

// same says whether two configs read the same thing from GitLab.
func same(a, b config.Brain) bool {
	return a.GitLabURL == b.GitLabURL && a.Project == b.Project && a.Ref == b.Ref && a.Plugin == b.Plugin &&
		reflect.DeepEqual(a.Docs, b.Docs) && a.Demo == b.Demo
}

// SetConfig takes a new brain section (Settings, live). A different
// repository, branch or folder is read at once.
func (s *Syncer) SetConfig(c config.Brain) {
	c = c.WithDefaults()
	s.mu.Lock()
	changed := !same(s.cfg, c)
	conn := s.cfg.CAFile != c.CAFile || s.cfg.Insecure != c.Insecure || s.cfg.TokenHeader != c.TokenHeader
	s.cfg = c
	if changed {
		s.st.Bundle = nil
		s.st.Status.Error = ""
		s.pause = time.Time{}
	}
	s.refreshStatus()
	s.mu.Unlock()
	if changed || conn {
		s.Kick(true)
	}
}

// Config is the current brain section.
func (s *Syncer) Config() config.Brain {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// Kick asks for a check now. Unless forced it is refused within a minute
// of the last one (a busy Sync now button must not hammer GitLab).
func (s *Syncer) Kick(force bool) error {
	s.mu.Lock()
	if !force && time.Since(s.lastTry) < time.Minute {
		wait := time.Minute - time.Since(s.lastTry)
		s.mu.Unlock()
		return fmt.Errorf("checked %ds ago; try again in %ds", int(time.Since(s.lastTry).Seconds()), int(wait.Seconds())+1)
	}
	if !force && time.Now().Before(s.pause) {
		until := s.pause
		s.mu.Unlock()
		return fmt.Errorf("GitLab asked SANset to wait; next check at %s", until.Format("15:04"))
	}
	s.mu.Unlock()
	select {
	case s.kick <- struct{}{}:
	default:
	}
	return nil
}

// Run checks GitLab until ctx ends (the collector's term as leader).
func (s *Syncer) Run(ctx context.Context) {
	t := time.NewTimer(5 * time.Second) // first check soon after taking the lease
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.kick:
		}
		if s.due(time.Now()) {
			cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
			if err := s.Once(cctx); err != nil && ctx.Err() == nil {
				slog.Warn("brain sync", "err", err)
			}
			cancel()
		}
		if !t.Stop() {
			select {
			case <-t.C:
			default:
			}
		}
		t.Reset(30 * time.Second)
	}
}

// due says whether a check should run now.
func (s *Syncer) due(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.cfg.On() || s.running || now.Before(s.pause) {
		return false
	}
	if s.st.Bundle == nil && now.Sub(s.lastTry) >= time.Minute {
		return true
	}
	return !now.Before(s.st.Status.NextCheck) || s.st.Status.NextCheck.IsZero()
}

// Once runs one check: the branch head, and the archive if it moved.
func (s *Syncer) Once(ctx context.Context) error {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return errors.New("a check is already running")
	}
	s.running = true
	c := s.cfg
	have := ""
	if s.st.Bundle != nil && !s.needTokens {
		have = s.st.Bundle.Commit
	}
	s.lastTry = time.Now()
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
	}()
	if c.Demo {
		b, err := SampleBundle()
		s.finish(c, b, nil, 0, 0, 0, err)
		return err
	}
	t0 := time.Now()
	tok, err := s.ReadToken(c.TokenFile)
	if err != nil {
		s.finish(c, nil, nil, 0, 0, 0, fmt.Errorf("token file %s: %w", c.TokenFile, err))
		return err
	}
	hc := s.HTTP
	if hc == nil {
		if hc, err = HTTPClient(c.CAFile, c.Insecure, 2*time.Minute); err != nil {
			s.finish(c, nil, nil, 0, 0, 0, err)
			return err
		}
	}
	g := NewGitLab(c, tok, hc)
	head, err := g.Head(ctx)
	var b *Bundle
	if err == nil && head.ID != have {
		b, err = g.Archive(ctx, head.ID, c.Plugin, c.Docs)
		if b != nil {
			b.Project, b.Ref, b.Commit = c.Project, c.Ref, head.ID
			b.CommittedAt, b.Message, b.Author = head.CommittedAt, head.Title, head.AuthorName
		}
	}
	s.finish(c, b, head, g.Calls, g.Bytes, time.Since(t0), err)
	return err
}

// finish records a check's result.
func (s *Syncer) finish(c config.Brain, b *Bundle, head *Commit, calls, n int64, d time.Duration, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !same(c, s.cfg) {
		return // the settings changed while it ran; the next check reads the new repository
	}
	now := time.Now()
	s.calls += calls
	s.bytes += n
	st := &s.st.Status
	st.LastCheck = now
	var busy *BusyError
	switch {
	case errors.As(err, &busy):
		s.busyWait = max(busy.RetryAfter, min(2*s.busyWait, 2*time.Hour), 5*time.Minute)
		s.pause = now.Add(s.busyWait)
		st.Error = "GitLab is busy: " + err.Error()
	case err != nil:
		st.Error = err.Error()
	default:
		s.busyWait = 0
		st.Error = ""
		st.LastSuccess = now
		if b != nil {
			if s.st.Bundle == nil || s.st.Bundle.Commit != b.Commit {
				st.LastChange = now
			}
			s.st.Bundle = b
			s.needTokens = false
			slog.Info("brain: new commit", "project", c.Project, "commit", short(b.Commit), "skills", b.Count("skill"), "agents", b.Count("agent"), "servers", len(b.Servers), "notes", b.Count("knowledge")+b.Count("rules"))
		}
	}
	jitter := time.Duration(rand.Int64N(int64(c.Every.Duration/10) + 1))
	st.NextCheck = now.Add(c.Every.Duration + jitter)
	if s.pause.After(st.NextCheck) {
		st.NextCheck = s.pause
	}
	objects := 0
	if s.st.Bundle != nil {
		objects = len(s.st.Bundle.Files)
	}
	if !c.Demo {
		metrics.RecordPull(metrics.PullResult{Source: "brain", Instance: c.Project, Duration: d, Objects: objects, Bytes: n, Calls: calls, Progress: 1, OK: err == nil,
			Interval: c.Every.Duration + c.Every.Duration/10}) // with its jitter
		if head != nil {
			metrics.Gauge(fmt.Sprintf(`sanset_brain_commit_timestamp{instance=%q}`, c.Project), float64(head.CommittedAt.Unix()))
		}
	}
	s.refreshStatus()
	if werr := Save(s.Path, withoutTokens(&s.st)); werr != nil {
		slog.Warn("brain: keep on disk", "path", s.Path, "err", werr)
	}
}

func short(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

// refreshStatus copies the config into the status and re-encodes what is
// served (mu held, or not yet shared).
func (s *Syncer) refreshStatus() {
	st := &s.st.Status
	st.On, st.GitLab, st.Project, st.Ref, st.Demo = s.cfg.On(), s.cfg.GitLabURL, s.cfg.Project, s.cfg.Ref, s.cfg.Demo
	st.Calls, st.Bytes = s.calls, s.bytes
	if !st.On {
		s.st.Bundle = nil
		st.Error = ""
	}
	s.enc, _ = json.Marshal(&s.st)
	h := sha256.Sum256(s.enc)
	s.etag = `"` + hex.EncodeToString(h[:12]) + `"`
}

// State returns a copy of the current state (for tests and the dev api).
func (s *Syncer) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st
}

// ServeHTTP serves the state to the api replicas (GET /brain.json): only
// to a caller with the access key, since the bundle carries the MCP
// servers' tokens; ETag so an unchanged brain costs nothing.
func (s *Syncer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	c := s.cfg
	enc, etag := s.enc, s.etag
	s.mu.Unlock()
	if !s.authorized(c, r) {
		http.Error(w, "brain: wrong or missing access key", http.StatusForbidden)
		return
	}
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-store")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(enc)
}

// Authorized says whether a request carries the access key.
func (s *Syncer) Authorized(r *http.Request) bool { return s.authorized(s.Config(), r) }

func (s *Syncer) authorized(c config.Brain, r *http.Request) bool {
	key := s.key(c)
	return key == "" || constEq(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), key)
}

func (s *Syncer) key(c config.Brain) string {
	if c.Demo {
		return ""
	}
	tok, _ := s.ReadToken(c.TokenFile)
	return Key(tok, s.SharedKeyFile)
}

func constEq(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	var v byte
	for i := 0; i < len(a); i++ {
		v |= a[i] ^ b[i]
	}
	return v == 0
}

// withoutTokens is the state as kept on disk: the MCP servers' headers
// (their bearer tokens) stay in memory only. GitLab holds them; a restart
// reads the archive again.
func withoutTokens(st *State) *State {
	if st.Bundle == nil {
		return st
	}
	b := *st.Bundle
	b.Servers = make([]Server, len(st.Bundle.Servers))
	for i, sv := range st.Bundle.Servers {
		sv.Headers = nil
		b.Servers[i] = sv
	}
	return &State{Status: st.Status, Bundle: &b}
}
