// Package fingerprint keeps a compact hourly history of every storage object's
// I/O and turns it into workload fingerprints: what the object does (read/write
// mix, I/O sizes, levels, randomness, weekly shape, burstiness), how far that
// is from its own normal, which features moved, when, and which other objects
// look alike. No model, no source calls: the numbers come from VictoriaMetrics
// (internal/api/fingerprint_load.go) or a generator (demo, sansim, backtest).
// The math is in docs/fingerprints.md.
package fingerprint

import (
	"bufio"
	"compress/gzip"
	"encoding/gob"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// History length: 5 weeks of hours (the 4 baseline weeks plus the recent one).
const (
	Hours     = 35 * 24
	BlockH    = 4 // hours per block of the slower features
	Blocks    = Hours / BlockH
	weekHours = 7 * 24
)

// Block features (one byte each per 4-hour block).
const (
	BWFrac = iota // write share of the I/Os, 0..1
	BRSz          // read size, log2 KB
	BWSz          // write size, log2 KB
	BASz          // average size of all I/Os, log2 KB
	BRand         // random share of the I/Os, 0..1
	BUnred        // unreducible share of the written data, 0..1
	NBlock
)

// Key names one object. Kind: sg (PowerMax storage group), pflex (PowerFlex
// volume), ontap (NetApp LUN), vm, dev (PowerMax device). System is the
// array, PowerFlex system, NetApp cluster or vCenter; names repeat across them.
type Key struct{ Kind, System, ID string }

func (k Key) String() string { return k.Kind + "/" + k.System + "/" + k.ID }

// Object is one object's history: hourly IOPS and per-block features, as
// rings indexed by the absolute hour (unix/3600) and block (hour/4). Zero is
// "no data"; values are log- or linearly quantized to one byte (quant.go).
type Object struct {
	Key
	Group string // the shared resource it loads: array, PowerFlex pool, NetApp cluster, vCenter
	Last  int64  // newest hour written
	LastB int64  // newest block written
	IOPS  []uint8
	Blk   [NBlock][]uint8
}

// Store holds every object. Safe for concurrent use.
type Store struct {
	mu   sync.RWMutex
	objs map[Key]*Object
	// Through is the newest whole hour (and block) the loader has read up
	// to, per source family; the next read starts after it (no-gap rule 3).
	Through map[string]int64
}

func NewStore() *Store { return &Store{objs: map[Key]*Object{}, Through: map[string]int64{}} }

// HourOf is the absolute hour index of t.
func HourOf(t time.Time) int64 { return int64(math.Floor(float64(t.Unix()) / 3600)) }

// HourTime is the start of hour h.
func HourTime(h int64) time.Time { return time.Unix(h*3600, 0) }

func (s *Store) obj(k Key, group string) *Object {
	o := s.objs[k]
	if o == nil {
		o = &Object{Key: k, Group: group, Last: math.MinInt64 / 2, LastB: math.MinInt64 / 2, IOPS: make([]uint8, Hours)}
		for i := range o.Blk {
			o.Blk[i] = make([]uint8, Blocks)
		}
		s.objs[k] = o
	}
	if group != "" {
		o.Group = group
	}
	return o
}

func mod(a, n int64) int64 { return ((a % n) + n) % n }

// clearGap empties the slots between the last write and h (a quiet object
// left them; they must not read as five-week-old values).
func clearGap(ring []uint8, last, h int64) int64 {
	n := int64(len(ring))
	if h <= last {
		return last
	}
	from := last + 1
	if h-from >= n {
		from = h - n + 1
	}
	for x := from; x < h; x++ {
		ring[mod(x, n)] = 0
	}
	return h
}

// PutHour stores an object's average IOPS for hour h. NaN or negative: no data.
func (s *Store) PutHour(k Key, group string, h int64, iops float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.obj(k, group)
	if h <= o.Last-Hours {
		return // older than the ring
	}
	o.Last = clearGap(o.IOPS, o.Last, h)
	o.IOPS[mod(h, Hours)] = qIOPS(iops)
}

// Block is one 4-hour block's slow features; NaN = not reported.
type Block [NBlock]float64

// NaNBlock is a block with nothing reported.
func NaNBlock() Block {
	var b Block
	for i := range b {
		b[i] = math.NaN()
	}
	return b
}

// PutBlock stores block b (hours 4b..4b+3). A NaN feature keeps what is there.
func (s *Store) PutBlock(k Key, group string, b int64, v Block) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.obj(k, group)
	if b <= o.LastB-Blocks {
		return
	}
	if b > o.LastB {
		for i := range o.Blk {
			clearGap(o.Blk[i], o.LastB, b)
		}
		o.LastB = b
	}
	for i, x := range v {
		if math.IsNaN(x) {
			continue
		}
		o.Blk[i][mod(b, Blocks)] = qBlock(i, x)
	}
}

