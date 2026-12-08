package probe

// Source answer drift (docs/drift.md): after an upgrade a source may drop
// or rename a field SANset reads, and the parser then quietly gets zero or
// nothing. The collector samples one cycle per source an hour through a
// DriftSentinel (an httpx.Observer), keeps the shape of each kind of call
// (its key paths, three named levels deep, with the type of their values)
// and compares it with the last known shape. A used field (one the probe's
// field check lists) that is now missing, or any key whose type changed,
// is a finding; new and dropped unused keys are notes.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
)

// Drift change kinds.
const (
	DriftMissing = "missing" // a key the source used to send is gone
	DriftType    = "type"    // a key's value type changed (number to string ...)
	DriftNew     = "new"     // a key the source did not send before
)

// DriftChange is one difference between a call's last known shape and now.
type DriftChange struct {
	Call   string `json:"call"`
	Field  string `json:"field"` // dotted key path
	Change string `json:"change"`
	Used   bool   `json:"used"`             // SANset reads this field (probe field check)
	Detail string `json:"detail,omitempty"` // "number -> string"
	Since  int64  `json:"since"`            // unix, first seen
}

// driftDepth: named key levels kept per call (top level and two below).
const driftDepth = 3

// driftMissAfter: a key must be missing in this many samples in a row
// before it counts (an optional field absent from one answer is not drift).
const driftMissAfter = 2

// Keep open changes this long after they were first seen.
const (
	driftKeepUsed  = 7 * 24 * time.Hour
	driftKeepOther = 3 * 24 * time.Hour
)

// driftMaxKeys bounds one call's shape (a map keyed by names that look like fields).
const driftMaxKeys = 2000

// driftState is what a sentinel keeps between samples (one JSON file).
type driftState struct {
	Shape  map[string]map[string]string `json:"shape"`  // call -> key path -> type
	Misses map[string]int               `json:"misses"` // call\x00path -> samples in a row without it
	Open   []DriftChange                `json:"open"`
}

// DriftSentinel watches one source instance. Use Begin before a sampled
// cycle (it returns the observer to put on the cycle's context) and End
// after it.
type DriftSentinel struct {
	Source, Instance string
	// File keeps the state across restarts ("" = memory only).
	File string
	// Every: how often a cycle is sampled (default an hour).
	Every time.Duration

	fields []Field

	mu      sync.Mutex
	st      driftState
	loaded  bool
	last    time.Time
	cur     map[string]map[string]string
	cut     map[string]bool // calls whose answer was cut or partial: no missing keys from them
	running bool
}

// NewDriftSentinel watches src; dir == "" keeps the state in memory.
func NewDriftSentinel(src config.Source, dir string) *DriftSentinel {
	d := &DriftSentinel{Source: src.Type, Instance: src.Name, Every: time.Hour, fields: FieldsFor(src)}
	if src.Type == config.TypeKuparashit {
		d.fields = KuparashitFields()
	}
	if dir != "" {
		d.File = filepath.Join(dir, "drift", fmt.Sprintf("%s-%s.json", src.Type, slugRe.ReplaceAllString(strings.ToLower(src.Name), "-")))
	}
	return d
}

// ObserveLimit keeps at most 1 MiB of each answer: the shape needs the
// first objects, not all of them.
func (d *DriftSentinel) ObserveLimit() int { return 1 << 20 }

// Begin reports whether this cycle is sampled; if so the sentinel starts
// collecting shapes and is the observer to use.
func (d *DriftSentinel) Begin(now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.load()
	if d.running || (!d.last.IsZero() && now.Sub(d.last) < d.Every) {
		return false
	}
	d.running, d.last = true, now
	d.cur, d.cut = map[string]map[string]string{}, map[string]bool{}
	return true
}

// Observe implements httpx.Observer.
func (d *DriftSentinel) Observe(r httpx.Response) {
	if r.Status < 200 || r.Status > 299 {
		return
	}
	tree, kind, complete := ParseBody(r.Body)
	if kind == KindText {
		return
	}
	cut := r.Truncated || !complete
	key := CallKey(r.Path)
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.running {
		return
	}
	switch {
	case d.Source == config.TypeMDS && nxapiOutputs(tree) != nil:
		for _, out := range nxapiOutputs(tree) {
			m, _ := out.(map[string]any)
			cmd, _ := m["input"].(string)
			if fmt.Sprint(m["code"]) == "200" {
				d.add("mds:"+cmdWords(cmd), m["body"], cut)
			}
		}
	case d.Source == config.TypeUCS && kind == KindXML:
		d.add("ucs:"+ucsKey(tree), tree, cut)
	default:
		d.add(key, tree, cut)
	}
}

func (d *DriftSentinel) add(call string, tree any, cut bool) {
	sh := d.cur[call]
	if sh == nil {
		sh = map[string]string{}
		d.cur[call] = sh
	}
	if cut {
		d.cut[call] = true
	}
	shapeWalk(sh, nil, tree)
}

// shapeWalk records key paths (arrays are transparent, map-like keys are "*").
func shapeWalk(sh map[string]string, path []string, v any) {
	if len(sh) >= driftMaxKeys {
		return
	}
	switch t := v.(type) {
	case map[string]any:
		if len(path) > 0 {
			setType(sh, path, "object")
		}
		if len(path) >= driftDepth {
			return
		}
		mapLike := isMapLike(path, t)
		for k, x := range t {
			seg := k
			if mapLike && !isFieldName(k) {
				seg = "*"
			}
			shapeWalk(sh, append(path[:len(path):len(path)], seg), x)
		}
	case []any:
		for _, x := range t {
			shapeWalk(sh, path, x)
		}
	default:
		if len(path) > 0 {
			setType(sh, path, valueType(v))
		}
	}
}

