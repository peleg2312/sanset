package api

// Old numbers in a VM's diagnosis (review F27, docs/freshness.md): when the
// Unisphere or PowerFlex gateway behind the VM's array is past its stale
// limit, the array's steps are not "fine": they carry the age, the page
// greys them, and a VM that is not slow gets "not known now", never a green
// "Healthy". Applied per answer on a copy (the diagnosis itself is cached).

import (
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/peleg2312/sanset/internal/config"
)

// pmaxHops and pflexHops are the steps whose numbers come from Unisphere and
// from the PowerFlex gateway.
var (
	pmaxHops  = []string{"fe", "tport", "group", "pool", "pmax-rdf"}
	pflexHops = []string{"pf-volume", "pf-pool", "pf-disk"}
)

func (s *Server) diagStale(d *Diagnosis) *Diagnosis {
	if s.Metrics == nil || d == nil {
		return d
	}
	f, err := s.loadFreshness()
	if err != nil || f == nil || f.Error != "" {
		return d
	}
	return f.diagStale(d)
}

// diagStale marks the steps of d fed by a stale source, on a copy; d when
// nothing is stale.
func (f *freshnessResp) diagStale(d *Diagnosis) *Diagnosis {
	stale := map[string]SourceAge{}
	for _, a := range f.Sources {
		if a.Stale && a.AgeSeconds != nil && (a.Type == config.TypeUnisphere || a.Type == config.TypePowerFlex) {
			stale[a.Type+"/"+a.Name] = a
		}
	}
	if len(stale) == 0 {
		return d
	}
	pmax := map[string]string{} // array -> its stale line
	for _, arr := range d.systems {
		if _, streams := f.Streams[arr]; streams {
			continue // judged by its own stream
		}
		if a, ok := stale[config.TypeUnisphere+"/"+f.Arrays[arr]]; ok {
			pmax[arr] = staleShort(a, "PowerMax "+arr)
		}
	}
	pflex := map[string]string{} // system -> its stale line
	for _, h := range d.Hops {
		if !slices.Contains(pflexHops, h.Key) {
			continue
		}
		for _, it := range h.Items {
			_, q, _ := strings.Cut(it.Link, "?")
			v, _ := url.ParseQuery(q)
			sys := v.Get("system")
			if a, ok := stale[config.TypePowerFlex+"/"+f.PowerFlex[sys]]; ok && sys != "" {
				pflex[sys] = staleShort(a, "PowerFlex "+sys)
			}
		}
	}
	if len(pmax)+len(pflex) == 0 {
		return d
	}
	c := *d
	c.Hops = slices.Clone(d.Hops)
	line := func(m map[string]string) string {
		var l []string
		for _, k := range slices.Sorted(maps.Keys(m)) {
			l = append(l, m[k])
		}
		return strings.Join(l, "; ")
	}
	for i := range c.Hops {
		h := &c.Hops[i]
		switch {
		case len(pmax) > 0 && slices.Contains(pmaxHops, h.Key):
			h.Stale = line(pmax)
		case len(pflex) > 0 && slices.Contains(pflexHops, h.Key):
			h.Stale = line(pflex)
		}
	}
	c.Stale = nil
	for _, m := range []map[string]string{pmax, pflex} {
		for _, k := range slices.Sorted(maps.Keys(m)) {
			c.Stale = append(c.Stale, m[k])
		}
	}
	return &c
}

// staleShort: "PowerMax 000197900523, numbers 25 min old (Unisphere unis04 not answering)".
func staleShort(a SourceAge, what string) string {
	return what + ", numbers " + ageText(*a.AgeSeconds) + " old (" + a.Label + " " + a.Name + " not answering)"
}
