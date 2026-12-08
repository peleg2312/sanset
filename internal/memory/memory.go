// Package memory is SANset's incident memory (docs/memory.md): what past
// incidents looked like and what fixed them, notes engineers leave on
// objects, and runbook drafts made from confirmed records.
//
// A Record is written when an incident closes (or an investigation
// finishes, through Engine.Record). Its Signature is structural: cause
// codes, element kinds on the path, the objects, metric shapes, platform
// and time of day. Similar past records are found by weighted Jaccard over
// those features, never by text. Human fields (confirmed cause, fix,
// notes, links) come from the "Close out" form.
//
// Everything is kept in one document in a Store shared by the api
// replicas (a ConfigMap in Kubernetes, a file, memory in the demo), the
// same pattern as internal/incidents. SANset never writes to GitLab:
// runbook drafts are downloaded as Markdown for the team to commit.
package memory

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/peleg2312/sanset/internal/incidents"
)

// Store is incidents.Store: one versioned document.
type Store = incidents.Store

// Caps keep the document far under a ConfigMap's 1 MiB.
const (
	MaxRecords  = 400
	MaxNotes    = 1000
	MaxAudit    = 300
	MaxNoteText = 2000
	MaxField    = 2000 // fix, notes, cause text
	MaxLinks    = 5
	MaxObjects  = 40 // objects kept in a signature
)

// Confirmed values of a record's root cause.
const (
	ConfirmYes   = "yes"
	ConfirmNo    = "no"
	ConfirmOther = "other"
)

// Affected is how much an incident touched.
type Affected struct {
	VMs, Hosts, PVs int
}

// Record is one past incident (or investigation) and what was learned.
type Record struct {
	// ID is the incident id (INC-...) or, for an investigation without an
	// incident, any stable id the caller chooses.
	ID       string
	Kind     string // incident | investigation
	Title    string
	Element  string // the element the incident is named after
	Severity string `json:",omitempty"`
	Start    time.Time
	End      time.Time `json:",omitempty"`
	Minutes  int
	Sig      Signature
	Affected Affected
	// Summary is what the investigation found (SANset's words or the
	// model's draft), optional.
	Summary string `json:",omitempty"`

	// Human fields from the Close out form.
	Confirmed string   `json:",omitempty"` // yes | no | other
	Cause     string   `json:",omitempty"` // the confirmed cause in words (for no / other, or extra detail)
	Fix       string   `json:",omitempty"` // what fixed it
	Notes     string   `json:",omitempty"`
	Links     []string `json:",omitempty"` // ticket, change
	ClosedBy  string   `json:",omitempty"`
	ClosedAt  time.Time `json:",omitempty"`

	Created   time.Time
	CreatedBy string // "sanset" (incident closed), the investigation, or a user
	Updated   time.Time
}

// HasCloseOut reports whether a person closed the record out.
func (r *Record) HasCloseOut() bool { return r.Confirmed != "" || r.Fix != "" || r.Notes != "" }

// Note is an engineer's note on an object.
type Note struct {
	ID     string
	Object string // element: array:..., switch:..., sg:arr/sg, host:vc/name, incident:INC-...
	Text   string
	Links  []string `json:",omitempty"`
	By     string
	At     time.Time
}

// Audit is one write: who did what.
type Audit struct {
	At     time.Time
	By     string
	Action string // record | closeout | note | note-delete
	Target string // record id or note id/object
}

// State is the stored document.
type State struct {
	Records []*Record
	Notes   []*Note
	Audit   []Audit
	// Seeded: the demo's made-up history was added.
	Seeded bool `json:",omitempty"`
}

// Find returns the record with id, or nil.
func (st *State) Find(id string) *Record {
	for _, r := range st.Records {
		if r.ID == id {
			return r
		}
	}
	return nil
}

// NotesOn returns the notes on any of objects, newest first.
func (st *State) NotesOn(objects ...string) []*Note {
	var out []*Note
	for _, n := range st.Notes {
		if slices.Contains(objects, n.Object) {
			out = append(out, n)
		}
	}
	slices.SortStableFunc(out, func(a, b *Note) int { return b.At.Compare(a.At) })
	return out
}

func (st *State) audit(at time.Time, by, action, target string) {
	st.Audit = append(st.Audit, Audit{At: at, By: by, Action: action, Target: target})
	if n := len(st.Audit) - MaxAudit; n > 0 {
		st.Audit = slices.Delete(st.Audit, 0, n)
	}
}

