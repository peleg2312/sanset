package api

// One normal (UX audit WP4: F54, F90). A storage object's write latency is
// judged against ONE normal on every page: the array page's groups and
// volumes, the health score ("6.3x its normal 0.9 ms"), Insights, and the
// object pages' write latency tiles and verdicts. Before, the array page
// used the stored 4-week median, the health score the hour-of-week normal
// and the object page the median of the 7 days before its range, so one
// storage group read "×16 normal 0.7 ms" in a table under a banner saying
// "14.0x its normal 0.8 ms", and "normal 1.1 ms" on its own page.

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"
)

// latNorms answers THE normal of a storage object's write latency. kind is a
// baseFamilies kind (sg, pflex, ontap, vast), system its array or cluster,
// id its group or volume (ONTAP: svm/volume), as the baselines store them.
type latNorms struct {
	seas map[string]Normal  // hour-of-week normals (anomaly.go)
	st   *storedSet         // stored 4-week medians (BaselineSamples)
	live map[string]float64 // sg only, array/id: computed when none are stored
	err  error              // reading the stored ones failed
}

// latNormsOf reads the normals (all three are cached for minutes, so a page
// that asks twice pays once).
func (s *Server) latNormsOf(ctx context.Context) *latNorms {
	n := &latNorms{}
	if s.Metrics == nil {
		return n
	}
	n.seas = s.seasonalStored()
	n.st, n.err = s.stored()
	if n.st == nil || !n.st.kinds["sg"] {
		n.live, _ = s.groupNormals(ctx)
	}
	return n
}

// get is the object's normal, in the order Insights and the health score
// judge it (insights.go): its normal for this hour of the week when it has
// one, else its stored 4-week median, else (storage groups, nothing stored)
// the 4-week median computed live. ok false: too young to have a normal.
func (n *latNorms) get(kind, system, id string) (float64, bool) {
	if n == nil {
		return 0, false
	}
	if x, ok := n.seas[normKey(kind, system, id)]; ok && x.Mean > 0 {
		return x.Mean, true
	}
	if v, ok, known := n.st.norm(kind, system, id); known {
		return v, ok
	}
	if kind == "sg" {
		v, ok := n.live[system+"/"+id]
		return v, ok
	}
	return 0, false
}

// unitLat is one storage group's or volume's write latency now (15-minute
// average, as the array page reads it) against THE normal.
type unitLat struct {
	ID          string
	Now, Normal float64
	Known       bool    // the normal is known (else: too young, judged by the limit alone)
	Ratio       float64 // Now over Normal (normRatio), 0 when not known
	Slow        bool    // slowRule: the one slow rule of the array page and Home
	Level       string  // PowerMax service level ("" when not read)
	Target      float64 // its expected response time, ms (0: no target)
	OverSLO     bool    // well over the target now (sloOver)
}

// judgeLat fills a unitLat's ratio and verdicts from its now and normal.
func judgeLat(u unitLat) unitLat {
	if u.Known && u.Now >= 1 {
		u.Ratio = normRatio(u.Now, u.Normal)
	}
	u.Slow = slowRule(u.Now, u.Normal, u.Known)
	if t, ok := pmaxSLOTarget(u.Level); ok {
		u.Target = t
		u.OverSLO = sloOver(u.Now, t)
	}
	return u
}

// latText is "5.7 ms write latency, ×6.3 its normal 0.9 ms" (with the
// service level target when it has one), the words of the array page's
// health line.
func latText(u unitLat) string {
	s := fmt.Sprintf("%s write latency", msWords(u.Now))
	switch {
	case u.Known && u.Ratio > 0:
		s += fmt.Sprintf(", %s its normal %s", ratioText(u.Ratio), msWords(u.Normal))
	case !u.Known:
		s += ", normal not known yet"
	}
	if u.Target > 0 && u.OverSLO {
		s += fmt.Sprintf("; its %s service level expects about %s ms", u.Level, trimMs(u.Target))
	}
	return s
}

