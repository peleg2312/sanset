package api

// Plan gaps: what is missing between the steps of a change plan, found by
// SANset code from the plan's steps, the topology and the other saved plans
// (a fabric B step right after a fabric A step with no wait for the hosts to
// log back in; no rollback; a PowerFlex SDS step while its protection domain
// rebuilds; another ticket on the same switch or array in an overlapping
// window; firmware on a switch that carries the only path of some hosts).
// And the quietest 2-4 hour windows of the next 7 days for what the plan
// touches, from 4 weeks of hour-of-week load.

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// PlanGap is one thing missing from the plan.
type PlanGap struct {
	Kind     string // fabric-wait | rollback | pf-rebuild | pf-same-domain | overlap | only-path
	Severity string // stop | check
	Steps    []int  `json:",omitempty"`
	Text     string
}

var (
	verifyRe   = regexp.MustCompile(`(?i)\b(verify|verified|check|confirm|wait|validate|ensure|make sure|re-?log(in|s)?|flogi|paths? (are |is )?(up|ok|back|restored)|all paths|multipath|esxcli)`)
	rollbackRe = regexp.MustCompile(`(?i)\b(roll ?back|back ?out|revert|fall ?back|undo|restore the previous|backout)`)
	firmwareRe = regexp.MustCompile(`(?i)\b(firmware|nx-?os|upgrade|update|reload|reboot|issu|code|patch)`)
)

