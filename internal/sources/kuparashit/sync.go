package kuparashit

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources"
)

// AbsentFetches is how many good fetches in a row a vCenter must be missing
// from before its file is removed (a vCenter that really left).
const AbsentFetches = 3

// Fetch reads one download (esx, vm or ds) and parses it.
type Fetch func(ctx context.Context, kind string) (*Download, error)

// Syncer turns the three API downloads into one export file per vCenter in
// Dir, the folder the topology job reads. It writes only after all three
// downloads succeeded and parsed, and never on a sharp drop in vCenters.
type Syncer struct {
	Dir      string
	Instance string // source name, for problems

	mu     sync.Mutex
	guard  sources.Guard
	prev   map[string]int            // kind -> vCenters in the last good download
	absent map[string]int            // file name -> good fetches in a row without it
	counts map[string]map[string]int // kind -> vCenter -> items, last good sync
	onDisk map[string]bool           // files on disk after the last good sync
	// written: file name -> kind -> items written in it by the last good
	// sync, the "last time" of the per-vCenter shrink check (holdThin).
	written  map[string]map[string]int
	heldKeys map[string]int  // "<vc> <kind>" -> thin fetches in a row, held (holdThin)
	lastVCs  []string        // vCenters of the last good sync
	staleVCs map[string]bool // vCenters said stale (said once until they change)
	now      func() time.Time
	swept    bool // temporary files of an earlier process removed
	// dsHeld: this sync could not read the ds download; the last
	// datastores of every file are written again (holdDS).
	dsHeld bool
}

// SyncResult says what one fetch did.
type SyncResult struct {
	// Downloads of this sync (nil items for a kind that was unchanged when
	// all were). Not kept after the cycle: at site size they are hundreds of MB.
	Downloads map[string]*Download
	// Counts: kind -> vCenter -> items, of the files on disk now.
	Counts    map[string]map[string]int
	Unchanged bool     // the server said nothing changed; no file was read or written
	Written   []string // vCenters whose file changed
	Same      int      // files left as they were
	Kept      []string // absent vCenters whose file is kept for now
	Removed   []string // files removed (absent AbsentFetches fetches)
	// Held: "<vc> <kind>" whose download was missing that vCenter or had
	// far fewer of its items than last time; the last items were written
	// instead, until the thin answer repeats (holdThin).
	Held []string
	// Stale: vCenters whose file has not changed for StaleAfter while
	// another vCenter's did (kuparashit stopped reading that vCenter).
	Stale []string
	// DataTime: when the newest file last changed (the data's age when the
	// server gives no Last-Modified).
	DataTime time.Time
}

// StaleAfter is how long the vCenter inventory may stay unchanged before it
// is called stale. 36,000 VMs move between hosts every day (DRS), so a whole
// day without one change means the export behind the API is not running.
const StaleAfter = 24 * time.Hour

// Changed reports whether any file was written or removed.
func (r SyncResult) Changed() bool { return len(r.Written)+len(r.Removed) > 0 }

// Objects is the number of items in all downloads.
func (r SyncResult) Objects() int {
	n := 0
	for _, m := range r.Counts {
		for _, c := range m {
			n += c
		}
	}
	return n
}

func countsOf(dl map[string]*Download) map[string]map[string]int {
	out := map[string]map[string]int{}
	for kind, d := range dl {
		m := map[string]int{}
		for vc, items := range d.Items {
			m[vc] = len(items)
		}
		out[kind] = m
	}
	return out
}

func (s *Syncer) problem(kind, detail string) {
	sources.Problem("kuparashit", s.Instance, kind, detail)
}

// sweepTemp removes the temporary files a process killed mid-write left
// (writeIfChanged's ".<vc>.json.tmp*"). Nothing reads them, but at site size
// each is as big as a vCenter's export and every crash adds more. Only the
// first sync of a process sweeps: no write of this process is under way.
func (s *Syncer) sweepTemp() {
	m, _ := filepath.Glob(filepath.Join(s.Dir, ".*.json.tmp*"))
	for _, f := range m {
		// Only old ones: a second collector pod on the same volume may be
		// writing one right now, and removing it fails that pod's rename.
		if fi, err := os.Stat(f); err == nil && time.Since(fi.ModTime()) > time.Hour {
			os.Remove(f)
		}
	}
}