// msWords writes a latency for a sentence as the array page's table does
// (web/src/format.ts ms): "0.8 ms", "5.7 ms", "<0.1 ms" for cache hits.
func msWords(v float64) string {
	if v > 0 && v < 0.05 {
		return "<0.1 ms"
	}
	if v >= 1000 {
		return fmt.Sprintf("%.0f ms", math.Round(v))
	}
	return fmt.Sprintf("%.1f ms", v)
}

// latTone is how bad one slow member is, the same rule as the health
// score's slow-storage line: crit at twice the slow ratio, else warn.
func latTone(u unitLat) string {
	switch {
	case u.Slow && u.Known && u.Ratio >= 2*lim().SlowRatio:
		return "crit"
	case u.Slow, u.OverSLO:
		return "warn"
	}
	return ""
}

// pmaxGroupLats is the write latency of an array's storage groups now
// (only: these groups, nil for all) against THE normal and their service
// level, worst first: slow ones, then over their level, then by ratio.
func (s *Server) pmaxGroupLats(ctx context.Context, a string, only map[string]bool, norms *latNorms) []unitLat {
	if s.Metrics == nil {
		return nil
	}
	if norms == nil {
		norms = s.latNormsOf(ctx)
	}
	var wrt map[string]float64
	var slos map[string]string
	parallel(
		func() {
			wrt = s.instantBy(ctx, "max by (id) (avg_over_time(sanset_powermax_storage_group_write_response_time{array="+promQ(a)+"}[15m]))", "id")
		},
		func() { slos = s.pmaxSLOs(ctx, a) },
	)
	out := make([]unitLat, 0, len(wrt))
	for id, now := range wrt {
		if only != nil && !only[id] {
			continue
		}
		nrm, known := norms.get("sg", a, id)
		out = append(out, judgeLat(unitLat{ID: id, Now: now, Normal: nrm, Known: known, Level: slos[id]}))
	}
	sortLats(out)
	return out
}

// sortLats puts the worst first: slow, then over its service level, then
// by ratio to its normal, then by latency.
func sortLats(us []unitLat) {
	rank := func(u unitLat) int {
		switch {
		case u.Slow:
			return 0
		case u.OverSLO:
			return 1
		}
		return 2
	}
	sort.SliceStable(us, func(i, j int) bool {
		a, b := us[i], us[j]
		if rank(a) != rank(b) {
			return rank(a) < rank(b)
		}
		if a.Ratio != b.Ratio {
			return a.Ratio > b.Ratio
		}
		if a.Now != b.Now {
			return a.Now > b.Now
		}
		return a.ID < b.ID
	})
}

// memberLatLine rolls a pool's or a front end's storage groups up into one
// problem line (UX audit F80, F81): "1 of 11 storage groups is slow
// (SG_GEN_09: 5.7 ms write latency, ×6.3 its normal 0.9 ms)", linked to the
// worst one. what is how the groups relate ("storage groups", "storage
// groups it serves"). ok false when none is slow or over its level.
func memberLatLine(a string, lats []unitLat, what string) (ObjLine, unitLat, bool) {
	var slow, over int
	for _, u := range lats {
		switch {
		case u.Slow:
			slow++
		case u.OverSLO:
			over++
		}
	}
	if slow+over == 0 {
		return ObjLine{}, unitLat{}, false
	}
	w := lats[0]
	is := func(n int, verb string) string {
		if n == 1 {
			return "is " + verb
		}
		return "are " + verb
	}
	var head string
	switch {
	case slow > 0 && over > 0:
		head = fmt.Sprintf("%d of %d %s %s and %d more run well over their service level", slow, len(lats), what, is(slow, "slow"), over)
	case slow > 0:
		head = fmt.Sprintf("%d of %d %s %s", slow, len(lats), what, is(slow, "slow"))
	default:
		head = fmt.Sprintf("%d of %d %s run well over their service level", over, len(lats), what)
		if over == 1 {
			head = fmt.Sprintf("1 of %d %s runs well over its service level", len(lats), what)
		}
	}
	worst := w.ID + ": "
	if slow+over > 1 {
		worst = "worst " + w.ID + ": "
	}
	return ObjLine{Tone: "warn", Href: objHref("pmax-sg", "array", a, "sg", w.ID), LinkText: "Open " + w.ID,
		Text: head + " (" + worst + latText(w) + ")"}, w, true
}

