package metrics

import (
	"regexp"
	"strings"
	"sync/atomic"
)

// Two PowerFlex systems with the same system name (one at each site): their
// series carry the same "system" label and differ only in "instance" (the
// source name). The topology snapshot names such systems "name@site" (or
// "name@source"; topology/samesys.go) and hands the source -> name list here.
// Queries on sanset_powerflex_* then keep "instance" wherever they keep
// "system", a selector naming "name@site" reads that instance's series, and
// the answer's system label becomes the qualified name, so every page and
// join keys the two apart. Names that are unique are never touched.

type pfState struct {
	byInstance map[string][2]string // source -> {system, qualified}
	byQual     map[string][2]string // qualified -> {system, source}
}

var pfShared atomic.Pointer[pfState]

// SetPFShared sets the shared PowerFlex system names (source -> {system,
// qualified}); nil clears them. Called when a snapshot is loaded.
func SetPFShared(m map[string][2]string) {
	if len(m) == 0 {
		pfShared.Store(nil)
		return
	}
	st := &pfState{byInstance: m, byQual: map[string][2]string{}}
	for src, v := range m {
		st.byQual[v[1]] = [2]string{v[0], src}
	}
	pfShared.Store(st)
}

var pfSystemMatchRE = regexp.MustCompile(`\bsystem(=~?)"((?:[^"\\]|\\.)*)"`)

func pfSiteQuery(q string) string {
	st := pfShared.Load()
	if st == nil || !strings.Contains(q, "sanset_powerflex_") {
		return q
	}
	q = labelListRE.ReplaceAllStringFunc(q, func(m string) string {
		sub := labelListRE.FindStringSubmatch(m)
		if sub[1] == "without" {
			return m
		}
		var has, hasSys bool
		for _, l := range strings.Split(sub[3], ",") {
			switch strings.TrimSpace(l) {
			case "instance":
				has = true
			case "system":
				hasSys = true
			}
		}
		if has || !hasSys {
			return m
		}
		return sub[1] + sub[2] + "(" + sub[3] + ", instance)"
	})
	return pfSystemMatchRE.ReplaceAllStringFunc(q, func(m string) string {
		sub := pfSystemMatchRE.FindStringSubmatch(m)
		if !strings.Contains(sub[2], "@") {
			return m
		}
		if sub[1] == "=" {
			if v, ok := st.byQual[sub[2]]; ok {
				return `system="` + v[0] + `",instance="` + v[1] + `"`
			}
			return m
		}
		parts := strings.Split(sub[2], "|")
		for i, p := range parts {
			if v, ok := st.byQual[p]; ok {
				parts[i] = v[0]
			}
		}
		return `system=~"` + strings.Join(parts, "|") + `"`
	})
}

// qualifyPFSeries gives the series of a shared system name its qualified
// name, from their instance label.
func qualifyPFSeries(ser []Series) {
	st := pfShared.Load()
	if st == nil {
		return
	}
	for _, s := range ser {
		if sys := s.Labels["system"]; sys != "" {
			if v, ok := st.byInstance[s.Labels["instance"]]; ok && v[0] == sys {
				s.Labels["system"] = v[1]
			}
		}
	}
}
