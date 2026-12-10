package topology

import (
	"context"
	"sort"
	"strings"
	"unicode/utf8"
)

// The header search matches the start of a word through FTS5 (fast, ranked
// first). A name is also found by any part of it ("0001", the tail of an
// NAA): names are few (about 210k, 6 MB lowercased), so each snapshot keeps
// them in memory and a scan with strings.Contains takes a few milliseconds.
// This needs no schema change. The scan only fills what the prefix match
// left of a page.

type searchRow struct {
	kind, ref, name, place string
	lower                  string // name, lowercased
}

func (s *Snapshot) searchIndex(ctx context.Context) ([]searchRow, error) {
	s.searchMu.Lock()
	defer s.searchMu.Unlock()
	if s.searchIdx != nil {
		return s.searchIdx, nil
	}
	rows, err := s.db.QueryContext(ctx, "SELECT kind, ref, name, place FROM search")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []searchRow{}
	for rows.Next() {
		var r searchRow
		if err := rows.Scan(&r.kind, &r.ref, &r.name, &r.place); err != nil {
			return nil, err
		}
		r.lower = strings.ToLower(r.name)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.searchIdx = out
	return out, nil
}

// warmSearch builds the name index in the background when a snapshot is
// opened, so the first search after a swap doesn't pay ~350 ms (it gets the
// word-start hits meanwhile). A failed build (snapshot closed) is built again
// by the next search.
func (s *Snapshot) warmSearch() {
	s.searchWarm.Store(true)
	go func() {
		defer s.searchWarm.Store(false)
		_, _ = s.searchIndex(context.Background())
	}()
}

// systemLabels are the words the UI writes before a storage system's name
// ("PowerMax 000120000001"); typed with the name they are not part of it.
var systemLabels = map[string]bool{"powermax": true, "netapp": true, "powerflex": true}

// dropSystemLabel removes a leading "PowerMax "/"NetApp "/"PowerFlex " when a
// name follows it.
func dropSystemLabel(typed []string) []string {
	if len(typed) > 1 && systemLabels[strings.ToLower(typed[0])] {
		return typed[1:]
	}
	return typed
}

// containsHits returns up to need rows whose name holds every typed term
// (or one of its other spellings, termForms), not in skip, shortest name
// first, then by name.
func (s *Snapshot) containsHits(ctx context.Context, typed []string, skip map[string]bool, need int) ([]Hit, error) {
	if need <= 0 || len(typed) == 0 {
		return nil, nil
	}
	if s.searchWarm.Load() {
		return nil, nil // index still being built after a snapshot swap: word-start hits only, for a few hundred ms
	}
	idx, err := s.searchIndex(ctx)
	if err != nil {
		return nil, err
	}
	var alts [][]string
	for _, t := range typed {
		var a []string
		for _, f := range termForms(t) {
			a = append(a, strings.ToLower(f))
		}
		alts = append(alts, a)
	}
	less := func(a, b *searchRow) bool {
		la, lb := utf8.RuneCountInString(a.name), utf8.RuneCountInString(b.name)
		if la != lb {
			return la < lb
		}
		if a.name != b.name {
			return a.name < b.name
		}
		if a.kind != b.kind {
			return a.kind < b.kind
		}
		return a.ref < b.ref
	}
	var best []*searchRow
	trim := func() {
		sort.Slice(best, func(i, j int) bool { return less(best[i], best[j]) })
		if len(best) > need {
			best = best[:need]
		}
	}
rows:
	for i := range idx {
		r := &idx[i]
		for _, a := range alts {
			ok := false
			for _, f := range a {
				if strings.Contains(r.lower, f) {
					ok = true
					break
				}
			}
			if !ok {
				continue rows
			}
		}
		if skip[r.kind+"\x00"+r.ref] {
			continue
		}
		if best = append(best, r); len(best) >= 8*need {
			trim()
		}
	}
	trim()
	out := make([]Hit, len(best))
	for i, r := range best {
		out[i] = Hit{Kind: r.kind, Ref: r.ref, Name: r.name, Where: r.place}
	}
	return out, nil
}
