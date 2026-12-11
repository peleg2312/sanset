package api

// Team state in its own store (docs/triage.md). Triage marks (ack, assign,
// snooze), maintenance windows and their audit trail used to live in the
// Settings overlay, one 900 KB ConfigMap with at most 3,000 marks, which a
// helm rollback could bring back in an old copy. Now they live in 8 shards:
// ConfigMaps <release>-team-0 ... -7 made by the api itself (never Helm),
// or files team-0.json ... next to the overlay, or memory in the browser
// demo. A mark lives in the shard its key hashes to; windows live in shard
// 0, with the record of the one-time move from the overlay. Each change
// touches one shard, read and written back at the version just read, so
// three api replicas never lose each other's changes. Every replica reads
// all shards every 30 s; the one that saved sees its change at once.

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

// TeamShards is how many shards the team store has (fixed: the chart's
// Role names each ConfigMap).
const TeamShards = teamShards

const (
	teamShards = 8
	// maxTeamShardBytes keeps a shard under a ConfigMap's 1 MiB with room
	// for metadata. Shards are gzipped JSON: 20,000 marks take about a
	// tenth of the 8 shards (TestTeamStore20kMarks).
	maxTeamShardBytes = 900 << 10
	maxTeamAuditShard = 1000 // newest audit lines kept per shard (also keep_days)
	teamPoll          = 30 * time.Second
	teamCompactEvery  = time.Hour
	teamOverlayEvery  = 5 * time.Minute
	teamFormat        = 1
)

// TeamStore keeps the triage state in shards.
type TeamStore struct {
	Shards   []SettingsStore // teamShards stores
	KeepDays int             // config api.team_store.keep_days
	IdleDays int             // config api.team_store.idle_days
	// Legacy reads the triage the overlay (or config.yaml) holds now, with
	// whether the overlay has a triage section; nil: nothing to move.
	Legacy func(ctx context.Context) (t config.Triage, inOverlay bool, err error)
	// ClearLegacy removes the overlay's triage section if its content still
	// hashes to sum (nothing written meanwhile).
	ClearLegacy func(ctx context.Context, sum string) error
	// Open lists what setup checks see now, for closing marks whose
	// finding is gone: the checks that ran and the finding keys. ok false:
	// no topology yet.
	Open func(ctx context.Context) (ran map[string]bool, keys map[string]bool, ok bool)

	ready atomic.Bool
	mu    sync.Mutex // the cache below
	docs  [teamShards]*teamDoc
	vers  [teamShards]string
	sizes [teamShards]int
	err   string    // the last read or move error, for Settings > System
	compd time.Time // last compaction
}

// teamDoc is one shard.
type teamDoc struct {
	Format  int                  `json:"format"`
	Shard   int                  `json:"shard"`
	Marks   []config.TriageMark  `json:"marks,omitempty"`
	Windows []config.MaintWindow `json:"windows,omitempty"` // shard 0
	Audit   []config.TriageEvent `json:"audit,omitempty"`   // newest last
	// Gone: setup-check marks whose finding is no longer found, since when
	// (RFC 3339); dropped after keep_days, forgotten when it comes back.
	Gone map[string]string `json:"gone,omitempty"`
	// Moved: the one-time move from the overlay (shard 0). Its presence
	// means the store is in charge.
	Moved *teamMove `json:"moved,omitempty"`
}

type teamMove struct {
	At      string `json:"at"`
	From    string `json:"from"` // "settings overlay", "config.yaml" or "nothing to move"
	Marks   int    `json:"marks"`
	Windows int    `json:"windows"`
	// OverlaySum is the hash of the overlay triage last taken in; a later
	// different one (an old pod saved during the roll) is merged again.
	OverlaySum string `json:"overlay_sum,omitempty"`
	Cleared    string `json:"cleared,omitempty"` // when the overlay's triage section was removed
}

// errTeamBad is a change the store refuses (400), errTeamFull 413.
type errTeamBad struct{ error }
type errTeamFull struct{ error }

