package kuparashit

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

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
	prev   map[string]int // kind -> vCenters in the last good download
	absent map[string]int // file name -> good fetches in a row without it
}

// SyncResult says what one fetch did.
type SyncResult struct {
	Downloads map[string]*Download
	Written   []string // vCenters whose file changed
	Same      int      // files left as they were
	Kept      []string // absent vCenters whose file is kept for now
	Removed   []string // files removed (absent AbsentFetches fetches)
}

// Changed reports whether any file was written or removed.
func (r SyncResult) Changed() bool { return len(r.Written)+len(r.Removed) > 0 }

// Objects is the number of items in all downloads.
func (r SyncResult) Objects() int {
	n := 0
	for _, d := range r.Downloads {
		n += d.Count()
	}
	return n
}

func (s *Syncer) problem(kind, detail string) {
	sources.Problem("kuparashit", s.Instance, kind, detail)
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
	have := s.files()
	for i, kind := range Kinds {
		d, err := fetch(ctx, kind)
		if err != nil {
			s.problem("download_failed", fmt.Sprintf("%s: %v; nothing written, last files kept", kind, err))
			return res, fmt.Errorf("%s download: %w (nothing written)", kind, err)
		}
		res.Downloads[kind] = d
		for _, p := range d.Problems {
			s.problem("download_data", p)
		}
		if progress != nil {
			progress(i+1, len(Kinds)+1)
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
		s.prev[kind] = len(res.Downloads[kind].Items)
	}

	docs := Split(res.Downloads)
	vcs := make([]string, 0, len(docs))
	for vc := range docs {
		vcs = append(vcs, vc)
	}
	sort.Strings(vcs)
	written := map[string]bool{}
	for _, vc := range vcs {
		name := FileName(vc)
		if written[name] {
			s.problem("download_data", fmt.Sprintf("vCenters %q and another share the file name %s; one is lost", vc, name))
		}
		written[name] = true
		p := filepath.Join(s.Dir, name)
		if old, err := os.ReadFile(p); err == nil && bytes.Equal(old, docs[vc]) {
			res.Same++
			continue
		}
		if err := WriteFileAtomic(p, docs[vc]); err != nil {
			return res, fmt.Errorf("write %s: %w", p, err)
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
	if progress != nil {
		progress(len(Kinds)+1, len(Kinds)+1)
	}
	return res, nil
}
