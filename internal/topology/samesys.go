package topology

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/ucs"
)

// Two PowerFlex systems of two sites may carry the same system name. Every
// table and page keys a system by that name, so they merged into one row.
// When two or more inventories report one name, each gets "name@site" (the
// site of its source), or "name@source" when the sites are not set or not
// different. A name that is unique keeps its plain key, so old links work.
// The mapping is derived from the inventories alone, so it is the same on
// every build and needs no state: no flip when a second system turns up.

// MetaPFShared is the meta key holding the qualified names (JSON, source ->
// [system, qualified]); the API hands it to the metrics reader, which joins
// series back to these names by their instance (source) label.
const MetaPFShared = "pflex_shared"

// qualifyPFSystems returns the inventories with shared system names
// qualified (copies; the inputs are not changed) and source -> {system,
// qualified} for the renamed ones.
func qualifyPFSystems(in Inputs) (Inputs, map[string][2]string) {
	in.PowerFlex = mergePFSameSystemID(in.PowerFlex)
	byName := map[string][]*powerflex.Inventory{}
	for _, inv := range in.PowerFlex {
		if inv != nil {
			byName[inv.System] = append(byName[inv.System], inv)
		}
	}
	var shared map[string][2]string
	var out []*powerflex.Inventory
	for _, inv := range in.PowerFlex {
		if inv == nil || len(byName[inv.System]) < 2 {
			out = append(out, inv)
			continue
		}
		if shared == nil {
			shared = map[string][2]string{}
		}
		siteOf := func(i *powerflex.Inventory) string {
			if in.Sites == nil {
				return ""
			}
			return in.Sites.Of(i.Name, i.Name)
		}
		site := siteOf(inv)
		for _, o := range byName[inv.System] {
			if o != inv && siteOf(o) == site {
				site = "" // two of them at one site: the source name tells them apart
			}
		}
		q := inv.System + "@" + inv.Name
		if site != "" {
			q = inv.System + "@" + site
		}
		cp := *inv
		cp.System = q
		out = append(out, &cp)
		shared[inv.Name] = [2]string{inv.System, q}
	}
	if shared == nil {
		return in, nil
	}
	in.PowerFlex = out
	return in, shared
}

func (w *writer) pfShared(shared map[string][2]string) {
	if len(shared) == 0 {
		return
	}
	b, _ := json.Marshal(shared)
	w.exec("INSERT OR REPLACE INTO meta(key,value) VALUES(?,?)", MetaPFShared, string(b))
}

// PFShared is source -> {system, qualified} for the PowerFlex systems that
// share a name (nil when none do).
func (s *Snapshot) PFShared(ctx context.Context) map[string][2]string {
	var v string
	_ = s.db.QueryRowContext(ctx, "SELECT value FROM meta WHERE key=?", MetaPFShared).Scan(&v)
	if v == "" {
		return nil
	}
	var m map[string][2]string
	if json.Unmarshal([]byte(v), &m) != nil {
		return nil
	}
	return m
}

// PFSharedNames lists the qualified names, sorted (for tests and the probe).
func PFSharedNames(m map[string][2]string) []string {
	var out []string
	for _, v := range m {
		out = append(out, v[1])
	}
	sort.Strings(out)
	return out
}

// The same for UCS domains: two UCS Central servers (or a Central and a
// Manager) may each hold a domain of one name. Every table keys a domain by
// that name, so they merged into one. A name held by two or more inventories
// of different sources is qualified "name@site" (or "name@source"); a unique
// name keeps its plain key, and its old series (no source label) still join.

// MetaUCSShared holds the qualified UCS domains: JSON [[domain, qualified, source], ...].
const MetaUCSShared = "ucs_shared"

