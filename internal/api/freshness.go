package api

// Data age per source (docs/freshness.md). Pages and MCP answers mark numbers
// that come from a source whose newest data is older than its limit. Built
// from the Sources page answer (no extra VictoriaMetrics query) and two small
// topology maps (which Unisphere reports which array).

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

// DefaultStaleAfter is how old a source's newest numbers may be before they
// are marked stale, per source type. Unisphere closes a 5-minute interval and
// is read a minute later, so 10 minutes is two intervals; Aria, MDS and
// PowerFlex get three 5-minute cycles. Inventory-only sources get more.
// Override with api.stale_after.
var DefaultStaleAfter = map[string]time.Duration{
	config.TypeUnisphere: 10 * time.Minute,
	config.TypeAria:      15 * time.Minute,
	config.TypeMDS:       15 * time.Minute,
	config.TypePowerFlex: 15 * time.Minute,
	config.TypeOCP:       3 * time.Hour,
	config.TypeUCS:       50 * time.Hour,
	"kuparashit":         26 * time.Hour,
}

var staleAfter atomic.Pointer[map[string]time.Duration]

// SetStaleAfter applies api.stale_after over the defaults.
func SetStaleAfter(over map[string]config.Duration) {
	m := map[string]time.Duration{}
	for k, v := range DefaultStaleAfter {
		m[k] = v
	}
	for k, v := range over {
		if v.Duration > 0 {
			m[k] = v.Duration
		}
	}
	staleAfter.Store(&m)
}

// staleLimit is the limit for a source type; unknown types get 3 intervals.
func staleLimit(typ string, interval time.Duration) time.Duration {
	m := DefaultStaleAfter
	if p := staleAfter.Load(); p != nil {
		m = *p
	}
	if d, ok := m[typ]; ok {
		return d
	}
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	return 3 * interval
}

// SourceAge is how old one source's newest numbers are.
type SourceAge struct {
	Type, Name  string
	Label       string // "Unisphere", "Aria", ...
	LastSuccess *int64 // unix seconds of the last successful pull
	// AgeSeconds: now minus the newest source timestamp (time since the last
	// success plus that pull's own lag). nil: never succeeded.
	AgeSeconds   *float64
	LimitSeconds float64
	Stale        bool
	Covers       []string // what its numbers are about: arrays, systems, the switch
	Note         string   // one line for pages and AI answers, when stale
}

type freshnessResp struct {
	Now        int64
	StaleCount int
	Sources    []SourceAge // stale first, then by type and name
	// Arrays: PowerMax array -> Unisphere source; PowerFlex: system -> source.
	Arrays    map[string]string
	PowerFlex map[string]string
	Error     string // metrics store unreachable: ages unknown
}

var sourceLabel = map[string]string{
	config.TypeAria: "Aria", config.TypeUnisphere: "Unisphere", config.TypeMDS: "MDS", config.TypePowerFlex: "PowerFlex gateway",
	config.TypeOCP: "OpenShift", config.TypeUCS: "UCS Central", "kuparashit": "vCenter exports",
}

func (s *Server) freshness(w http.ResponseWriter, r *http.Request) {
	f, err := s.loadFreshness()
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, f)
}

// loadFreshness is cached a minute (the Sources answer under it is too).
func (s *Server) loadFreshness() (*freshnessResp, error) {
	return s.freshCache.get("all", func() (*freshnessResp, error) {
		src, err := s.srcCache.get("all", func() (*sourcesResp, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			return s.loadSources(ctx, time.Now()), nil
		})
		if err != nil {
			return nil, err
		}
		objs := &topology.SourceObjects{}
		if t, err := s.Snaps.Get(); err == nil {
			v, err := s.pageCache.get(t, "sourceobjs", func() (any, error) {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				return t.SourceObjects(ctx)
			})
			if err == nil {
				objs = v.(*topology.SourceObjects)
			}
		}
		return buildFreshness(src, objs, s.sourceInterval, time.Now()), nil
	})
}

