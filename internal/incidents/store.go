package incidents

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"time"
)

// Store keeps the state as one document: a Kubernetes ConfigMap shared by
// the api replicas, a file, or memory (demo, tests). Version is opaque; a
// Write with a stale version fails with an error ErrConflict matches.
// internal/api's ConfigMapStore, FileStore and MemStore satisfy it.
type Store interface {
	Read(ctx context.Context) (data []byte, version string, err error)
	Write(ctx context.Context, data []byte, version string) (newVersion string, err error)
	Where() string
}

// IsConflict reports whether a Store write failed because someone wrote in
// between: its error is ErrConflict for errors.Is (api.ErrSettingsConflict
// is; a match on its words broke when they were reworded).
func IsConflict(err error) bool {
	return errors.Is(err, ErrConflict)
}

// ErrConflict: the document changed since it was read.
var ErrConflict = errors.New("incidents: state changed since it was read")

// Encode writes the state as base64 of gzipped JSON: ConfigMap values are
// text, and a bad day's few hundred incidents stay far under its 1 MiB.
func Encode(st *State) ([]byte, error) {
	var buf bytes.Buffer
	b64 := base64.NewEncoder(base64.StdEncoding, &buf)
	zw := gzip.NewWriter(b64)
	if err := json.NewEncoder(zw).Encode(st); err != nil {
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

// Decode reads what Encode wrote; empty data is an empty state. Plain JSON
// is accepted too (a hand-written file).
func Decode(data []byte) (*State, error) {
	data = bytes.TrimSpace(data)
	st := &State{}
	if len(data) == 0 {
		return st, nil
	}
	if data[0] == '{' {
		return st, json.Unmarshal(data, st)
	}
	zr, err := gzip.NewReader(base64.NewDecoder(base64.StdEncoding, bytes.NewReader(data)))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	b, err := io.ReadAll(io.LimitReader(zr, 64<<20))
	if err != nil {
		return nil, err
	}
	return st, json.Unmarshal(b, st)
}

// Engine reads and updates the state in its Store, safely across replicas:
// every update reads, changes and writes with the version it read, and
// retries on a conflict.
type Engine struct {
	Store  Store
	Self   string // this replica (pod name)
	Params Params
	// Lease is how long a replica that computed signals stays their only
	// computer (5 minutes). See Claim.
	Lease time.Duration
	// ReadEvery: List serves the last read state this long (30 s).
	ReadEvery time.Duration
	// MaxBytes bounds the stored document (512 KiB): a ConfigMap holds at
	// most 1 MiB, and Helm keeps a copy of it in its release Secret (also
	// 1 MiB, with the whole chart). Past it the oldest closed incidents go.
	MaxBytes int

	mu     sync.Mutex
	cur    *State
	readAt time.Time
	upMu   sync.Mutex // one update at a time in this process
}

// Get returns the state, read again when older than ReadEvery. The result
// is shared: do not change it.
func (e *Engine) Get(ctx context.Context) (*State, error) {
	every := e.ReadEvery
	if every <= 0 {
		every = 30 * time.Second
	}
	e.mu.Lock()
	if e.cur != nil && time.Since(e.readAt) < every {
		st := e.cur
		e.mu.Unlock()
		return st, nil
	}
	e.mu.Unlock()
	data, _, err := e.Store.Read(ctx)
	if err != nil {
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.cur != nil {
			return e.cur, nil // keep serving the last state
		}
		return nil, err
	}
	st, err := Decode(data)
	if err != nil {
		return nil, err
	}
	e.keep(st)
	return st, nil
}

// Cached is the last state read or written, nil before the first.
func (e *Engine) Cached() *State {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cur
}

func (e *Engine) keep(st *State) {
	e.mu.Lock()
	e.cur, e.readAt = st, time.Now()
	e.mu.Unlock()
}

// Update reads the state, runs fn on a private copy and writes it when fn
// returns true. A conflict reruns fn on the newer state (up to 5 times).
func (e *Engine) Update(ctx context.Context, fn func(st *State) (bool, error)) (*State, error) {
	e.upMu.Lock()
	defer e.upMu.Unlock()
	var err error
	for try := 0; try < 5; try++ {
		var data []byte
		var ver string
		data, ver, err = e.Store.Read(ctx)
		if err != nil {
			return nil, err
		}
		st, derr := Decode(data)
		if derr != nil {
			return nil, derr
		}
		ok, ferr := fn(st)
		if ferr != nil || !ok {
			e.keep(st)
			return st, ferr
		}
		out, eerr := Encode(st)
		for eerr == nil && len(out) > e.maxBytes() && Shed(st) {
			out, eerr = Encode(st)
		}
		if eerr != nil {
			return nil, eerr
		}
		if _, err = e.Store.Write(ctx, out, ver); err == nil {
			e.keep(st)
			return st, nil
		}
		if !IsConflict(err) {
			return nil, err
		}
	}
	return nil, err
}

// DefaultMaxBytes is MaxBytes when unset.
const DefaultMaxBytes = 512 << 10

func (e *Engine) maxBytes() int {
	if e.MaxBytes > 0 {
		return e.MaxBytes
	}
	return DefaultMaxBytes
}

func (e *Engine) lease() time.Duration {
	if e.Lease <= 0 {
		return 5 * time.Minute
	}
	return e.Lease
}

// Mine reports whether this replica may compute signals now: it holds the
// lease, or nobody does.
func (e *Engine) Mine(st *State, now time.Time) bool {
	return st.Owner == "" || st.Owner == e.Self || now.After(st.OwnerUntil)
}

// Claim takes or renews the lease in st (inside Update).
func (e *Engine) Claim(st *State, now time.Time) {
	st.Owner, st.OwnerUntil = e.Self, now.Add(e.lease())
}
