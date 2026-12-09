package topology

import (
	"slices"
	"sort"
	"strconv"
	"strings"
)

// crossSite holds fabric lookups (FCID, domain-id port, device-alias) by
// fabric letter and site, for a zone member the zone's own site does not
// know (see buildFabric).
type crossSite map[string]map[string][]string // kind/letter-key -> site -> wwpns

func newCrossSite() crossSite { return crossSite{} }

func (c crossSite) add(kind, key, site, wwpn string) {
	k := kind + "|" + key
	if c[k] == nil {
		c[k] = map[string][]string{}
	}
	if !slices.Contains(c[k][site], wwpn) {
		c[k][site] = append(c[k][site], wwpn)
	}
}

// get returns the WWPNs of key at the one site other than site that has
// it; nil when no other site or more than one has it (ambiguous: left
// unresolved rather than guessed).
func (c crossSite) get(kind, key, site string) []string {
	var out []string
	n := 0
	for s, ws := range c[kind+"|"+key] {
		if s == site {
			continue
		}
		n++
		out = ws
	}
	if n != 1 {
		return nil
	}
	return out
}

func joinInts(v []int) string {
	v = slices.Clone(v)
	sort.Ints(v)
	s := make([]string, len(v))
	for i, x := range v {
		s[i] = strconv.Itoa(x)
	}
	return strings.Join(s, ", ")
}
