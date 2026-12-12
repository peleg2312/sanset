package probe

// FieldWatch: the probe's field check, run by the collector on the answers
// its cycles read anyway (docs/field-checks.md). Each kind of call is
// checked about once an hour (Every): a cycle in which a call kind is due
// parses that kind's answers (at most 1 MiB each), and at the cycle's end
// each expected field asked in it gets its state. Fields not asked keep
// their last state. A field the answers do not carry is only called missing
// when no answer of its call was cut short.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/atomicfile"
	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
)

// FieldState is the last known state of one expected field on one source instance.
type FieldState struct {
	Field   string   `json:"field"`
	Call    string   `json:"call,omitempty"`
	Doc     string   `json:"doc,omitempty"`
	Status  string   `json:"status"`         // found | empty | MISSING | not asked
	Used    string   `json:"used,omitempty"` // the key the answers carry, when the field has alternatives
	Alt     bool     `json:"alt,omitempty"`  // Used is not the first spelling listed
	Pages   []string `json:"pages,omitempty"`
	Checked int64    `json:"checked,omitempty"` // unix, last answer checked for it
}

// FieldWatch checks one source instance's expected fields.
type FieldWatch struct {
	Source, Instance string
	Every            time.Duration
	File             string // keeps the states across restarts ("" = memory only)

	fields []Field

	mu      sync.Mutex
	loaded  bool
	state   map[string]FieldState // by field label
	checked map[string]time.Time  // call key -> last checked
	running bool
	cur     *Checker
	seen    map[string]bool // call keys observed this cycle
	cut     map[string]bool // call keys with an answer cut short this cycle
	// text: MDS commands answered as printed text this cycle (cli_show_ascii,
	// the collector's fallback for releases that refuse or reshape the JSON).
	// Their fields are read from the text: found, not missing.
	text map[string]bool
	now  time.Time
}

// NewFieldWatch watches src; dir == "" keeps the state in memory.
func NewFieldWatch(src config.Source, dir string) *FieldWatch {
	w := &FieldWatch{Source: src.Type, Instance: src.Name, Every: time.Hour, fields: Expected(src)}
	if dir != "" {
		w.File = filepath.Join(dir, "fields", fmt.Sprintf("%s-%s.json", src.Type, slugRe.ReplaceAllString(strings.ToLower(src.Name), "-")))
	}
	return w
}

// Fields lists the expected fields.
func (w *FieldWatch) Fields() []Field { return w.fields }

// ObserveLimit: the first 1 MiB of an answer carries its keys.
func (w *FieldWatch) ObserveLimit() int { return 1 << 20 }

// fieldCall: the call key a field's answers come under. MDS commands
// match exactly ("show interface" is not "show interface counters").
func fieldCall(f Field, key string) bool {
	if strings.HasPrefix(f.Call, "mds:") || strings.HasPrefix(key, "mds:") {
		return f.Call == key
	}
	return callMatches(f.Call, key)
}

// due: some field of this call key was not checked within Every.
func (w *FieldWatch) due(key string) bool {
	if t, ok := w.checked[key]; ok && w.now.Sub(t) < w.Every {
		return false
	}
	for _, f := range w.fields {
		if fieldCall(f, key) {
			return true
		}
	}
	return false
}

// Begin starts a cycle; it reports whether the watch has fields at all.
func (w *FieldWatch) Begin(now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.load()
	if len(w.fields) == 0 || w.running {
		return false
	}
	w.running, w.now = true, now
	w.cur = NewChecker(w.fields)
	w.seen, w.cut, w.text = map[string]bool{}, map[string]bool{}, map[string]bool{}
	return true
}

// Wants: the client copies an answer only when its call kind is due
// (MDS and UCS name the call inside the answer: always).
func (w *FieldWatch) Wants(path string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.running {
		return false
	}
	if w.Source == config.TypeMDS || w.Source == config.TypeUCS {
		return true
	}
	key := CallKey(path)
	return w.seen[key] || w.due(key)
}

// Observe implements httpx.Observer.
func (w *FieldWatch) Observe(r httpx.Response) {
	if r.Status < 200 || r.Status > 299 || !w.Wants(r.Path) {
		return
	}
	tree, kind, complete := ParseBody(r.Body)
	if kind == KindText {
		return
	}
	cut := r.Truncated || !complete
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.running {
		return
	}
	add := func(key string, t any) {
		if !w.seen[key] && !w.due(key) {
			return
		}
		w.seen[key] = true
		if cut {
			w.cut[key] = true
		}
		w.cur.Observe(key, t)
	}
	switch {
	case w.Source == config.TypeMDS && nxapiOutputs(tree) != nil:
		for _, out := range nxapiOutputs(tree) {
			m, _ := out.(map[string]any)
			cmd, _ := m["input"].(string)
			if fmt.Sprint(m["code"]) != "200" {
				continue
			}
			if txt, ok := m["body"].(string); ok {
				// The printed form (cli_show_ascii): no JSON keys to check,
				// the collector's text parser read the fields from it.
				if key := "mds:" + cmdWords(cmd); strings.TrimSpace(txt) != "" && (w.seen[key] || w.due(key)) {
					w.seen[key], w.text[key] = true, true
				}
				continue
			}
			add("mds:"+cmdWords(cmd), m["body"])
		}
	case w.Source == config.TypeUCS && kind == KindXML:
		add("ucs:"+ucsKey(tree), tree)
	default:
		add(CallKey(r.Path), tree)
	}
}