// buildFreshness turns the Sources answer into data ages.
func buildFreshness(src *sourcesResp, objs *topology.SourceObjects, interval func(string) time.Duration, now time.Time) *freshnessResp {
	out := &freshnessResp{Now: now.Unix(), Sources: []SourceAge{}, Arrays: objs.Arrays, PowerFlex: objs.PowerFlex, Error: src.Error}
	if out.Arrays == nil {
		out.Arrays = map[string]string{}
	}
	if out.PowerFlex == nil {
		out.PowerFlex = map[string]string{}
	}
	covers := map[string][]string{} // type/name -> objects
	for a, n := range out.Arrays {
		covers[config.TypeUnisphere+"/"+n] = append(covers[config.TypeUnisphere+"/"+n], a)
	}
	for sys, n := range out.PowerFlex {
		covers[config.TypePowerFlex+"/"+n] = append(covers[config.TypePowerFlex+"/"+n], sys)
	}
	for _, st := range src.Sources {
		a := SourceAge{Type: st.Type, Name: st.Name, Label: sourceLabel[st.Type], LastSuccess: st.LastSuccess}
		if a.Label == "" {
			a.Label = st.Type
		}
		iv := interval(st.Name)
		if st.Interval == "on change" {
			iv = 0
		}
		a.LimitSeconds = staleLimit(st.Type, iv).Seconds()
		a.Covers = covers[st.Type+"/"+st.Name]
		sort.Strings(a.Covers)
		if st.Type == config.TypeMDS {
			a.Covers = []string{st.Name}
		}
		if st.LastSuccess != nil {
			age := now.Sub(time.Unix(*st.LastSuccess, 0)).Seconds()
			if st.LagSeconds != nil && *st.LagSeconds > 0 {
				age += *st.LagSeconds
			}
			age = max(age, 0)
			a.AgeSeconds = &age
			a.Stale = age > a.LimitSeconds
		}
		if a.Stale {
			a.Note = staleLine(a, a.Covers)
			out.StaleCount++
		}
		out.Sources = append(out.Sources, a)
	}
	sort.SliceStable(out.Sources, func(i, j int) bool {
		x, y := out.Sources[i], out.Sources[j]
		if x.Stale != y.Stale {
			return x.Stale
		}
		if x.Type != y.Type {
			return x.Type < y.Type
		}
		return x.Name < y.Name
	})
	return out
}

// staleLine: "PowerMax 000197900412 numbers are 25 min old (Unisphere unis01 last answered 21:10)".
func staleLine(a SourceAge, objs []string) string {
	var subj string
	list := strings.Join(objs, ", ")
	if len(objs) > 4 {
		list = strings.Join(objs[:4], ", ") + fmt.Sprintf(" and %d more", len(objs)-4)
	}
	switch a.Type {
	case config.TypeUnisphere:
		subj = strings.TrimSpace("PowerMax " + list)
	case config.TypePowerFlex:
		subj = strings.TrimSpace("PowerFlex " + list)
	case config.TypeMDS:
		subj = "Switch " + a.Name
	case config.TypeAria:
		subj = "VM latency and IOPS"
	case config.TypeOCP:
		subj = "OpenShift " + a.Name
	default:
		subj = a.Label + " " + a.Name
	}
	line := fmt.Sprintf("%s numbers are %s old", subj, ageText(*a.AgeSeconds))
	if a.LastSuccess != nil {
		line += fmt.Sprintf(" (%s %s last answered %s)", a.Label, a.Name, time.Unix(*a.LastSuccess, 0).Local().Format("15:04"))
	}
	return line
}

func ageText(sec float64) string {
	switch m := sec / 60; {
	case m < 90:
		return fmt.Sprintf("%.0f min", m)
	case m < 48*60:
		return fmt.Sprintf("%.0f h", m/60)
	default:
		return fmt.Sprintf("%.0f days", m/1440)
	}
}

// staleNote is the stale line for every stale source of the given types,
// for AI answers; "" when all are fresh (or freshness is unknown).
func (s *Server) staleNote(types []string) string {
	if len(types) == 0 || s.Metrics == nil {
		return ""
	}
	f, err := s.loadFreshness()
	if err != nil {
		return ""
	}
	return f.note(types)
}

func (f *freshnessResp) note(types []string) string {
	var lines []string
	for _, a := range f.Sources {
		if !a.Stale {
			continue
		}
		for _, t := range types {
			if a.Type == t {
				lines = append(lines, a.Note)
				break
			}
		}
	}
	return strings.Join(lines, "; ")
}
