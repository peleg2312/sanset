package topology

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// mergeSameVC joins exports that name the same vCenter into one. Two files
// can: an export split per datacenter, a copy left next to the original
// ("vc01 (1).json"), a file without a vc field named like another's vc.
// Each vCenter is one row (vcenters.name is UNIQUE): two rows failed the
// whole topology build, so the site kept an ever older snapshot.
//
// Merging, not dropping one, is the safe side: a stale copy can only add
// users to a LUN, never make one look unused. On a name both files hold,
// the first file (by name) wins. The inputs are not changed (the loader
// keeps them as its last good copies). Unread exports are left as they are.
// The returned notes say which files were joined.
func mergeSameVC(exports []*kuparashit.Export) ([]*kuparashit.Export, []joinedVC) {
	byVC := map[string][]*kuparashit.Export{}
	var order []string
	var out []*kuparashit.Export
	for _, e := range exports {
		if e.Unread {
			out = append(out, e)
			continue
		}
		// The same vCenter in another case ("VC-A", "vc-a") is the same vCenter.
		k := strings.ToLower(e.VC)
		if _, ok := byVC[k]; !ok {
			order = append(order, k)
		}
		byVC[k] = append(byVC[k], e)
	}
	var notes []joinedVC
	for _, key := range order {
		es := byVC[key]
		vc := key
		if len(es) == 1 {
			out = append(out, es[0])
			continue
		}
		sort.SliceStable(es, func(i, j int) bool { return es[i].File < es[j].File })
		vc = es[0].VC
		m := &kuparashit.Export{VC: vc, File: es[0].File,
			ESX: map[string]kuparashit.Host{}, VMs: map[string]kuparashit.VM{}, DS: map[string]kuparashit.Datastore{}}
		var files, hashes []string
		for _, e := range es {
			files = append(files, filepath.Base(e.File))
			hashes = append(hashes, e.Hash)
			m.Problems = append(m.Problems, e.Problems...)
			for k, n := range e.LeftOut {
				if m.LeftOut == nil {
					m.LeftOut = map[string]int{}
				}
				if n < 0 || m.LeftOut[k] < 0 {
					m.LeftOut[k] = -1
				} else {
					m.LeftOut[k] += n
				}
			}
			for k, v := range e.ESX {
				if _, ok := m.ESX[k]; !ok {
					m.ESX[k] = v
				}
			}
			for k, v := range e.VMs {
				if _, ok := m.VMs[k]; !ok {
					m.VMs[k] = v
				}
			}
			for k, v := range e.DS {
				if _, ok := m.DS[k]; !ok {
					m.DS[k] = v
				}
			}
		}
		sum := sha256.Sum256([]byte(strings.Join(hashes, ",")))
		m.Hash = hex.EncodeToString(sum[:])
		note := fmt.Sprintf("%d export files name vCenter %s (%s): read as one", len(es), vc, strings.Join(files, ", "))
		m.Problems = append(m.Problems, note)
		notes = append(notes, joinedVC{VC: vc, Files: strings.Join(files, ", "), Note: note})
		out = append(out, m)
	}
	return out, notes
}

// joinedVC is one vCenter whose export files were read as one.
type joinedVC struct{ VC, Files, Note string }
