package investigate

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"sort"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/incidents"
)

// Storage caps: investigations kept, and the encoded document's size (it
// shares the incidents ConfigMap, 1 MiB in all).
const (
	Keep          = 30
	MaxDocBytes   = 360 << 10
	MaxEvidenceTx = 1500 // bytes of each evidence's raw text kept
)

// State is every saved investigation, newest first.
type State struct {
	Items []*Investigation
}

// Find returns one investigation, nil when unknown.
func (st *State) Find(id string) *Investigation {
	for _, in := range st.Items {
		if in.ID == id {
			return in
		}
	}
	return nil
}

// Put adds or replaces one investigation, newest first, and drops the
// oldest finished ones past Keep.
func (st *State) Put(in *Investigation) {
	for i, x := range st.Items {
		if x.ID == in.ID {
			st.Items[i] = in
			st.sort()
			return
		}
	}
	st.Items = append(st.Items, in)
	st.sort()
	for len(st.Items) > Keep {
		st.Items = st.Items[:len(st.Items)-1]
	}
}

func (st *State) sort() {
	sort.SliceStable(st.Items, func(i, j int) bool { return st.Items[i].Created.After(st.Items[j].Created) })
}

// Slim cuts what is kept of one investigation: raw evidence text.
func Slim(in *Investigation) *Investigation {
	c := *in
	c.Evidence = make([]Evidence, len(in.Evidence))
	for i, e := range in.Evidence {
		if len(e.Text) > MaxEvidenceTx {
			e.Text = cut(e.Text, MaxEvidenceTx) + "…"
		}
		c.Evidence[i] = e
	}
	return &c
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

// Encode writes the state as base64 of gzipped JSON, dropping the oldest
// investigations until it fits MaxDocBytes.
func Encode(st *State) ([]byte, error) {
	for {
		b, err := encode(st)
		if err != nil || len(b) <= MaxDocBytes || len(st.Items) <= 1 {
			return b, err
		}
		st.Items = st.Items[:len(st.Items)-1]
	}
}

func encode(st *State) ([]byte, error) {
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

// Decode reads what Encode wrote; empty data is an empty state.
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

// Book keeps the investigations in a Store shared by the api replicas (the
// incidents ConfigMap's "investigations" key, a file, or memory), with the
// same versioned read-change-write as incidents.Engine.
type Book struct {
	Store incidents.Store

	mu     sync.Mutex
	cur    *State
	readAt time.Time
	upMu   sync.Mutex
}

// Get returns the state (read again after 5 s). Shared: do not change it.
func (b *Book) Get(ctx context.Context) (*State, error) {
	b.mu.Lock()
	if b.cur != nil && time.Since(b.readAt) < 5*time.Second {
		st := b.cur
		b.mu.Unlock()
		return st, nil
	}
	b.mu.Unlock()
	data, _, err := b.Store.Read(ctx)
	if err != nil {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.cur != nil {
			return b.cur, nil
		}
		return nil, err
	}
	st, err := Decode(data)
	if err != nil {
		return nil, err
	}
	b.keep(st)
	return st, nil
}

func (b *Book) keep(st *State) {
	b.mu.Lock()
	b.cur, b.readAt = st, time.Now()
	b.mu.Unlock()
}

// Save writes one investigation (slimmed); a conflict rereads and retries.
func (b *Book) Save(ctx context.Context, in *Investigation) error {
	b.upMu.Lock()
	defer b.upMu.Unlock()
	slim := Slim(in)
	var err error
	for try := 0; try < 6; try++ {
		var data []byte
		var ver string
		if data, ver, err = b.Store.Read(ctx); err != nil {
			return err
		}
		st, derr := Decode(data)
		if derr != nil {
			st = &State{} // an unreadable document is replaced, not kept forever
		}
		st.Put(slim)
		out, eerr := Encode(st)
		if eerr != nil {
			return eerr
		}
		if _, err = b.Store.Write(ctx, out, ver); err == nil {
			b.keep(st)
			return nil
		}
		if !incidents.IsConflict(err) {
			return err
		}
		time.Sleep(time.Duration(50*(try+1)) * time.Millisecond)
	}
	return err
}