// files lists the *.json files in Dir by name.
func (s *Syncer) files() map[string]bool {
	out := map[string]bool{}
	m, _ := filepath.Glob(filepath.Join(s.Dir, "*.json"))
	for _, f := range m {
		out[filepath.Base(f)] = true
	}
	return out
}

// Sync runs one fetch. progress (may be nil) is told after each download.
func (s *Syncer) Sync(ctx context.Context, fetch Fetch, progress func(done, total int)) (SyncResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res := SyncResult{Downloads: map[string]*Download{}}
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return res, err
	}
	if !s.swept {
		s.swept = true
		s.sweepTemp()
	}
	have := s.files()
	var unchanged []string
	s.dsHeld = false
	for i, kind := range Kinds {
		d, err := fetch(ctx, kind)
		if err != nil && kind == KindDS && ctx.Err() == nil && len(have) > 0 {
			// The datastore list is the one side read: hosts and VMs move
			// every day, datastores almost never. Failing here froze every
			// host and VM at the last good sync for as long as ds failed. The
			// files keep their last datastores and the rest is written.
			s.problem("ds_unavailable", fmt.Sprintf("ds: %v; hosts and VMs are updated, the last datastores are kept", err))
			s.dsHeld = true
			res.Downloads[kind] = &Download{Kind: kind, Items: map[string]map[string]json.RawMessage{}}
			if progress != nil {
				progress(i+1, len(Kinds)+1)
			}
			continue
		}
		if err != nil {
			s.problem("download_failed", fmt.Sprintf("%s: %v; nothing written, last files kept", kind, err))
			return res, fmt.Errorf("%s download: %w (nothing written)", kind, err)
		}
		res.Downloads[kind] = d
		if d.Unchanged {
			unchanged = append(unchanged, kind)
		}
		for _, p := range d.Problems {
			s.problem("download_data", p)
		}
		if progress != nil {
			progress(i+1, len(Kinds)+1)
		}
	}
	// 304 to all three and the folder as the last sync left it: nothing to do.
	if len(unchanged) == len(Kinds) && s.counts != nil && maps.Equal(have, s.onDisk) {
		res.Unchanged, res.Same, res.Counts = true, len(have), s.counts
		res.Stale, res.DataTime = s.stale(s.lastVCs)
		if progress != nil {
			progress(len(Kinds)+1, len(Kinds)+1)
		}
		return res, nil
	}
	// Some changed: the files are rebuilt from all three, so the unchanged
	// ones are asked for again in full (no items are kept between syncs).
	for _, kind := range unchanged {
		d, err := fetch(FullFetch(ctx), kind)
		if err == nil && d.Unchanged {
			err = fmt.Errorf("304 Not Modified to a request without validators")
		}
		if err != nil {
			s.problem("download_failed", fmt.Sprintf("%s: %v; nothing written, last files kept", kind, err))
			return res, fmt.Errorf("%s download: %w (nothing written)", kind, err)
		}
		res.Downloads[kind] = d
		for _, p := range d.Problems {
			s.problem("download_data", p)
		}
	}
	// A sharp drop in vCenters (half or more gone) in any download is
	// believed only when it repeats ConfirmReads fetches in a row.
	// One guard over all three downloads: the fewest vCenters in any of
	// them against the most last time.
	if s.prev == nil {
		s.prev = map[string]int{}
	}
	prev, cur, which := 0, -1, ""
	for _, kind := range Kinds {
		if s.dsHeld && kind == KindDS {
			continue
		}
		p, ok := s.prev[kind]
		if !ok {
			p = len(have) // after a restart: the files on disk
		}
		prev = max(prev, p)
		if n := len(res.Downloads[kind].Items); cur < 0 || n < cur {
			cur, which = n, kind
		}
	}
	if !s.guard.Allow("kuparashit", s.Instance, "vcenters", prev, cur) {
		return res, fmt.Errorf("%s download has %d vCenters, last time %d: nothing written until it repeats %d times", which, cur, prev, sources.ConfirmReads)
	}
	for _, kind := range Kinds {
		if s.dsHeld && kind == KindDS {
			continue
		}
		s.prev[kind] = len(res.Downloads[kind].Items)
	}

	groups := vcGroups(res.Downloads)
	last := s.written
	vcs := make([]string, 0, len(groups))
	for vc := range groups {
		vcs = append(vcs, vc)
	}
	sort.Strings(vcs)
	res.Held = s.holdThin(groups, vcs, res.Downloads, have)
	s.lastVCs = vcs
	written := map[string]bool{}
	for _, vc := range vcs {
		name := FileName(vc)
		if written[name] {
			s.problem("download_data", fmt.Sprintf("vCenters %q and another share the file name %s; one is lost", vc, name))
		}
		written[name] = true
		p := filepath.Join(s.Dir, name)
		// Streamed to a temporary file and renamed only when it differs.
		changed, err := writeIfChanged(p, func(w io.Writer) error { return writeDoc(w, vc, groups[vc], res.Downloads) }, true)
		if err != nil {
			return res, fmt.Errorf("write %s: %w", p, err)
		}
		if !changed {
			res.Same++
			continue
		}
		res.Written = append(res.Written, vc)
	}
	if s.absent == nil {
		s.absent = map[string]int{}
	}
	for name := range s.absent {
		if written[name] {
			delete(s.absent, name)
		}
	}
	for name := range have {
		if written[name] {
			continue
		}
		s.absent[name]++
		vc := strings.TrimSuffix(name, ".json")
		if s.absent[name] < AbsentFetches {
			res.Kept = append(res.Kept, vc)
			s.problem("vcenter_absent", fmt.Sprintf("%s is in no download (%d of %d fetches); its last file is kept", vc, s.absent[name], AbsentFetches))
			continue
		}
		if err := os.Remove(filepath.Join(s.Dir, name)); err != nil && !os.IsNotExist(err) {
			return res, err
		}
		delete(s.absent, name)
		res.Removed = append(res.Removed, vc)
		s.problem("vcenter_removed", fmt.Sprintf("%s was in no download %d fetches in a row; its file is removed", vc, AbsentFetches))
	}
	sort.Strings(res.Kept)
	sort.Strings(res.Removed)
	s.written = map[string]map[string]int{}
	for _, vc := range vcs {
		m := map[string]int{}
		for _, kind := range Kinds {
			m[kind] = len(res.Downloads[kind].Items[vc])
			for _, sp := range groups[vc] {
				if sp != vc {
					m[kind] += len(res.Downloads[kind].Items[sp])
				}
			}
		}
		s.written[FileName(vc)] = m
	}
	for name := range have { // kept absent files: their counts stay the last good
		if _, ok := s.written[name]; !ok && !slices.Contains(res.Removed, strings.TrimSuffix(name, ".json")) {
			if m := last[name]; m != nil {
				s.written[name] = m
			}
		}
	}
	s.counts = countsOf(res.Downloads)
	s.onDisk = s.files()
	res.Counts = s.counts
	res.Stale, res.DataTime = s.stale(vcs)
	if progress != nil {
		progress(len(Kinds)+1, len(Kinds)+1)
	}
	return res, nil
}