// End folds the cycle's answers into the states and returns them all (in
// field order). ok: the cycle finished; a failed one only records found fields.
func (w *FieldWatch) End(ok bool) []FieldState {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.running {
		return w.states()
	}
	w.running = false
	if len(w.seen) > 0 {
		w.fold(ok)
		for k := range w.seen {
			w.checked[k] = w.now
		}
		_ = w.save()
	}
	w.cur, w.seen, w.cut, w.text = nil, nil, nil, nil
	return w.states()
}

// States returns the last known states.
func (w *FieldWatch) States() []FieldState {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.load()
	return w.states()
}

func (w *FieldWatch) states() []FieldState {
	out := make([]FieldState, 0, len(w.fields))
	for _, f := range w.fields {
		st, ok := w.state[f.label()]
		if !ok {
			st = FieldState{Field: f.label(), Call: f.Call, Doc: f.Doc, Status: NotAsked}
		}
		st.Pages = PagesOf(f)
		out = append(out, st)
	}
	return out
}

func (w *FieldWatch) fold(ok bool) {
	res := w.cur.resultsFor(func(f Field, key string) bool { return w.seen[key] && fieldCall(f, key) })
	for i, r := range res {
		f := w.fields[i]
		if r.Status != Found && w.textRead(f) {
			r.Status = Found // supplied by the printed text (older NX-OS releases)
		}
		if r.Status == NotAsked {
			continue
		}
		prev, had := w.state[r.Field]
		if r.Status == Missing || r.Status == Empty {
			if !ok || w.anyCut(f) {
				continue // a cut answer or failed cycle proves nothing missing
			}
		}
		st := FieldState{Field: r.Field, Call: f.Call, Doc: f.Doc, Status: r.Status, Checked: w.now.Unix()}
		if r.Status == Found && len(f.Keys) > 1 {
			st.Used = w.cur.usedKey(i, func(key string) bool { return w.seen[key] && fieldCall(f, key) })
			st.Alt = st.Used != "" && st.Used != f.Keys[0]
		}
		if had && prev.Status == st.Status && prev.Used == st.Used {
			prev.Checked = st.Checked
			st = prev
		}
		w.state[r.Field] = st
	}
}

// textRead: f's command was answered as printed text this cycle.
func (w *FieldWatch) textRead(f Field) bool {
	for k := range w.text {
		if fieldCall(f, k) {
			return true
		}
	}
	return false
}

func (w *FieldWatch) anyCut(f Field) bool {
	for k := range w.cut {
		if fieldCall(f, k) {
			return true
		}
	}
	return false
}

func (w *FieldWatch) load() {
	if w.loaded {
		return
	}
	w.loaded = true
	w.state, w.checked = map[string]FieldState{}, map[string]time.Time{}
	if w.File == "" {
		return
	}
	b, err := os.ReadFile(w.File)
	if err != nil {
		return
	}
	var saved []FieldState
	if json.Unmarshal(b, &saved) == nil {
		for _, s := range saved {
			w.state[s.Field] = s
		}
	}
}

func (w *FieldWatch) save() error {
	if w.File == "" {
		return nil
	}
	var out []FieldState
	for _, s := range w.state {
		out = append(out, s)
	}
	b, err := json.Marshal(out)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(w.File), 0o755); err != nil {
		return err
	}
	return atomicfile.WriteFile(w.File, b, 0o644)
}

// resultsFor is Results with a call filter: a field counts as asked only by
// the call keys match accepts.
func (c *Checker) resultsFor(match func(Field, string) bool) []FieldResult {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]FieldResult, len(c.fields))
	for i, f := range c.fields {
		out[i] = c.result(i, func(k string) bool { return match(f, k) })
	}
	return out
}

// usedKey: the first of field i's alternative keys that holds a value in
// the calls match accepts.
func (c *Checker) usedKey(i int, match func(string) bool) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	f := c.fields[i]
	for _, k := range f.Keys {
		want := strings.Split(k, ".")
		for key, ps := range c.paths {
			if !match(key) {
				continue
			}
			for p, nonEmpty := range ps {
				if nonEmpty && suffixMatch(want, strings.Split(p, "\x00")) {
					return k
				}
			}
		}
	}
	return ""
}