// teamShardOf: windows in shard 0, a mark in the shard its key hashes to.
func teamShardOf(key string) int {
	if key == "" || strings.HasPrefix(key, "window:") {
		return 0
	}
	h := fnv.New32a()
	h.Write([]byte(key))
	return int(h.Sum32() % teamShards)
}

// encodeTeam: base64 of gzipped JSON (ConfigMap values are text).
func encodeTeam(d *teamDoc) ([]byte, error) {
	var buf bytes.Buffer
	b64 := base64.NewEncoder(base64.StdEncoding, &buf)
	zw := gzip.NewWriter(b64)
	if err := json.NewEncoder(zw).Encode(d); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	if err := b64.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// decodeTeam reads what encodeTeam wrote; plain JSON (a hand-edited file)
// is accepted too; empty is an empty shard.
func decodeTeam(data []byte, shard int) (*teamDoc, error) {
	data = bytes.TrimSpace(data)
	d := &teamDoc{Format: teamFormat, Shard: shard}
	if len(data) == 0 {
		return d, nil
	}
	if data[0] != '{' {
		zr, err := gzip.NewReader(base64.NewDecoder(base64.StdEncoding, bytes.NewReader(data)))
		if err != nil {
			return nil, fmt.Errorf("team shard %d: %w", shard, err)
		}
		defer zr.Close()
		if data, err = io.ReadAll(io.LimitReader(zr, 64<<20)); err != nil {
			return nil, fmt.Errorf("team shard %d: %w", shard, err)
		}
	}
	if err := json.Unmarshal(data, d); err != nil {
		return nil, fmt.Errorf("team shard %d: %w", shard, err)
	}
	if d.Format > teamFormat {
		return nil, fmt.Errorf("team shard %d: written by a newer SANset (format %d)", shard, d.Format)
	}
	d.Shard = shard
	return d, nil
}

// Ready: the store is in charge (moved and read).
func (ts *TeamStore) Ready() bool { return ts != nil && ts.ready.Load() }

func (ts *TeamStore) where() string {
	if len(ts.Shards) == 0 {
		return ""
	}
	w := ts.Shards[0].Where()
	return strings.Replace(w, "team-0", "team-0 ... -"+fmt.Sprint(teamShards-1), 1)
}

// refresh reads every shard; changed reports whether any shard's version
// moved since the last read.
func (ts *TeamStore) refresh(ctx context.Context) (changed bool, err error) {
	var docs [teamShards]*teamDoc
	var vers [teamShards]string
	var sizes [teamShards]int
	for i, st := range ts.Shards {
		data, ver, err := st.Read(ctx)
		if err != nil {
			ts.setErr(err)
			return false, err
		}
		d, err := decodeTeam(data, i)
		if err != nil {
			ts.setErr(err)
			return false, err
		}
		docs[i], vers[i], sizes[i] = d, ver, len(data)
	}
	ts.mu.Lock()
	changed = vers != ts.vers || ts.docs[0] == nil
	ts.docs, ts.vers, ts.sizes = docs, vers, sizes
	ts.err = ""
	ts.mu.Unlock()
	return changed, nil
}

func (ts *TeamStore) setErr(err error) {
	ts.mu.Lock()
	ts.err = err.Error()
	ts.mu.Unlock()
}

// Triage merges the shards as pages use it: all marks, the windows, and
// the newest audit lines.
func (ts *TeamStore) Triage() config.Triage {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	var t config.Triage
	for _, d := range ts.docs {
		if d == nil {
			continue
		}
		t.Marks = append(t.Marks, d.Marks...)
		t.Windows = append(t.Windows, d.Windows...)
		t.Audit = append(t.Audit, d.Audit...)
	}
	slices.SortFunc(t.Marks, func(a, b config.TriageMark) int { return cmp.Compare(a.Key, b.Key) })
	slices.SortStableFunc(t.Audit, func(a, b config.TriageEvent) int { return cmp.Compare(a.At, b.At) })
	if n := len(t.Audit); n > config.MaxTriageAudit {
		t.Audit = t.Audit[n-config.MaxTriageAudit:]
	}
	return t
}

// update reads shard i, lets fn change it, compacts it and writes it back
// at the version read; a write in between is read again and retried.
// fn returns false when nothing changed (no write).
func (ts *TeamStore) update(ctx context.Context, i int, now time.Time, fn func(d *teamDoc) (bool, error)) error {
	st := ts.Shards[i]
	for try := 0; ; try++ {
		data, ver, err := st.Read(ctx)
		if err != nil {
			return err
		}
		d, err := decodeTeam(data, i)
		if err != nil {
			return err
		}
		ch, err := fn(d)
		if err != nil {
			return err
		}
		if !ch {
			ts.keep(i, d, ver, len(data))
			return nil
		}
		ts.compactDoc(d, now)
		d.Format, d.Shard = teamFormat, i
		out, err := encodeTeam(d)
		if err != nil {
			return err
		}
		if len(out) > maxTeamShardBytes {
			return errTeamFull{fmt.Errorf("team state shard %d would take %d KiB, at most %d KiB fit one ConfigMap: lower api.team_store.keep_days or remove old marks", i, len(out)>>10, maxTeamShardBytes>>10)}
		}
		nv, err := st.Write(ctx, out, ver)
		if errors.Is(err, ErrSettingsConflict) && try < 15 {
			// another replica saved this shard: read again, after a short random pause
			time.Sleep(time.Duration(rand.IntN(20*min(try+1, 5))) * time.Millisecond)
			continue
		}
		if err != nil {
			return err
		}
		ts.keep(i, d, nv, len(out))
		return nil
	}
}

func (ts *TeamStore) keep(i int, d *teamDoc, ver string, size int) {
	ts.mu.Lock()
	ts.docs[i], ts.vers[i], ts.sizes[i] = d, ver, size
	ts.mu.Unlock()
}

// compactDoc drops what is over (docs/triage.md, Storage): windows ended
// over keep_days ago, snoozes over a week past, setup-check marks whose
// finding has been gone keep_days, root cause and drift marks idle
// idle_days and not snoozed, empty marks, and audit lines over keep_days
// (at most maxTeamAuditShard per shard).
func (ts *TeamStore) compactDoc(d *teamDoc, now time.Time) {
	keep := time.Duration(cmp.Or(ts.KeepDays, 30)) * 24 * time.Hour
	idle := time.Duration(cmp.Or(ts.IdleDays, 90)) * 24 * time.Hour
	d.Windows = slices.DeleteFunc(d.Windows, func(w config.MaintWindow) bool {
		_, to, err := w.Times()
		return err == nil && now.Sub(to) > keep
	})
	for i := range d.Marks {
		if u, err := time.Parse(time.RFC3339, d.Marks[i].SnoozeUntil); err == nil && now.Sub(u) > 7*24*time.Hour {
			d.Marks[i].SnoozeUntil = ""
		}
	}
	d.Marks = slices.DeleteFunc(d.Marks, func(m config.TriageMark) bool {
		if m.Empty() {
			return true
		}
		if since, ok := d.Gone[m.Key]; ok {
			t, err := time.Parse(time.RFC3339, since)
			return err == nil && now.Sub(t) > keep
		}
		if strings.HasPrefix(m.Key, "check:") {
			return false // closed only when its finding is gone (Gone)
		}
		if u, err := time.Parse(time.RFC3339, m.SnoozeUntil); err == nil && u.After(now) {
			return false
		}
		at, err := time.Parse(time.RFC3339, m.At)
		return err == nil && now.Sub(at) > idle
	})
	if len(d.Gone) > 0 {
		have := make(map[string]bool, len(d.Marks))
		for _, m := range d.Marks {
			have[m.Key] = true
		}
		for k := range d.Gone {
			if !have[k] {
				delete(d.Gone, k)
			}
		}
	}
	cut := now.Add(-keep).Format(time.RFC3339)
	d.Audit = slices.DeleteFunc(d.Audit, func(e config.TriageEvent) bool { return e.At != "" && e.At < cut })
	if n := len(d.Audit); n > maxTeamAuditShard {
		d.Audit = d.Audit[n-maxTeamAuditShard:]
	}
}

// ---- the one-time move from the overlay ----

func triageSum(t config.Triage) string {
	b, _ := json.Marshal(t)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:8])
}