// pmaxSGLatLine is a storage group's own problem line when it is slow now
// (the array page's rule, THE normal) or well over its service level:
// "SG_GEN_09 is slow: 5.7 ms write latency, ×6.3 its normal 0.9 ms; its
// Diamond service level expects about 0.6 ms".
func (s *Server) pmaxSGLatLine(ctx context.Context, a, sg string, norms *latNorms) (ObjLine, bool) {
	lats := s.pmaxGroupLats(ctx, a, map[string]bool{sg: true}, norms)
	if len(lats) == 0 {
		return ObjLine{}, false
	}
	u := lats[0]
	tone := latTone(u)
	if tone == "" {
		return ObjLine{}, false
	}
	what := "is slow"
	if !u.Slow {
		what = "runs well over its service level"
	}
	return ObjLine{Tone: tone, Text: fmt.Sprintf("%s %s: %s", sg, what, latText(u))}, true
}

// servedLatLine is a director's or port's line about the storage groups it
// serves (UX audit F81): when one is slow and the director is not busy, the
// answer an admin needs is that the cause is elsewhere: "Busy is fine (29%),
// but 1 of 12 storage groups it serves is slow (SG_GEN_09, 5.7 ms ...): the
// cause is not this director."
func (s *Server) servedLatLine(ctx context.Context, a string, groups map[string]bool, ms []ObjMetric, what string) (ObjLine, bool) {
	if len(groups) == 0 {
		return ObjLine{}, false
	}
	return servedLine(a, s.pmaxGroupLats(ctx, a, groups, nil), metricOf(ms, "busy"), what)
}

// servedLine is servedLatLine's words from the groups' latencies and the
// director's or port's busy tile. Pure, for tests.
func servedLine(a string, lats []unitLat, busy *ObjMetric, what string) (ObjLine, bool) {
	l, _, ok := memberLatLine(a, lats, "storage groups it serves")
	if !ok {
		return ObjLine{}, false
	}
	switch {
	case busy == nil || busy.Now == nil:
		l.Text += fmt.Sprintf(". Its %% busy is not read, so whether this %s is part of the cause is not known", what)
	case busy.Tone == "crit" || busy.Tone == "warn":
		l.Text = fmt.Sprintf("This %s is %.0f%% busy, and %s: it may be part of the cause", what, *busy.Now, l.Text)
	default:
		l.Text = fmt.Sprintf("Busy is fine (%.0f%%), but %s: the cause is not this %s", *busy.Now, l.Text, what)
	}
	return l, true
}

// worstNormal is a NormalOf for a "worst member" write latency tile (a
// PowerFlex pool's or system's, a NetApp aggregate's): the normal of the
// member slowest now (15-minute average), not the median of the worst-of
// line, which mixes members and read "worst 1.4 ms, normal 1.5 ms" while
// the array page said "×1.4 normal" for the same volume (UX audit F82).
// q answers one series per member; sys and id name the member from its
// labels as the baselines store it.
func (s *Server) worstNormal(kind, q string, sys, id func(map[string]string) string, norms *latNorms) func(context.Context) (float64, string, bool) {
	return func(ctx context.Context) (float64, string, bool) {
		if s.Metrics == nil {
			return 0, "", false
		}
		ser, err := s.Metrics.QueryRange(ctx, q, evalAt(ctx), evalAt(ctx), time.Minute)
		if err != nil {
			return 0, "", false
		}
		best, bv := map[string]string(nil), math.Inf(-1)
		for _, x := range ser {
			if n := len(x.Points); n > 0 && !math.IsNaN(x.Points[n-1][1]) && x.Points[n-1][1] > bv {
				best, bv = x.Labels, x.Points[n-1][1]
			}
		}
		if best == nil {
			return 0, "", false
		}
		v, ok := norms.get(kind, sys(best), id(best))
		if !ok {
			return 0, "", false
		}
		return v, "normal of " + id(best) + ", the slowest now", true
	}
}
