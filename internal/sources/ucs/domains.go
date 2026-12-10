package ucs

import (
	"sort"
	"strconv"
	"strings"
)

// centralDomain is one registered domain of a computeSystem answer.
type centralDomain struct {
	id, name string
	// state: why Central may not hold this domain's current inventory
	// ("lost-visibility", "suspended" ...), "" when it is in sync.
	state string
}

// nameKey is how two domain names clash: the same file name (unsafeName)
// or the same name in another case (the topology and URLs ignore case).
func nameKey(name string) string {
	return strings.ToLower(unsafeName.ReplaceAllString(name, "_"))
}

// centralDomains names the domains of a computeSystem answer. A domain is
// named as in Central; "sys-<id>" is added when Central has no name for it
// or another domain already has that name (in any case). known holds the
// names the same source gave each sys id before: a domain keeps its name
// while Central still names it the same (or not at all), so a domain whose
// name is blank for one read, or whose namesake left Central, is not
// renamed and does not take another domain's file and history.
func centralDomains(systems []mo, known map[string]string) []centralDomain {
	var out []centralDomain
	seen := map[string]bool{}
	for _, m := range systems {
		id := strings.TrimSpace(m.getAny("id", "domainId", "sysId"))
		if id == "" {
			if mm := centralSys.FindStringSubmatch(m.get("dn")); mm != nil {
				id = mm[1]
			}
		}
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, centralDomain{id: id, name: strings.TrimSpace(m.get("name")), state: domainState(m)})
	}
	sort.Slice(out, func(i, j int) bool { return idLess(out[i].id, out[j].id) })
	taken := map[string]bool{}
	named := make([]bool, len(out))
	for i := range out {
		d := &out[i]
		p := known[d.id]
		if p == "" || taken[nameKey(p)] {
			continue
		}
		if d.name == "" || p == d.name || p == d.name+" sys-"+d.id {
			d.name, named[i] = p, true
			taken[nameKey(p)] = true
		}
	}
	for i := range out {
		d := &out[i]
		if named[i] {
			continue
		}
		if d.name == "" || taken[nameKey(d.name)] {
			d.name = strings.TrimSpace(d.name + " sys-" + d.id)
		}
		taken[nameKey(d.name)] = true
	}
	return out
}

// idLess orders sys ids as numbers ("999" before "1008").
func idLess(a, b string) bool {
	x, ex := strconv.Atoi(a)
	y, ey := strconv.Atoi(b)
	if ex == nil && ey == nil {
		return x < y
	}
	return a < b
}

// domainState reads whether Central is in touch with a domain. Central
// keeps a domain it lost contact with (or that was suspended) in
// computeSystem, but its inventory may be partly or wholly gone. Attribute
// names differ by Central version; any of them saying so counts.
func domainState(m mo) string {
	for _, attr := range []string{"operState", "connState", "connStatus", "suspendState", "operStatus"} {
		v := strings.ToLower(strings.TrimSpace(m.get(attr)))
		for _, bad := range []string{"lost", "suspend", "unreach", "unregist", "disconnect", "decommission"} {
			if strings.Contains(v, bad) {
				return v
			}
		}
	}
	return ""
}