// mergeTriage takes in src's items the shard lacks, or has older: marks by
// key and last change, windows by id, audit lines not yet there. It is
// idempotent, so a move cut short, or run by two replicas at once, is safe.
func mergeTriage(d *teamDoc, src config.Triage) bool {
	changed := false
	idx := make(map[string]int, len(d.Marks))
	for i, m := range d.Marks {
		idx[m.Key] = i
	}
	for _, m := range src.Marks {
		if m.Key == "" || teamShardOf(m.Key) != d.Shard || m.Empty() {
			continue
		}
		if i, ok := idx[m.Key]; !ok {
			idx[m.Key] = len(d.Marks)
			d.Marks = append(d.Marks, m)
			changed = true
		} else if m.At > d.Marks[i].At {
			d.Marks[i] = m
			changed = true
		}
	}
	if d.Shard == 0 {
		for _, w := range src.Windows {
			i := slices.IndexFunc(d.Windows, func(x config.MaintWindow) bool { return x.ID == w.ID })
			switch {
			case i < 0:
				d.Windows = append(d.Windows, w)
				changed = true
			case w.At > d.Windows[i].At:
				d.Windows[i] = w
				changed = true
			}
		}
	}
	seen := make(map[config.TriageEvent]bool, len(d.Audit))
	for _, e := range d.Audit {
		seen[e] = true
	}
	for _, e := range src.Audit {
		if !seen[e] && teamShardOf(e.Key) == d.Shard {
			seen[e] = true
			d.Audit = append(d.Audit, e)
			changed = true
		}
	}
	if changed {
		slices.SortStableFunc(d.Audit, func(a, b config.TriageEvent) int { return cmp.Compare(a.At, b.At) })
	}
	return changed
}

