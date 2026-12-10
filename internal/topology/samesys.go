package topology

import (
	"context"
	"encoding/json"
	"sort"

	"github.com/peleg2312/sanset/internal/sources/powerflex"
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