func qualifyUCSDomains(in Inputs) (Inputs, [][3]string) {
	srcOf := func(i *ucs.Inventory) string {
		if i.Source != "" {
			return i.Source
		}
		return i.Domain
	}
	byName := map[string]map[string]bool{} // domain -> sources holding it
	for _, inv := range in.UCS {
		if inv != nil {
			if byName[inv.Domain] == nil {
				byName[inv.Domain] = map[string]bool{}
			}
			byName[inv.Domain][srcOf(inv)] = true
		}
	}
	var shared [][3]string
	var out []*ucs.Inventory
	for _, inv := range in.UCS {
		if inv == nil || len(byName[inv.Domain]) < 2 {
			out = append(out, inv)
			continue
		}
		siteOf := func(i *ucs.Inventory) string {
			if in.Sites == nil {
				return ""
			}
			return in.Sites.Of(srcOf(i), srcOf(i))
		}
		site := siteOf(inv)
		for _, o := range in.UCS {
			if o != nil && o != inv && o.Domain == inv.Domain && srcOf(o) != srcOf(inv) && siteOf(o) == site {
				site = "" // two at one site: the source name tells them apart
			}
		}
		q := inv.Domain + "@" + srcOf(inv)
		if site != "" {
			q = inv.Domain + "@" + site
		}
		cp := *inv
		cp.Domain = q
		out = append(out, &cp)
		shared = append(shared, [3]string{inv.Domain, q, srcOf(inv)})
	}
	if shared == nil {
		return in, nil
	}
	in.UCS = out
	return in, shared
}

func (w *writer) ucsShared(shared [][3]string) {
	if len(shared) == 0 {
		return
	}
	b, _ := json.Marshal(shared)
	w.exec("INSERT OR REPLACE INTO meta(key,value) VALUES(?,?)", MetaUCSShared, string(b))
}

// UCSShared lists {domain, qualified, source} of the UCS domains that share
// a name (nil when none do).
func (s *Snapshot) UCSShared(ctx context.Context) [][3]string {
	var v string
	_ = s.db.QueryRowContext(ctx, "SELECT value FROM meta WHERE key=?", MetaUCSShared).Scan(&v)
	var m [][3]string
	if v == "" || json.Unmarshal([]byte(v), &m) != nil {
		return nil
	}
	return m
}

// mergePFSameSystemID joins inventories that carry one PowerFlex system id
// (one system read through two gateways): the first source by name is the
// main one, a later one only adds volumes and SDCs the main one lacks. The
// result is not renamed name@site, since it is one system. Copies; the
// inputs are not changed. Inventories without a system id are left alone.
func mergePFSameSystemID(in []*powerflex.Inventory) []*powerflex.Inventory {
	n := map[string]int{}
	for _, inv := range in {
		if inv != nil && inv.SystemID != "" {
			n[strings.ToLower(inv.SystemID)]++
		}
	}
	dup := false
	for _, c := range n {
		dup = dup || c > 1
	}
	if !dup {
		return in
	}
	srt := slices.Clone(in)
	sort.SliceStable(srt, func(i, j int) bool { return srt[i] != nil && (srt[j] == nil || srt[i].Name < srt[j].Name) })
	main := map[string]*powerflex.Inventory{}
	var out []*powerflex.Inventory
	for _, inv := range srt {
		if inv == nil || inv.SystemID == "" || n[strings.ToLower(inv.SystemID)] < 2 {
			out = append(out, inv)
			continue
		}
		k := strings.ToLower(inv.SystemID)
		m := main[k]
		if m == nil {
			cp := *inv
			cp.Volumes, cp.SDCs = slices.Clone(inv.Volumes), slices.Clone(inv.SDCs)
			main[k] = &cp
			out = append(out, &cp)
			continue
		}
		have := map[string]bool{}
		for _, v := range m.Volumes {
			have[v.ID] = true
		}
		for _, v := range inv.Volumes {
			if !have[v.ID] {
				m.Volumes = append(m.Volumes, v)
			}
		}
		have = map[string]bool{}
		for _, v := range m.SDCs {
			have[v.ID] = true
		}
		for _, v := range inv.SDCs {
			if !have[v.ID] {
				m.SDCs = append(m.SDCs, v)
			}
		}
	}
	return out
}