// Move takes the overlay's (or config.yaml's) triage into the shards once:
// shards 1-7 first, shard 0 last with the record, which is what makes the
// store in charge. Then the overlay's triage section is cleared. Later
// calls only take in what an old pod still wrote to the overlay during
// the roll (or a rollback brought back), and clear it again.
func (ts *TeamStore) Move(ctx context.Context, now time.Time) error {
	if _, err := ts.refresh(ctx); err != nil {
		return err
	}
	ts.mu.Lock()
	moved := ts.docs[0].Moved
	ts.mu.Unlock()
	if ts.Legacy == nil {
		if moved == nil {
			return ts.update(ctx, 0, now, func(d *teamDoc) (bool, error) {
				if d.Moved != nil {
					return false, nil
				}
				d.Moved = &teamMove{At: now.Format(time.RFC3339), From: "nothing to move"}
				return true, nil
			})
		}
		return nil
	}
	legacy, inOverlay, err := ts.Legacy(ctx)
	if err != nil {
		return fmt.Errorf("team state: reading the overlay: %w", err)
	}
	sum := triageSum(legacy)
	if moved != nil && (!inOverlay || moved.OverlaySum == sum) {
		if inOverlay {
			return ts.clear(ctx, sum, now)
		}
		return nil
	}
	from := "config.yaml"
	if inOverlay {
		from = "settings overlay"
	}
	if moved != nil {
		from = "settings overlay (written after the move)"
	}
	if len(legacy.Marks) == 0 && len(legacy.Windows) == 0 && len(legacy.Audit) == 0 && moved == nil {
		from = "nothing to move"
	}
	for i := 1; i < teamShards; i++ {
		if err := ts.update(ctx, i, now, func(d *teamDoc) (bool, error) { return mergeTriage(d, legacy), nil }); err != nil {
			return fmt.Errorf("team state: moving into shard %d: %w", i, err)
		}
	}
	if err := ts.update(ctx, 0, now, func(d *teamDoc) (bool, error) {
		ch := mergeTriage(d, legacy)
		if d.Moved == nil {
			d.Moved = &teamMove{At: now.Format(time.RFC3339), From: from, Marks: len(legacy.Marks), Windows: len(legacy.Windows)}
			ch = true
		} else if d.Moved.OverlaySum != sum && inOverlay {
			d.Moved.From = from
			ch = true
		}
		if inOverlay && d.Moved.OverlaySum != sum {
			d.Moved.OverlaySum = sum
			ch = true
		}
		return ch, nil
	}); err != nil {
		return fmt.Errorf("team state: moving into shard 0: %w", err)
	}
	// Check every moved mark is there before the overlay copy goes.
	if _, err := ts.refresh(ctx); err != nil {
		return err
	}
	have := map[string]bool{}
	for _, m := range ts.Triage().Marks {
		have[m.Key] = true
	}
	want := &teamDoc{Marks: slices.Clone(legacy.Marks)}
	ts.compactDoc(want, now) // what compaction drops at once is not missing
	for _, m := range want.Marks {
		if !have[m.Key] {
			return fmt.Errorf("team state: mark %q missing after the move; the overlay copy is kept", m.Key)
		}
	}
	slog.Info("team state moved to its own store", "from", from, "marks", len(legacy.Marks), "windows", len(legacy.Windows), "store", ts.where())
	if inOverlay {
		return ts.clear(ctx, sum, now)
	}
	return nil
}

