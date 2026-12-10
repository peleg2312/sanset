package metrics

import (
	"regexp"
	"strings"
	"sync/atomic"
)

// Two UCS domains of one name on two UCS Centrals: the series of sanset_ucs_*
// carry the domain in "instance" and the SANset source in "source" (added in
// the release that wrote this; older series have no source label). The
// topology names such domains "name@site" (or "name@source"; topology
// samesys.go) and hands {domain, qualified, source} here. Queries on
// sanset_ucs_* then keep "source" wherever they keep "instance", a selector
// naming "name@site" reads that source's series, and the answer's instance
// becomes the qualified name. Unique names are never touched: no source
// label is added to their queries' answers, so old series keep joining.

type ucsState struct {
	byQual map[string][2]string // qualified -> {domain, source}
	byDS   map[[2]string]string // {domain, source} -> qualified
}

var ucsShared atomic.Pointer[ucsState]

// SetUCSShared sets the shared UCS domains; nil clears them. Called when a snapshot is loaded.
func SetUCSShared(m [][3]string) {
	if len(m) == 0 {
		ucsShared.Store(nil)
		return
	}
	st := &ucsState{byQual: map[string][2]string{}, byDS: map[[2]string]string{}}
	for _, v := range m {
		st.byQual[v[1]] = [2]string{v[0], v[2]}
		st.byDS[[2]string{v[0], v[2]}] = v[1]
	}
	ucsShared.Store(st)
}

var ucsInstMatchRE = regexp.MustCompile(`\binstance(=~?)"((?:[^"\\]|\\.)*)"`)

func ucsSiteQuery(q string) string {
	st := ucsShared.Load()
	if st == nil || !strings.Contains(q, "sanset_ucs_") {
		return q
	}
	q = labelListRE.ReplaceAllStringFunc(q, func(m string) string {
		sub := labelListRE.FindStringSubmatch(m)
		if sub[1] == "without" {
			return m
		}
		var hasSrc, hasInst bool
		for _, l := range strings.Split(sub[3], ",") {
			switch strings.TrimSpace(l) {
			case "source":
				hasSrc = true
			case "instance":
				hasInst = true
			}
		}
		if hasSrc || !hasInst {
			return m
		}
		return sub[1] + sub[2] + "(" + sub[3] + ", source)"
	})
	return ucsInstMatchRE.ReplaceAllStringFunc(q, func(m string) string {
		sub := ucsInstMatchRE.FindStringSubmatch(m)
		if !strings.Contains(sub[2], "@") {
			return m
		}
		if sub[1] == "=" {
			if v, ok := st.byQual[sub[2]]; ok {
				return `instance="` + v[0] + `",source="` + v[1] + `"`
			}
			return m
		}
		parts := strings.Split(sub[2], "|")
		for i, p := range parts {
			if v, ok := st.byQual[p]; ok {
				parts[i] = v[0]
			}
		}
		return `instance=~"` + strings.Join(parts, "|") + `"`
	})
}

// qualifyUCSSeries gives the series of a shared domain name its qualified
// name, from their source label; the source label is dropped from every
// other series, so a unique name's old and new series stay one key.
func qualifyUCSSeries(ser []Series) {
	st := ucsShared.Load()
	if st == nil {
		return
	}
	for _, s := range ser {
		src, ok := s.Labels["source"]
		if !ok {
			continue
		}
		if q, ok := st.byDS[[2]string{s.Labels["instance"], src}]; ok {
			s.Labels["instance"] = q
		} else {
			delete(s.Labels, "source")
		}
	}
}