// prune keeps the newest MaxRecords records (closed-out ones first) and
// the newest MaxNotes notes.
func (st *State) prune() {
	if len(st.Records) > MaxRecords {
		slices.SortStableFunc(st.Records, func(a, b *Record) int {
			if a.HasCloseOut() != b.HasCloseOut() {
				if a.HasCloseOut() {
					return -1
				}
				return 1
			}
			return b.Start.Compare(a.Start)
		})
		st.Records = st.Records[:MaxRecords]
	}
	slices.SortStableFunc(st.Records, func(a, b *Record) int { return b.Start.Compare(a.Start) })
	if len(st.Notes) > MaxNotes {
		slices.SortStableFunc(st.Notes, func(a, b *Note) int { return b.At.Compare(a.At) })
		st.Notes = st.Notes[:MaxNotes]
	}
}

// Encode is base64 of gzipped JSON, as incidents keeps its state.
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

// Decode reads what Encode wrote; empty is an empty state, plain JSON is accepted.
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
	b, err := io.ReadAll(io.LimitReader(zr, 16<<20))
	if err != nil {
		return nil, err
	}
	return st, json.Unmarshal(b, st)
}

// Engine reads and changes the state in its Store, safely across replicas
// (read, change, write with the version read; a conflict retries).
type Engine struct {
	Store Store
	// ReadEvery: Get serves the last state read this long (30 s).
	ReadEvery time.Duration
	// Now is the clock (tests); nil: time.Now.
	Now func() time.Time

	mu     sync.Mutex
	cur    *State
	readAt time.Time
	upMu   sync.Mutex
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// Get returns the state (shared: do not change it).
func (e *Engine) Get(ctx context.Context) (*State, error) {
	every := cmp.Or(e.ReadEvery, 30*time.Second)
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
			return e.cur, nil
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

func (e *Engine) keep(st *State) {
	e.mu.Lock()
	e.cur, e.readAt = st, time.Now()
	e.mu.Unlock()
}

// Update runs fn on a fresh copy and writes when fn returns true.
func (e *Engine) Update(ctx context.Context, fn func(st *State) (bool, error)) (*State, error) {
	e.upMu.Lock()
	defer e.upMu.Unlock()
	var err error
	for try := 0; try < 5; try++ {
		var data []byte
		var ver string
		if data, ver, err = e.Store.Read(ctx); err != nil {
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
		st.prune()
		out, eerr := Encode(st)
		if eerr != nil {
			return nil, eerr
		}
		if _, err = e.Store.Write(ctx, out, ver); err == nil {
			e.keep(st)
			return st, nil
		}
		if !incidents.IsConflict(err) {
			return nil, err
		}
	}
	return nil, err
}

// Record stores or refreshes a record (the hook for incidents and the
// investigation agent). SANset's fields are replaced; the human fields
// (Confirmed, Cause, Fix, Notes, Links, ClosedBy/At) are kept unless rec
// sets them. by names the writer for the audit ("sanset", "investigation").
func (e *Engine) Record(ctx context.Context, rec Record, by string) error {
	if rec.ID == "" {
		return fmt.Errorf("memory: a record needs an ID")
	}
	now := e.now()
	rec.Sig = rec.Sig.normalized()
	rec.Summary = clip(rec.Summary, MaxField)
	rec.Kind = cmp.Or(rec.Kind, "incident")
	_, err := e.Update(ctx, func(st *State) (bool, error) {
		old := st.Find(rec.ID)
		if old == nil {
			r := rec
			r.Created, r.CreatedBy, r.Updated = now, cmp.Or(by, "sanset"), now
			st.Records = append(st.Records, &r)
			st.audit(now, cmp.Or(by, "sanset"), "record", r.ID)
			return true, nil
		}
		keep := *old
		*old = rec
		old.Created, old.CreatedBy, old.Updated = keep.Created, keep.CreatedBy, now
		old.Confirmed = cmp.Or(rec.Confirmed, keep.Confirmed)
		old.Cause = cmp.Or(rec.Cause, keep.Cause)
		old.Fix = cmp.Or(rec.Fix, keep.Fix)
		old.Notes = cmp.Or(rec.Notes, keep.Notes)
		old.Summary = cmp.Or(rec.Summary, keep.Summary)
		if len(rec.Links) == 0 {
			old.Links = keep.Links
		}
		if rec.ClosedBy == "" {
			old.ClosedBy, old.ClosedAt = keep.ClosedBy, keep.ClosedAt
		}
		st.audit(now, cmp.Or(by, "sanset"), "record", rec.ID)
		return true, nil
	})
	return err
}

// CloseOut is what a person confirms on a closed incident.
type CloseOut struct {
	Confirmed string   // yes | no | other | "" (not said)
	Cause     string   // the cause in words
	Fix       string   // what fixed it
	Notes     string
	Links     []string // ticket, change
}

// Validate cleans c and reports what is wrong.
func (c *CloseOut) Validate() error {
	switch c.Confirmed {
	case "", ConfirmYes, ConfirmNo, ConfirmOther:
	default:
		return fmt.Errorf("confirmed is yes, no or other")
	}
	c.Cause, c.Fix, c.Notes = clip(strings.TrimSpace(c.Cause), MaxField), clip(strings.TrimSpace(c.Fix), MaxField), clip(strings.TrimSpace(c.Notes), MaxField)
	links, err := cleanLinks(c.Links)
	c.Links = links
	return err
}

// Close applies a close-out to the record id (made from base when it is
// not stored yet). by is the signed-in user.
func (e *Engine) Close(ctx context.Context, id string, base *Record, c CloseOut, by string) (*Record, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	now := e.now()
	var out Record
	_, err := e.Update(ctx, func(st *State) (bool, error) {
		r := st.Find(id)
		if r == nil {
			if base == nil {
				return false, fmt.Errorf("no record %q", id)
			}
			b := *base
			b.Sig = b.Sig.normalized()
			b.Kind = cmp.Or(b.Kind, "incident")
			b.Created, b.CreatedBy = now, "sanset"
			r = &b
			st.Records = append(st.Records, r)
		}
		r.Confirmed, r.Cause, r.Fix, r.Notes, r.Links = c.Confirmed, c.Cause, c.Fix, c.Notes, c.Links
		r.ClosedBy, r.ClosedAt, r.Updated = by, now, now
		st.audit(now, by, "closeout", id)
		out = *r
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// NoteIn is a new note.
type NoteIn struct {
	Object string
	Text   string
	Links  []string
}

// AddNote stores a note by the signed-in user.
func (e *Engine) AddNote(ctx context.Context, in NoteIn, by string) (*Note, error) {
	in.Object = strings.TrimSpace(in.Object)
	in.Text = strings.TrimSpace(in.Text)
	if !ValidObject(in.Object) {
		return nil, fmt.Errorf("object must be an element such as array:<id>, switch:<name>, sg:<array>/<group>, host:<vc>/<name> or incident:<id>")
	}
	if in.Text == "" {
		return nil, fmt.Errorf("the note is empty")
	}
	if utf8.RuneCountInString(in.Text) > MaxNoteText {
		return nil, fmt.Errorf("a note is at most %d characters", MaxNoteText)
	}
	links, err := cleanLinks(in.Links)
	if err != nil {
		return nil, err
	}
	now := e.now()
	n := &Note{ID: newID("N"), Object: in.Object, Text: in.Text, Links: links, By: by, At: now}
	_, err = e.Update(ctx, func(st *State) (bool, error) {
		st.Notes = append(st.Notes, n)
		st.audit(now, by, "note", n.ID+" "+n.Object)
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	return n, nil
}

// DeleteNote removes a note; only its author may unless admin is true.
func (e *Engine) DeleteNote(ctx context.Context, id, by string, admin bool) error {
	now := e.now()
	_, err := e.Update(ctx, func(st *State) (bool, error) {
		i := slices.IndexFunc(st.Notes, func(n *Note) bool { return n.ID == id })
		if i < 0 {
			return false, ErrNotFound
		}
		if !admin && !strings.EqualFold(st.Notes[i].By, by) {
			return false, ErrNotYours
		}
		st.audit(now, by, "note-delete", id+" "+st.Notes[i].Object)
		st.Notes = slices.Delete(st.Notes, i, i+1)
		return true, nil
	})
	return err
}

// Errors of DeleteNote.
var (
	ErrNotFound = fmt.Errorf("no such note")
	ErrNotYours = fmt.Errorf("only the note's author (or an admin) may delete it")
)

// objectKinds are the element kinds a note may be on.
var objectKinds = map[string]bool{
	"array": true, "director": true, "switch": true, "port": true, "sg": true, "host": true, "cluster": true, "vm": true,
	"lun": true, "ds": true, "fabric": true, "fi": true, "pfsystem": true, "pfpool": true, "pfvol": true, "ontap": true,
	"aggr": true, "navol": true, "ocp": true, "pv": true, "incident": true, "srdf": true, "vcenter": true,
}

// ValidObject reports whether s names an element a note may be on.
func ValidObject(s string) bool {
	k, v, ok := strings.Cut(s, ":")
	return ok && objectKinds[k] && v != "" && len(s) <= 300 && !strings.ContainsAny(s, "\n\r\t")
}

func cleanLinks(in []string) ([]string, error) {
	var out []string
	for _, l := range in {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		if len(l) > 300 || strings.ContainsAny(l, " \n\r\t<>\"") {
			return nil, fmt.Errorf("a link is a ticket id or URL of at most 300 characters, no spaces")
		}
		if strings.Contains(l, "://") && !strings.HasPrefix(l, "https://") && !strings.HasPrefix(l, "http://") {
			return nil, fmt.Errorf("links are http(s) URLs or ticket ids")
		}
		if !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	if len(out) > MaxLinks {
		return nil, fmt.Errorf("at most %d links", MaxLinks)
	}
	return out, nil
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n])
}

func newID(prefix string) string {
	var b [5]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}