// clear removes the overlay's triage section and notes when.
func (ts *TeamStore) clear(ctx context.Context, sum string, now time.Time) error {
	if ts.ClearLegacy == nil {
		return nil
	}
	if err := ts.ClearLegacy(ctx, sum); err != nil {
		return fmt.Errorf("team state: clearing the overlay's old triage: %w", err)
	}
	return ts.update(ctx, 0, now, func(d *teamDoc) (bool, error) {
		if d.Moved == nil {
			return false, nil
		}
		d.Moved.Cleared = now.Format(time.RFC3339)
		return true, nil
	})
}

// Compact closes setup-check marks whose finding is gone (and reopens them
// when it is back) and compacts every shard.
func (ts *TeamStore) Compact(ctx context.Context, now time.Time) error {
	var ran, keys map[string]bool
	ok := false
	if ts.Open != nil {
		ran, keys, ok = ts.Open(ctx)
	}
	stamp := now.Format(time.RFC3339)
	for i := range ts.Shards {
		err := ts.update(ctx, i, now, func(d *teamDoc) (bool, error) {
			before, _ := json.Marshal(d)
			if ok {
				for _, m := range d.Marks {
					check, _, isCheck := strings.Cut(strings.TrimPrefix(m.Key, "check:"), "|")
					if !strings.HasPrefix(m.Key, "check:") || !isCheck || !ran[check] {
						continue
					}
					switch _, gone := d.Gone[m.Key]; {
					case keys[m.Key] && gone:
						delete(d.Gone, m.Key)
					case !keys[m.Key] && !gone:
						if d.Gone == nil {
							d.Gone = map[string]string{}
						}
						d.Gone[m.Key] = stamp
					}
				}
			}
			ts.compactDoc(d, now)
			after, _ := json.Marshal(d)
			return !bytes.Equal(before, after), nil
		})
		if err != nil {
			return err
		}
	}
	ts.mu.Lock()
	ts.compd = now
	ts.mu.Unlock()
	return nil
}

// ---- the server side ----