// setType keeps the first non-null type seen.
func setType(sh map[string]string, path []string, typ string) {
	p := strings.Join(path, ".")
	if cur, ok := sh[p]; !ok || cur == "null" {
		sh[p] = typ
	}
}

func valueType(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case bool:
		return "bool"
	case json.Number, float64, int, int64:
		return "number"
	}
	return "object"
}

// End compares the sampled shapes with the last known ones, saves the
// state and returns the open changes. ok: the cycle finished well enough
// to trust missing keys (a failed cycle only adds what it saw).
func (d *DriftSentinel) End(now time.Time, ok bool) []DriftChange {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.running {
		return slices.Clone(d.st.Open)
	}
	d.running = false
	d.compare(now, ok)
	d.cur, d.cut = nil, nil
	if err := d.save(); err != nil {
		d.st.Open = append(d.st.Open[:0:0], d.st.Open...) // keep going in memory
	}
	return slices.Clone(d.st.Open)
}

// Open returns the changes open now.
func (d *DriftSentinel) Open() []DriftChange {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.load()
	return slices.Clone(d.st.Open)
}

func (d *DriftSentinel) compare(now time.Time, ok bool) {
	if d.st.Shape == nil {
		d.st.Shape = map[string]map[string]string{}
	}
	if d.st.Misses == nil {
		d.st.Misses = map[string]int{}
	}
	open := map[string]int{}
	for i, c := range d.st.Open {
		open[c.Call+"\x00"+c.Field+"\x00"+c.Change] = i
	}
	raise := func(c DriftChange) {
		k := c.Call + "\x00" + c.Field + "\x00" + c.Change
		if _, seen := open[k]; seen {
			return
		}
		c.Since = now.Unix()
		open[k] = len(d.st.Open)
		d.st.Open = append(d.st.Open, c)
	}
	settle := func(call, field string, changes ...string) { // the key is back as before: close
		d.st.Open = slices.DeleteFunc(d.st.Open, func(c DriftChange) bool {
			return c.Call == call && c.Field == field && slices.Contains(changes, c.Change)
		})
	}
	for call, cur := range d.cur {
		prev, known := d.st.Shape[call]
		if !known {
			d.st.Shape[call] = cur // first time this call is seen: it is the baseline
			continue
		}
		for p, typ := range cur {
			old, had := prev[p]
			switch {
			case !had:
				raise(DriftChange{Call: call, Field: p, Change: DriftNew, Used: d.used(call, p)})
				prev[p] = typ
			case old != typ && old != "null" && typ != "null":
				raise(DriftChange{Call: call, Field: p, Change: DriftType, Used: d.used(call, p), Detail: old + " -> " + typ})
				prev[p] = typ
			default:
				settle(call, p, DriftMissing)
			}
			delete(d.st.Misses, call+"\x00"+p)
		}
		if !ok || d.cut[call] || len(cur) <= 1 { // an empty list says nothing about its keys
			continue
		}
		for p := range prev {
			if _, there := cur[p]; there || len(cur) >= driftMaxKeys {
				continue
			}
			mk := call + "\x00" + p
			d.st.Misses[mk]++
			if d.st.Misses[mk] >= driftMissAfter {
				raise(DriftChange{Call: call, Field: p, Change: DriftMissing, Used: d.used(call, p)})
				delete(prev, p) // the new shape; a change back shows as "new"
				delete(d.st.Misses, mk)
			}
		}
	}
	d.st.Open = slices.DeleteFunc(d.st.Open, func(c DriftChange) bool {
		keep := driftKeepOther
		if c.Used || c.Change == DriftType {
			keep = driftKeepUsed
		}
		return now.Sub(time.Unix(c.Since, 0)) > keep
	})
	sort.SliceStable(d.st.Open, func(i, j int) bool { return d.st.Open[i].Since < d.st.Open[j].Since })
}

// used: the path ends with a key the field check lists for this source and call.
func (d *DriftSentinel) used(call, p string) bool {
	path := strings.Split(p, ".")
	for _, f := range d.fields {
		if !callMatches(f.Call, call) {
			continue
		}
		for _, k := range f.Keys {
			want := strings.Split(k, ".")
			// a used key may be deeper than the shape keeps: a shape path that
			// is a prefix of it counts (metric_instances.metrics is used when
			// metric_instances.metrics.PercentBusy is)
			if suffixMatch(want, path) || prefixOf(path, want) {
				return true
			}
		}
	}
	return false
}

// prefixOf: path is the start of want, at least two keys long.
func prefixOf(path, want []string) bool {
	if len(path) < 2 || len(path) > len(want) {
		return false
	}
	return suffixMatch(path, want[:len(path)])
}

func (d *DriftSentinel) load() {
	if d.loaded {
		return
	}
	d.loaded = true
	if d.File == "" {
		return
	}
	b, err := os.ReadFile(d.File)
	if err != nil {
		return
	}
	var st driftState
	if json.Unmarshal(b, &st) == nil {
		d.st = st
	}
}

func (d *DriftSentinel) save() error {
	if d.File == "" {
		return nil
	}
	b, err := json.Marshal(d.st)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(d.File), 0o755); err != nil {
		return err
	}
	tmp := d.File + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return errors.Join(os.Rename(tmp, d.File))
}