// holdThin checks each vCenter in each download against the last good sync
// (after a restart: its file on disk). A vCenter missing from one download
// while the others have it (its vm list was not exported this time), or
// with far fewer items than last time (sources.Shrunk: an export job cut
// short behind the API), would empty or thin that vCenter's file and wipe
// its VMs or hosts from the topology. Its last items are written instead,
// with a problem, until the thin answer repeats sources.ConfirmReads times
// (a real decommission). It changes dl in place and returns "<vc> <kind>"
// of each part held.
func (s *Syncer) holdThin(groups map[string][]string, vcs []string, dl map[string]*Download, have map[string]bool) []string {
	var held []string
	live := map[string]bool{}
	for _, vc := range vcs {
		name := FileName(vc)
		var old map[string]map[string]json.RawMessage
		readOld := func() map[string]map[string]json.RawMessage {
			if old == nil && have[name] {
				var err error
				if old, err = readSections(filepath.Join(s.Dir, name)); err != nil {
					old = map[string]map[string]json.RawMessage{}
					s.problem("download_data", fmt.Sprintf("%s: last file unreadable (%v): a thin download cannot be held", name, err))
				}
			}
			return old
		}
		for _, kind := range Kinds {
			key := vc + " " + kind
			live[key] = true
			cur := 0
			for _, sp := range groups[vc] {
				cur += len(dl[kind].Items[sp])
			}
			if s.dsHeld && kind == KindDS {
				// Not read this time: the last datastores, however many times in a row.
				if items := readOld()[section[kind]]; len(items) > 0 {
					for _, sp := range groups[vc] {
						delete(dl[kind].Items, sp)
					}
					dl[kind].Items[vc] = items
				}
				continue
			}
			prev, ok := s.written[name][kind]
			if !ok {
				prev = len(readOld()[section[kind]])
			}
			if !sources.Shrunk(prev, cur) {
				if _, was := s.heldKeys[key]; was {
					s.setKept(key, false)
					delete(s.heldKeys, key)
				}
				continue
			}
			n := s.heldKeys[key] + 1
			if n >= sources.ConfirmReads {
				s.setKept(key, false)
				delete(s.heldKeys, key)
				s.problem("shrink_accepted", fmt.Sprintf("%s: the %s download has %d of its items, last time %d: believed, seen %d fetches in a row", vc, kind, cur, prev, n))
				continue
			}
			items := readOld()[section[kind]]
			if len(items) == 0 {
				continue // nothing to hold (no file): the thin answer is all there is
			}
			if s.heldKeys == nil {
				s.heldKeys = map[string]int{}
			}
			s.heldKeys[key] = n
			s.setKept(key, true)
			for _, sp := range groups[vc] {
				delete(dl[kind].Items, sp)
			}
			dl[kind].Items[vc] = items
			held = append(held, key)
			what := fmt.Sprintf("has %d of its items", cur)
			if cur == 0 {
				what = "is missing it"
			}
			s.problem("shrink_kept_last_good", fmt.Sprintf("%s: the %s download %s, last time %d; its last %s items are kept (fetch %d of %d before it is believed)",
				vc, kind, what, prev, kind, n, sources.ConfirmReads))
		}
	}
	// A vCenter held before and gone from every download now: clear its
	// "kept" mark (the absent-file rule above takes over).
	for k := range s.heldKeys {
		if !live[k] {
			s.setKept(k, false)
			delete(s.heldKeys, k)
		}
	}
	return held
}