// StartTeam moves the triage state into the team store (once) and reads
// it; with run it then keeps reading every 30 s, compacts hourly and
// checks the overlay every 5 minutes. Until the move succeeds the overlay
// stays in charge and the move is retried.
func (s *Server) StartTeam(ctx context.Context, run bool) {
	ts := s.Team
	if ts == nil {
		return
	}
	try := func() bool {
		now := time.Now().UTC().Truncate(time.Second)
		if err := ts.Move(ctx, now); err != nil {
			ts.setErr(err)
			slog.Error("team state: move from the overlay", "err", err)
			return false
		}
		if ts.ready.CompareAndSwap(false, true) {
			_ = ts.Compact(ctx, now)
		}
		s.setTriage(ts.Triage())
		return true
	}
	ok := try()
	if !run {
		return
	}
	go func() {
		tick := time.NewTicker(teamPoll)
		defer tick.Stop()
		lastOv, lastComp := time.Now(), time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			if !ok {
				ok = try()
				continue
			}
			now := time.Now().UTC().Truncate(time.Second)
			if time.Since(lastOv) >= teamOverlayEvery {
				lastOv = time.Now()
				if err := ts.Move(ctx, now); err != nil {
					slog.Warn("team state: overlay check", "err", err)
				}
			}
			if time.Since(lastComp) >= teamCompactEvery+time.Duration(rand.IntN(300))*time.Second {
				lastComp = time.Now()
				if err := ts.Compact(ctx, now); err != nil {
					slog.Warn("team state: compaction", "err", err)
				}
			}
			if ch, err := ts.refresh(ctx); err != nil {
				slog.Warn("team state: read", "err", err)
			} else if ch {
				s.setTriage(ts.Triage())
			}
		}
	}()
}

// teamLegacy is TeamStore.Legacy for a Server: the triage in effect from
// the overlay over config.yaml, and whether the overlay has a section.
func (s *Server) teamLegacy(ctx context.Context) (config.Triage, bool, error) {
	if s.Settings == nil {
		return config.Triage{}, false, nil
	}
	base, ov, _, err := s.readSettings(ctx)
	if err != nil {
		return config.Triage{}, false, err
	}
	return ov.Apply(base).API.Triage, ov.Triage != nil, nil
}