// Hour is hour h's IOPS, or NaN.
func (o *Object) Hour(h int64) float64 {
	if h > o.Last || h <= o.Last-Hours {
		return math.NaN()
	}
	return dIOPS(o.IOPS[mod(h, Hours)])
}

// BlockAt is feature f of block b, or NaN.
func (o *Object) BlockAt(f int, b int64) float64 {
	if b > o.LastB || b <= o.LastB-Blocks {
		return math.NaN()
	}
	return dBlock(f, o.Blk[f][mod(b, Blocks)])
}

// Len is the number of objects.
func (s *Store) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.objs)
}

// Get returns one object (nil if unknown). The object is shared: read only.
func (s *Store) Get(k Key) *Object {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.objs[k]
}

// Objects lists every object, sorted by key.
func (s *Store) Objects() []*Object {
	s.mu.RLock()
	out := make([]*Object, 0, len(s.objs))
	for _, o := range s.objs {
		out = append(out, o)
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Key.String() < out[j].Key.String() })
	return out
}

// Prune drops objects with no data in the whole ring (deleted ones).
func (s *Store) Prune(now time.Time) int {
	h := HourOf(now)
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for k, o := range s.objs {
		if o.Last <= h-Hours && o.LastB <= h/BlockH-Blocks {
			delete(s.objs, k)
			n++
		}
	}
	return n
}

// Bytes is the store's approximate size in memory.
func (s *Store) Bytes() int {
	return s.Len() * (Hours + NBlock*Blocks + 96)
}

type fileV1 struct {
	Version int
	Through map[string]int64
	Objs    []Object
}

// Save writes the store (gzip, gob) atomically to path.
func (s *Store) Save(path string) error {
	s.mu.RLock()
	f := fileV1{Version: 1, Through: map[string]int64{}}
	for k, v := range s.Through {
		f.Through[k] = v
	}
	for _, o := range s.objs {
		f.Objs = append(f.Objs, *o)
	}
	s.mu.RUnlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	w, err := os.Create(tmp)
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(w, 1<<20)
	zw := gzip.NewWriter(bw)
	err = gob.NewEncoder(zw).Encode(&f)
	if err == nil {
		err = zw.Close()
	}
	if err == nil {
		err = bw.Flush()
	}
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// Load reads a store written by Save. A missing file is an empty store.
func Load(path string) (*Store, error) {
	s := NewStore()
	r, err := os.Open(path)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	defer r.Close()
	zr, err := gzip.NewReader(bufio.NewReaderSize(r, 1<<20))
	if err != nil {
		return s, fmt.Errorf("fingerprint store: %w", err)
	}
	var f fileV1
	if err := gob.NewDecoder(zr).Decode(&f); err != nil {
		return s, fmt.Errorf("fingerprint store: %w", err)
	}
	if f.Version != 1 {
		return s, fmt.Errorf("fingerprint store: version %d", f.Version)
	}
	for k, v := range f.Through {
		s.Through[k] = v
	}
	for i := range f.Objs {
		o := f.Objs[i]
		if len(o.IOPS) != Hours {
			continue
		}
		ok := true
		for _, b := range o.Blk {
			ok = ok && len(b) == Blocks
		}
		if ok {
			s.objs[o.Key] = &o
		}
	}
	return s, nil
}

// blockKB is feature f (a size) of block b in KB, or NaN.
func (o *Object) blockKB(f int, b int64) float64 {
	if b > o.LastB || b <= o.LastB-Blocks {
		return math.NaN()
	}
	return kbLUT[o.Blk[f][mod(b, Blocks)]]
}