// setKept sets sanset_inventory_kept{source="kuparashit",object="<vc> <kind>"},
// which the Sources page shows (as sources.Guard does).
func (s *Syncer) setKept(key string, kept bool) {
	v := 0.0
	if kept {
		v = 1
	}
	metrics.Gauge(fmt.Sprintf(`sanset_inventory_kept{source=%q,instance=%q,object=%q}`, "kuparashit", s.Instance, key), v)
}

// readSections reads an export file's esx, vms and ds maps, items raw.
func readSections(path string) (map[string]map[string]json.RawMessage, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(CleanText(b), &top); err != nil {
		return nil, err
	}
	out := map[string]map[string]json.RawMessage{}
	for k, v := range top {
		var m map[string]json.RawMessage
		if json.Unmarshal(v, &m) == nil {
			out[strings.ToLower(k)] = m
		}
	}
	return out, nil
}

// stale finds the vCenters among vcs whose file is StaleAfter older than the
// newest file, says each once, and returns them with the newest file's time.
func (s *Syncer) stale(vcs []string) ([]string, time.Time) {
	now := time.Now()
	if s.now != nil {
		now = s.now()
	}
	mt := map[string]time.Time{}
	var newest time.Time
	for _, vc := range vcs {
		if st, err := os.Stat(filepath.Join(s.Dir, FileName(vc))); err == nil {
			mt[vc] = st.ModTime()
			if st.ModTime().After(newest) {
				newest = st.ModTime()
			}
		}
	}
	var out []string
	said := map[string]bool{}
	for _, vc := range vcs {
		t, ok := mt[vc]
		if !ok || newest.Sub(t) < StaleAfter {
			continue
		}
		out = append(out, vc)
		said[vc] = true
		if !s.staleVCs[vc] {
			s.problem("vcenter_stale", fmt.Sprintf("%s: unchanged for %s while other vCenters changed (last change %s): kuparashit may have stopped reading this vCenter",
				vc, now.Sub(t).Round(time.Hour), t.UTC().Format(time.RFC3339)))
		}
	}
	s.staleVCs = said
	return out, newest
}