// teamClearLegacy is TeamStore.ClearLegacy: remove the overlay's triage
// section if it still holds what was moved.
func (s *Server) teamClearLegacy(ctx context.Context, sum string) error {
	sc := s.Settings
	if sc == nil {
		return nil
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	for try := 0; try < 4; try++ {
		base, ov, ver, err := s.readSettings(ctx)
		if err != nil {
			return err
		}
		if ov.Triage == nil {
			return nil
		}
		if triageSum(ov.Apply(base).API.Triage) != sum {
			return errors.New("the overlay's triage changed meanwhile; taken in at the next check")
		}
		ov.Triage = nil
		data, err := config.MarshalOverlay(ov)
		if err != nil {
			return err
		}
		if _, err = sc.Store.Write(ctx, data, ver); errors.Is(err, ErrSettingsConflict) {
			continue
		}
		return err
	}
	return ErrSettingsConflict
}

// teamOpen is TeamStore.Open: the setup checks that ran and their finding
// keys in the current topology.
func (s *Server) teamOpen(ctx context.Context) (map[string]bool, map[string]bool, bool) {
	if s.Snaps == nil {
		return nil, nil, false
	}
	t, err := s.Snaps.Get()
	if err != nil {
		return nil, nil, false
	}
	res, err := t.CheckResults(ctx)
	if err != nil {
		return nil, nil, false
	}
	fs, err := t.Findings(ctx, "")
	if err != nil {
		return nil, nil, false
	}
	ran := map[string]bool{}
	for _, r := range res {
		if r.Ran {
			ran[r.ID] = true
		}
	}
	keys := make(map[string]bool, len(fs))
	for _, f := range fs {
		keys[findingKey(f.Check, f.Object)] = true
	}
	return ran, keys, true
}

// NewTeamStore wires a team store to this server's overlay and topology.
func (s *Server) NewTeamStore(shards []SettingsStore, c config.TeamStore) *TeamStore {
	c = c.WithDefaults()
	return &TeamStore{Shards: shards, KeepDays: c.KeepDays, IdleDays: c.IdleDays,
		Legacy: s.teamLegacy, ClearLegacy: s.teamClearLegacy, Open: s.teamOpen}
}

// postTeamTriage makes one change in the shard it belongs to.
func (s *Server) postTeamTriage(ctx context.Context, in triageReq, user string, now time.Time) (config.Triage, string, error) {
	ts := s.Team
	key := strings.TrimSpace(in.Key)
	if in.Action == "window" || in.Action == "unwindow" {
		key = ""
	}
	var what string
	err := ts.update(ctx, teamShardOf(key), now, func(d *teamDoc) (bool, error) {
		t := config.Triage{Marks: d.Marks, Windows: d.Windows, Audit: d.Audit}
		w, err := applyTriage(&t, in, user, now)
		if err != nil {
			return false, errTeamBad{err}
		}
		// The overlay's count limits do not apply: check the rest.
		chk := t
		chk.Marks = nil
		if err := chk.Validate(); err != nil {
			return false, errTeamBad{err}
		}
		for _, m := range t.Marks {
			if m.SnoozeUntil != "" {
				if _, err := time.Parse(time.RFC3339, m.SnoozeUntil); err != nil {
					return false, errTeamBad{fmt.Errorf("triage %s: snooze_until: %w", m.Key, err)}
				}
			}
		}
		if d.Gone != nil {
			delete(d.Gone, in.Key) // touched again: it counts as open until the next check
		}
		d.Marks, d.Windows, d.Audit, what = t.Marks, t.Windows, t.Audit, w
		return true, nil
	})
	if err != nil {
		return config.Triage{}, "", err
	}
	t := ts.Triage()
	s.setTriage(t)
	return t, what, nil
}

func teamErrStatus(err error) int {
	var bad errTeamBad
	var full errTeamFull
	switch {
	case errors.As(err, &bad):
		return http.StatusBadRequest
	case errors.As(err, &full):
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusBadGateway
}

// ---- usage, for Settings > System ----

// TeamUsage is what the team store holds.
type TeamUsage struct {
	Where     string          `json:"where"`
	Ready     bool            `json:"ready"`
	Marks     int             `json:"marks"`
	Windows   int             `json:"windows"`
	Audit     int             `json:"audit"`
	Gone      int             `json:"gone"` // check marks whose finding is gone, dropped after keep_days
	Bytes     int             `json:"bytes"`
	MaxBytes  int             `json:"max_bytes"` // all shards
	Fullest   int             `json:"fullest_pct"`
	KeepDays  int             `json:"keep_days"`
	IdleDays  int             `json:"idle_days"`
	Compacted string          `json:"compacted,omitempty"`
	Moved     *teamMove       `json:"moved,omitempty"`
	Error     string          `json:"error,omitempty"`
	Shards    []TeamShardSize `json:"shards"`
}

// TeamShardSize is one shard's use.
type TeamShardSize struct {
	Shard int `json:"shard"`
	Marks int `json:"marks"`
	Bytes int `json:"bytes"`
}

// Usage counts what each shard holds now.
func (ts *TeamStore) Usage() *TeamUsage {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	u := &TeamUsage{Where: ts.where(), Ready: ts.ready.Load(), MaxBytes: teamShards * maxTeamShardBytes,
		KeepDays: cmp.Or(ts.KeepDays, 30), IdleDays: cmp.Or(ts.IdleDays, 90), Error: ts.err, Shards: []TeamShardSize{}}
	if !ts.compd.IsZero() {
		u.Compacted = ts.compd.Format(time.RFC3339)
	}
	for i, d := range ts.docs {
		if d == nil {
			continue
		}
		u.Marks += len(d.Marks)
		u.Windows += len(d.Windows)
		u.Audit += len(d.Audit)
		u.Gone += len(d.Gone)
		u.Bytes += ts.sizes[i]
		u.Fullest = max(u.Fullest, ts.sizes[i]*100/maxTeamShardBytes)
		u.Shards = append(u.Shards, TeamShardSize{Shard: i, Marks: len(d.Marks), Bytes: ts.sizes[i]})
		if d.Moved != nil {
			mv := *d.Moved
			u.Moved = &mv
		}
	}
	return u
}

// getTeamStore: GET /api/triage/store, the team store's use (Settings > System).
func (s *Server) getTeamStore(w http.ResponseWriter, r *http.Request) {
	if s.Team == nil {
		writeJSON(w, &TeamUsage{Where: "the Settings overlay (no team store in this build)", Shards: []TeamShardSize{}})
		return
	}
	writeJSON(w, s.Team.Usage())
}