// stepFabrics are the fabrics (A, B) a down step takes switches, ports, a
// fabric or a UCS FI of.
func stepFabrics(st PlanStep, n *topology.PlanNames) []string {
	if st.Action != "down" {
		return nil
	}
	var out []string
	add := func(f string) {
		f = strings.ToUpper(strings.TrimSpace(f))
		if f != "" && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	for _, tg := range st.Targets {
		switch tg.Kind {
		case "switch":
			add(n.Fabric[tg.Value])
		case "port":
			sw, _, _ := strings.Cut(tg.Value, "/")
			add(n.Fabric[sw])
		case "fabric":
			add(tg.Value)
		case "fi":
			_, side, _ := strings.Cut(tg.Value, "/")
			add(side)
		}
	}
	sort.Strings(out)
	return out
}

// lineOf finds the line of the plan a step came from: the line that holds
// its text, else the one sharing the most words with it.
func lineOf(lines []string, text string) int {
	lt := strings.ToLower(strings.TrimSpace(text))
	for i, l := range lines {
		if lt != "" && strings.Contains(strings.ToLower(l), lt) {
			return i
		}
	}
	words := strings.Fields(lt)
	best, bi := 0, -1
	for i, l := range lines {
		ll := strings.ToLower(l)
		k := 0
		for _, w := range words {
			if len(w) > 2 && strings.Contains(ll, w) {
				k++
			}
		}
		if k > best {
			best, bi = k, i
		}
	}
	return bi
}

// waitBetween: does the plan check or wait between step a and step b
// (the lines in between, or b's own line before its action)?
func waitBetween(lines []string, steps []PlanStep, a, b int) bool {
	for k := a + 1; k < b; k++ {
		if verifyRe.MatchString(steps[k].Text) {
			return true
		}
	}
	la, lb := lineOf(lines, steps[a].Text), lineOf(lines, steps[b].Text)
	if la >= 0 && lb > la {
		for _, l := range lines[la+1 : lb] {
			if verifyRe.MatchString(l) {
				return true
			}
		}
	}
	return verifyRe.MatchString(steps[b].Text) || verifyRe.MatchString(steps[a].Text)
}

// planObjects are the switches, arrays, hosts and PowerFlex systems a plan
// works on, for finding plans that overlap.
func planObjects(steps []PlanStep, sgNames map[string][]string) map[string]bool {
	out := map[string]bool{}
	for _, st := range steps {
		for _, tg := range st.Targets {
			switch tg.Kind {
			case "switch":
				out["switch "+tg.Value] = true
			case "port":
				sw, _, _ := strings.Cut(tg.Value, "/")
				out["switch "+sw] = true
			case "arrayport", "director":
				a, _, _ := strings.Cut(tg.Value, "/")
				out["array "+a] = true
			case "array":
				out["array "+tg.Value] = true
			case "host":
				out["host "+hostShort(tg.Value)] = true
			case "cluster":
				out["cluster "+tg.Value] = true
			case "sds", "pfpd", "pfpool", "pfgateway":
				sys, _, _ := strings.Cut(tg.Value, "/")
				out["PowerFlex "+sys] = true
			}
		}
		for _, m := range stepSGs(st.Text, sgNames) {
			a, _, _ := strings.Cut(m.Ref, "/")
			out["array "+a] = true
		}
	}
	return out
}

// planGaps finds what is missing from a plan. from/to may be zero (no
// window: overlapping plans are not looked for).
func (s *Server) planGaps(ctx context.Context, t *topology.Snapshot, n *topology.PlanNames, text string, steps []PlanStep,
	from, to time.Time, selfID string, all []SavedPlan) []PlanGap {
	var gaps []PlanGap
	lines := strings.Split(strings.ReplaceAll(text, "\r", ""), "\n")
	// 1. Fabric A then fabric B with no wait or check in between.
	prev := -1
	for i, st := range steps {
		fb := stepFabrics(st, n)
		if len(fb) == 0 {
			continue
		}
		if prev >= 0 {
			pf := stepFabrics(steps[prev], n)
			overlap := false
			for _, f := range fb {
				if slices.Contains(pf, f) {
					overlap = true
				}
			}
			if !overlap && !waitBetween(lines, steps, prev, i) {
				gaps = append(gaps, PlanGap{Kind: "fabric-wait", Severity: "check", Steps: []int{steps[prev].N, st.N},
					Text: fmt.Sprintf("Step %d (fabric %s) is followed by step %d (fabric %s) with no wait or check in between. Add: wait until every host has logged back in to fabric %s and all paths are up, then go on.",
						steps[prev].N, strings.Join(pf, "+"), st.N, strings.Join(fb, "+"), strings.Join(pf, "+"))})
			}
		}
		prev = i
	}
	// 2. No rollback.
	if len(steps) > 0 && !rollbackRe.MatchString(text) {
		gaps = append(gaps, PlanGap{Kind: "rollback", Severity: "check",
			Text: "No rollback step: write how to back out if a step fails (previous image, devices back to their storage group, zones restored)."})
	}
	// 3. PowerFlex: an SDS step while its domain rebuilds; SDSs of one domain without a wait.
	if sdsPD, pds, err := t.PFDomains(ctx); err == nil {
		type use struct{ step, idx int }
		byPD := map[string][]use{}
		for i, st := range steps {
			if st.Action != "down" {
				continue
			}
			for _, tg := range st.Targets {
				pd := ""
				switch tg.Kind {
				case "sds":
					pd = sdsPD[tg.Value]
				case "pfpd":
					pd = tg.Value
				}
				if pd == "" {
					continue
				}
				byPD[pd] = append(byPD[pd], use{st.N, i})
			}
		}
		pdNames := make([]string, 0, len(byPD))
		for pd := range byPD {
			pdNames = append(pdNames, pd)
		}
		sort.Strings(pdNames)
		for _, pd := range pdNames {
			us := byPD[pd]
			st := pds[pd]
			var stepNs []int
			for _, u := range us {
				if !slices.Contains(stepNs, u.step) {
					stepNs = append(stepNs, u.step)
				}
			}
			if st.DegradedBytes > 0 || st.RebuildBps > 0 || (st.State != "" && !strings.EqualFold(st.State, "active")) {
				what := "is rebuilding now"
				switch {
				case st.DegradedBytes > 0:
					what = fmt.Sprintf("is rebuilding now (%s degraded)", humanBytes(st.DegradedBytes))
				case st.RebuildBps == 0:
					what = "is " + st.State + " now"
				}
				gaps = append(gaps, PlanGap{Kind: "pf-rebuild", Severity: "stop", Steps: stepNs,
					Text: fmt.Sprintf("Protection domain %s %s: wait until it is healthy before %s, or a second failure loses data.", pd, what, strings.ToLower(stepWord(stepNs)[:1])+stepWord(stepNs)[1:])})
			}
			if len(us) >= 2 {
				nowait := false
				for k := 1; k < len(us); k++ {
					if us[k].idx == us[k-1].idx || !waitBetween(lines, steps, us[k-1].idx, us[k].idx) {
						nowait = true
					}
				}
				if nowait {
					gaps = append(gaps, PlanGap{Kind: "pf-same-domain", Severity: "stop", Steps: stepNs,
						Text: fmt.Sprintf("%s take %d SDSs of protection domain %s with no wait in between: one at a time, and wait for the rebuild to finish between them.", stepWord(stepNs), len(us), pd)})
				}
			}
		}
	}
	// 4. Another saved plan on the same switch, array, host or PowerFlex system in an overlapping window.
	if !from.IsZero() && len(all) > 0 {
		if sgNames, err := t.StorageGroupNames(ctx); err == nil {
			mine := planObjects(steps, sgNames)
			for _, o := range all {
				if o.ID == selfID || !o.From.Before(to) || !from.Before(o.To) {
					continue
				}
				var shared []string
				osteps := o.Steps
				if len(osteps) == 0 {
					osteps = parsePlan(o.Text, n)
				}
				for k := range planObjects(osteps, sgNames) {
					if mine[k] {
						shared = append(shared, k)
					}
				}
				if len(shared) == 0 {
					continue
				}
				sort.Strings(shared)
				gaps = append(gaps, PlanGap{Kind: "overlap", Severity: "check",
					Text: fmt.Sprintf("%s (%s) also works on %s in an overlapping window: move one of them or agree the order.",
						o.Ticket, windowLabel(o.From, o.To), strings.Join(shared[:min(3, len(shared))], ", "))})
			}
		}
	}
	// 5. Firmware on a switch that carries the only path of some hosts.
	for _, st := range steps {
		if st.Action != "down" || !firmwareRe.MatchString(st.Text) {
			continue
		}
		for _, tg := range st.Targets {
			if tg.Kind != "switch" {
				continue
			}
			im, err := s.impCache.get(t, "switch|"+tg.Value+";", func() (*topology.Impact, error) {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
				defer cancel()
				return t.ImpactMany(ctx, []topology.Element{{Kind: "switch", Value: tg.Value}})
			})
			if err != nil || len(im.LoseAccess) == 0 {
				continue
			}
			var hosts []string
			for _, v := range im.LoseAccess {
				if h := v.Host; h != "" && !slices.Contains(hosts, h) {
					hosts = append(hosts, h)
				}
			}
			sort.Strings(hosts)
			names := strings.Join(hosts[:min(4, len(hosts))], ", ")
			if len(hosts) > 4 {
				names += fmt.Sprintf(" and %s more", commas(float64(len(hosts)-4)))
			}
			gaps = append(gaps, PlanGap{Kind: "only-path", Severity: "stop", Steps: []int{st.N},
				Text: fmt.Sprintf("Step %d: %s carries the only path of %s (%s). Fix their other fabric first, or move their VMs off before the firmware step.",
					st.N, tg.Value, pl(len(hosts), "host", "hosts"), names)})
		}
	}
	return gaps
}

// savedPlanGaps: the gaps of a saved plan, against the other saved plans.
func (s *Server) savedPlanGaps(ctx context.Context, t *topology.Snapshot, n *topology.PlanNames, p SavedPlan, all []SavedPlan) []PlanGap {
	return s.planGaps(ctx, t, n, p.Text, p.Steps, p.From, p.To, p.ID, all)
}

// stepWord is "Step 3" or "Steps 3 and 4".
func stepWord(v []int) string {
	if len(v) == 1 {
		return fmt.Sprintf("Step %d", v[0])
	}
	s := joinInts(v[:len(v)-1])
	return fmt.Sprintf("Steps %s and %d", s, v[len(v)-1])
}

func joinInts(v []int) string {
	s := make([]string, len(v))
	for i, x := range v {
		s[i] = fmt.Sprint(x)
	}
	return strings.Join(s, ", ")
}

func humanBytes(b int64) string {
	switch {
	case b >= 1<<40:
		return fmt.Sprintf("%.1f TB", float64(b)/(1<<40))
	case b >= 1<<30:
		return fmt.Sprintf("%.0f GB", float64(b)/(1<<30))
	}
	return fmt.Sprintf("%.0f MB", float64(b)/(1<<20))
}

// windowLabel is "Tue 02:00-05:00" in the server's time zone.
func windowLabel(a, b time.Time) string {
	a, b = a.In(time.Local), b.In(time.Local)
	if a.YearDay() == b.YearDay() || b.Sub(a) < 24*time.Hour && b.Hour() == 0 && b.Minute() == 0 {
		return a.Format("Mon 02 Jan 15:04") + "-" + b.Format("15:04")
	}
	return a.Format("Mon 02 Jan 15:04") + " - " + b.Format("Mon 15:04")
}

// QuietWindow is one suggested window.
type QuietWindow struct {
	Start, End time.Time
	Label      string // "Tue 02:00-05:00"
	LoadPct    int    // its mean load as a share of the busiest hour of the week
}

// QuietResp is the quietest windows of the next 7 days for what a plan touches.
type QuietResp struct {
	Windows []QuietWindow
	Objects []string // what the load was read for
	Basis   string   // "4 weeks of hourly IOPS and port use"
	Note    string   `json:",omitempty"`
}

const (
	maxQuietSGs      = 20
	maxQuietSwitches = 12
)

// quietObjects: the storage groups and switches a plan touches.
func quietObjects(ctx context.Context, t *topology.Snapshot, n *topology.PlanNames, steps []PlanStep) (sgs, switches []string) {
	sgNames, _ := t.StorageGroupNames(ctx)
	addSG := func(r string) {
		if !slices.Contains(sgs, r) && len(sgs) < maxQuietSGs {
			sgs = append(sgs, r)
		}
	}
	addSW := func(sw string) {
		if sw != "" && !slices.Contains(switches, sw) && len(switches) < maxQuietSwitches {
			switches = append(switches, sw)
		}
	}
	var luns []string
	for _, st := range steps {
		for _, m := range stepSGs(st.Text, sgNames) {
			addSG(m.Ref)
		}
		for _, tg := range st.Targets {
			switch tg.Kind {
			case "switch":
				addSW(tg.Value)
			case "port":
				sw, _, _ := strings.Cut(tg.Value, "/")
				addSW(sw)
			case "fabric":
				for sw, f := range n.Fabric {
					if strings.EqualFold(f, tg.Value) {
						addSW(sw)
					}
				}
			case "lun":
				if len(luns) < 200 {
					luns = append(luns, tg.Value)
				}
			}
		}
	}
	if devs, err := t.DevicesByNAA(ctx, luns); err == nil {
		for _, d := range devs {
			for _, g := range d.SGs {
				addSG(d.Array + "/" + g)
			}
		}
	}
	sort.Strings(switches)
	return sgs, switches
}

// quietWindows reads 4 weeks of hourly load for the plan's storage groups
// (IOPS) and switches (port use), folds it into the 168 hours of a week,
// and returns the 3 quietest 2-4 hour windows of the next 7 days.
func (s *Server) quietWindows(ctx context.Context, t *topology.Snapshot, n *topology.PlanNames, steps []PlanStep, now time.Time) *QuietResp {
	sgs, sws := quietObjects(ctx, t, n, steps)
	out := &QuietResp{Basis: "4 weeks of hourly load, by hour of the week"}
	for _, r := range sgs {
		out.Objects = append(out.Objects, "storage group "+r)
	}
	for _, sw := range sws {
		out.Objects = append(out.Objects, "switch "+sw)
	}
	if len(out.Objects) == 0 {
		out.Note = "The plan names no storage group, LUN, switch, port or fabric to read the load of."
		return out
	}
	if s.Metrics == nil {
		out.Note = "No metrics database: no load history to pick a window from."
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	end := now.Truncate(time.Hour)
	start := end.Add(-28 * 24 * time.Hour)
	var profiles [][168]float64
	var counts []int
	read := func(q string, keep func(map[string]string) bool) error {
		ser, err := s.Metrics.QueryRange(ctx, q, start, end, time.Hour)
		if err != nil {
			return err
		}
		byT := map[int64]float64{}
		for _, x := range ser {
			if keep != nil && !keep(x.Labels) {
				continue
			}
			for _, p := range x.Points {
				if !math.IsNaN(p[1]) {
					byT[int64(p[0])] += p[1]
				}
			}
		}
		var sum [168]float64
		var k [168]int
		for ts, v := range byT {
			tt := time.Unix(ts, 0).In(time.Local)
			h := int(tt.Weekday())*24 + tt.Hour()
			sum[h] += v
			k[h]++
		}
		var prof [168]float64
		filled := 0
		for h := range prof {
			if k[h] > 0 {
				prof[h] = sum[h] / float64(k[h])
				filled++
			} else {
				prof[h] = math.NaN()
			}
		}
		if filled > 0 {
			profiles = append(profiles, prof)
			counts = append(counts, filled)
		}
		return nil
	}
	var errs []string
	if len(sgs) > 0 {
		var names []string
		want := map[string]bool{}
		for _, r := range sgs {
			_, nm, _ := strings.Cut(r, "/")
			names = append(names, nm)
			want[r] = true
		}
		// metricRE quotes for PromQL too: a raw `\.` (an SG named
		// "SG.prod") is an invalid escape in a PromQL string, and the
		// whole query was refused.
		q := `sanset_powermax_storage_group_host_ios{id=~` + metricRE(uniq(names)) + `}`
		if err := read(q, func(l map[string]string) bool { return want[l["array"]+"/"+l["id"]] }); err != nil {
			errs = append(errs, shortErr(err))
		}
	}
	if len(sws) > 0 {
		var names []string
		for _, sw := range sws {
			names = append(names, sw)
		}
		q := `avg by (instance) (sanset_mds_port_utilization_ratio{instance=~` + metricRE(uniq(names)) + `})`
		if err := read(q, nil); err != nil {
			errs = append(errs, shortErr(err))
		}
	}
	if len(profiles) == 0 {
		out.Note = "No load history for these objects."
		if len(errs) > 0 {
			out.Note = "Load history not read: " + strings.Join(errs, "; ")
		}
		return out
	}
	if slices.Min(counts) < 168*8/10 {
		out.Note = "Less than a week of history for some objects: the suggestion is rough."
	}
	// Each source normalised to its own busiest hour, then averaged.
	var load [168]float64
	for h := range load {
		sum, k := 0.0, 0
		for _, p := range profiles {
			peak := 0.0
			for _, v := range p {
				if !math.IsNaN(v) {
					peak = math.Max(peak, v)
				}
			}
			if peak > 0 && !math.IsNaN(p[h]) {
				sum += p[h] / peak
				k++
			}
		}
		if k > 0 {
			load[h] = sum / float64(k)
		} else {
			load[h] = math.NaN()
		}
	}
	out.Windows = pickQuiet(load, now)
	return out
}

// pickQuiet chooses the 3 quietest non-overlapping 2-4 hour windows that
// start in the next 7 days, from a 168-hour load profile (Sunday 00:00 first).
func pickQuiet(load [168]float64, now time.Time) []QuietWindow {
	peak := 0.0
	for _, v := range load {
		if !math.IsNaN(v) {
			peak = math.Max(peak, v)
		}
	}
	if peak <= 0 {
		return nil
	}
	type cand struct {
		start time.Time
		hours int
		mean  float64
	}
	first := now.In(time.Local).Truncate(time.Hour).Add(time.Hour)
	var cs []cand
	for i := 0; i < 7*24; i++ {
		st := first.Add(time.Duration(i) * time.Hour)
		for _, L := range []int{2, 3, 4} {
			sum, ok := 0.0, true
			for k := 0; k < L; k++ {
				tt := st.Add(time.Duration(k) * time.Hour)
				v := load[int(tt.Weekday())*24+tt.Hour()]
				if math.IsNaN(v) {
					ok = false
					break
				}
				sum += v
			}
			if ok {
				cs = append(cs, cand{st, L, sum / float64(L)})
			}
		}
	}
	// A longer window is worth a little more load.
	score := func(c cand) float64 { return c.mean/peak - 0.02*float64(c.hours) }
	sort.SliceStable(cs, func(i, j int) bool { return score(cs[i]) < score(cs[j]) })
	var out []QuietWindow
	var taken []cand
	for _, c := range cs {
		end := c.start.Add(time.Duration(c.hours) * time.Hour)
		clash := false
		for _, o := range taken {
			oe := o.start.Add(time.Duration(o.hours) * time.Hour)
			// Keep the suggestions apart: at least 6 hours between them.
			if c.start.Before(oe.Add(6*time.Hour)) && o.start.Before(end.Add(6*time.Hour)) {
				clash = true
				break
			}
		}
		if clash {
			continue
		}
		taken = append(taken, c)
		out = append(out, QuietWindow{Start: c.start, End: end, LoadPct: int(math.Round(c.mean / peak * 100)),
			Label: c.start.Format("Mon 15:04") + "-" + end.Format("15:04")})
		if len(out) == 3 {
			break
		}
	}
	return out
}
