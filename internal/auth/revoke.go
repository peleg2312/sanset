package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"log/slog"
	"sync"
	"time"
)

// Sign-out that holds on every api replica (docs/signin.md, "Sign-out").
//
// Each session cookie carries a random id. Sign-out puts the id, with the
// session's expiry, on a revocation list. The replica that signed the user
// out applies it at once; the others read the shared list (a ConfigMap the
// api pods may get and patch) every RevokeRefresh. An entry is dropped when
// its session would have expired anyway, so the list stays small.

// RevokeStore is the shared list: session id -> unix expiry.
type RevokeStore interface {
	// Revoked returns every entry.
	Revoked(ctx context.Context) (map[string]int64, error)
	// Revoke adds entries; it must not remove others' entries.
	Revoke(ctx context.Context, ids map[string]int64) error
	// Forget removes expired entries.
	Forget(ctx context.Context, ids []string) error
}

const (
	// RevokeRefresh is how often a replica reads the shared list: a sign-out
	// on one replica holds on the others within this.
	RevokeRefresh = 5 * time.Second
	// RevokeStale is how long the shared list may be unreadable before
	// settings rights are refused (fail closed for changes only; see Fresh).
	RevokeStale = 2 * time.Minute
	// AdminFor is how long after sign-in the admin flag counts. Group
	// membership is only checked at sign-in (no service account, and no
	// extra password binds: AD locks after 5), so someone removed from the
	// admin group loses settings rights within this.
	AdminFor = 15 * time.Minute
)

// Revocations is one replica's copy of the list.
type Revocations struct {
	Store RevokeStore // nil: this replica only (dev, a single pod)
	now   func() time.Time

	mu      sync.Mutex
	ids     map[string]int64 // revoked id -> unix expiry
	pending map[string]int64 // revoked here, not yet in the store
	lastOK  time.Time        // last good read of the store
	pruned  time.Time
}

func (r *Revocations) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// NewSessionID is a random id for a new session.
func NewSessionID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// Revoke ends session id on this replica at once and adds it to the shared
// list. A store error keeps it pending; Run retries it.
func (r *Revocations) Revoke(ctx context.Context, id string, exp int64) {
	if id == "" || exp <= r.clock().Unix() {
		return
	}
	r.mu.Lock()
	if r.ids == nil {
		r.ids = map[string]int64{}
	}
	r.ids[id] = exp
	if r.Store == nil {
		r.mu.Unlock()
		return
	}
	if r.pending == nil {
		r.pending = map[string]int64{}
	}
	r.pending[id] = exp
	r.mu.Unlock()
	r.flush(ctx)
}

// IsRevoked reports whether id was signed out.
func (r *Revocations) IsRevoked(id string) bool {
	if id == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	exp, ok := r.ids[id]
	return ok && exp > r.clock().Unix()
}

// Fresh reports whether this replica read the shared list lately (always
// true without a store). While it is not, sessions keep working read-only
// but settings rights are refused: a copied cookie whose sign-out this
// replica has not seen cannot change anything. Reads are not refused, so a
// Kubernetes API outage does not sign everyone out of a read-only tool.
func (r *Revocations) Fresh() bool {
	if r == nil || r.Store == nil {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.lastOK.IsZero() && r.clock().Sub(r.lastOK) < RevokeStale
}

func (r *Revocations) flush(ctx context.Context) {
	r.mu.Lock()
	if len(r.pending) == 0 {
		r.mu.Unlock()
		return
	}
	batch := make(map[string]int64, len(r.pending))
	for k, v := range r.pending {
		batch[k] = v
	}
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := r.Store.Revoke(ctx, batch); err != nil {
		slog.Warn("auth: cannot save a sign-out to the shared list; it holds on this pod and is retried", "err", err)
		return
	}
	r.mu.Lock()
	for k := range batch {
		delete(r.pending, k)
	}
	r.mu.Unlock()
}

// Refresh reads the shared list, sends pending sign-outs and drops expired
// entries (from the store at most once a minute).
func (r *Revocations) Refresh(ctx context.Context) error {
	if r.Store == nil {
		r.prune(nil)
		return nil
	}
	r.flush(ctx)
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	got, err := r.Store.Revoked(rctx)
	cancel()
	if err != nil {
		r.prune(nil)
		return err
	}
	r.mu.Lock()
	if r.ids == nil {
		r.ids = map[string]int64{}
	}
	for k, v := range got { // union: entries leave only when they expire
		if v > r.ids[k] {
			r.ids[k] = v
		}
	}
	r.lastOK = r.clock()
	r.mu.Unlock()
	r.prune(got)
	return nil
}

// prune drops expired entries here, and from the store when remote holds some.
func (r *Revocations) prune(remote map[string]int64) {
	now := r.clock()
	r.mu.Lock()
	for k, v := range r.ids {
		if v <= now.Unix() {
			delete(r.ids, k)
		}
	}
	var old []string
	if remote != nil && now.Sub(r.pruned) >= time.Minute {
		for k, v := range remote {
			if v <= now.Unix() {
				old = append(old, k)
			}
		}
		r.pruned = now
	}
	r.mu.Unlock()
	if len(old) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := r.Store.Forget(ctx, old); err != nil {
			slog.Warn("auth: cannot drop expired sign-outs from the shared list", "err", err)
		}
	}
}

// Run refreshes every RevokeRefresh until ctx ends.
func (r *Revocations) Run(ctx context.Context) {
	failing := false
	t := time.NewTicker(RevokeRefresh)
	defer t.Stop()
	for {
		if err := r.Refresh(ctx); err != nil && !failing {
			slog.Warn("auth: cannot read the shared sign-out list; sign-outs on other pods are not seen here until it can be read, settings rights stop after 2 minutes", "err", err)
			failing = true
		} else if err == nil && failing {
			slog.Info("auth: the shared sign-out list can be read again")
			failing = false
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Len is the number of entries held here.
func (r *Revocations) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.ids)
}
