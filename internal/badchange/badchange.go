// Package badchange finds rollouts (one component moving from one version to
// another across many objects) and says whether the new version brings more
// faults than the old one, in the way of Microsoft's Gandalf (NSDI 2020):
//
//   - A fault on an object after it got the new version is a vote against the
//     version. A fault on an object still on the old version, in the same
//     calendar window, or on an upgraded object before its change, is a veto:
//     the fault happens without the new version too.
//   - Correlation in time (faults start after each object's own change, not
//     on one day for all) and in space (on the upgraded objects, not on their
//     neighbours) is what the per-object exposure windows below measure.
//
// Rates are faults per object-hour. Under "the version changes nothing", the
// faults of both groups split by their exposure, so the upgraded side's count
// is binomial with p = upgraded hours / all hours; a small upper-tail
// probability with a large ratio and enough objects and hours is a "stop".
//
// Verdicts and numbers come from this code only; a model may word the note.
package badchange

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// Object is one object's current version of one component.
type Object struct {
	Ref, Name, Kind, Place, Component, Version string
}

// Upgrade is one recorded version change of one object. It happened
// between Since and At (two inventory reads).
type Upgrade struct {
	Ref, Name, Component, From, To string
	Since, At                      time.Time
}

// Event is one fault (or N of them) on one object at one time.
type Event struct {
	Ref, Kind string
	At        time.Time
	N         int // 0 counts as 1
}

// Fault kinds.
const (
	KindPath    = "path"    // path flaps, HBA logouts, ports going down
	KindPort    = "port"    // port errors (CRC)
	KindDrain   = "drain"   // slow drain (credit loss)
	KindLatency = "latency" // off-normal latency
	KindCheck   = "check"   // setup-check findings and problems that appeared
	KindRebuild = "rebuild" // PowerFlex rebuilds
	KindEMS     = "ems"     // ONTAP EMS errors
)

// Kinds lists the fault kinds in display order with their labels.
var Kinds = [][2]string{
	{KindPath, "path flaps"}, {KindPort, "port errors"}, {KindDrain, "slow drain"}, {KindLatency, "off-normal latency"},
	{KindCheck, "new setup findings"}, {KindRebuild, "PowerFlex rebuilds"}, {KindEMS, "ONTAP EMS errors"},
}

// Label names a fault kind.
func Label(kind string) string {
	for _, k := range Kinds {
		if k[0] == kind {
			return k[1]
		}
	}
	return kind
}

// Rules are the significance guard and the verdict thresholds.
type Rules struct {
	MinObjects     int           // upgraded objects needed before a "stop"
	MinHours       float64       // hours since the first change before a "stop"
	MinObjectHours float64       // exposure needed on each side
	Settle         time.Duration // after a change, faults of the change itself (reboot, logouts) are not counted
	StopRatio      float64
	StopP          float64
	StopMin        int // votes needed for a stop
	WatchRatio     float64
	WatchP         float64
	WatchMin       int
}

// DefaultRules: stop at 2x with p < 0.01 and 5 faults on 3 objects 6 hours
// after the first change; watch at 1.5x with p < 0.05 and 3 faults.
var DefaultRules = Rules{
	MinObjects: 3, MinHours: 6, MinObjectHours: 24, Settle: time.Hour,
	StopRatio: 2, StopP: 0.01, StopMin: 5,
	WatchRatio: 1.5, WatchP: 0.05, WatchMin: 3,
}

// Input is everything one analysis needs.
type Input struct {
	Now time.Time
	// From: faults are known from here on (the metrics window). Exposure
	// before it is not counted.
	From     time.Time
	Objects  []Object
	Upgrades []Upgrade
	Events   []Event
	// Measured: fault kind -> "" when its faults are in Events, else why not
	// ("no metrics database", "not collected"). A kind missing is not shown.
	Measured map[string]string
	Rules    Rules
}

// Verdicts.
const (
	Fine  = "fine"
	Watch = "watch"
	Stop  = "stop"
)

// Score compares one fault kind on the two sides of one rollout.
type Score struct {
	Kind, Label string
	Measured    bool
	Note        string // why not measured
	// Votes: faults on upgraded objects after their change. Vetoes: faults
	// on objects on the old version in the same window.
	Votes, Vetoes          int
	NewHours, OldHours     float64 // object-hours on each side
	Expected, Ratio, P     float64
	Verdict                string
	NewObjects, OldObjects int // objects with at least one fault, per side
}

// Member is one object of a rollout.
type Member struct {
	Ref, Name, Place string
	At               time.Time `json:",omitempty"` // when the change was seen (upgraded objects)
	Faults           int       // faults counted on this object (votes, or vetoes for old ones)
}

// Rollout is one component going from one version to another.
type Rollout struct {
	ID                    string // component|from|to
	Component, From, To   string
	Kind, Noun            string // object kind and its plural ("hosts")
	Upgraded, Total       int    // Total: upgraded + still on From
	Started, Last         time.Time
	Hours                 float64 // since the first change
	Downgrade             bool
	Scores                []Score
	Verdict, Reason       string
	Early                 string // set when the guard holds back a verdict
	Members, Pending      []Member
	MembersMore, PendMore int // members left out of the lists
}

// capPerDay is the most faults one object counts per day of exposure.
const capPerDay = 4

func dayCap(hours float64) int { return max(1, int(math.Ceil(capPerDay*hours/24))) }

// listMax caps the member lists sent per rollout.
const listMax = 200

type span struct{ a, b time.Time }

func (s span) hours() float64 {
	if !s.b.After(s.a) {
		return 0
	}
	return s.b.Sub(s.a).Hours()
}

func (s span) has(t time.Time) bool { return !t.Before(s.a) && t.Before(s.b) }

func clip(s span, from, to time.Time) span {
	if s.a.Before(from) {
		s.a = from
	}
	if s.b.After(to) {
		s.b = to
	}
	return s
}

// Analyze groups the upgrades into rollouts and scores each.
func Analyze(in Input) []Rollout {
	r := in.Rules
	if r.MinObjects == 0 {
		r = DefaultRules
	}
	now := in.Now
	cur := map[string]Object{} // ref|component
	for _, o := range in.Objects {
		cur[o.Ref+"\x00"+o.Component] = o
	}
	ups := append([]Upgrade(nil), in.Upgrades...)
	sort.SliceStable(ups, func(i, j int) bool { return ups[i].At.Before(ups[j].At) })
	timeline := map[string][]Upgrade{} // ref|component -> its changes, oldest first
	type gkey struct{ c, f, t string }
	groups := map[gkey][]Upgrade{}
	var order []gkey
	for _, u := range ups {
		k := u.Ref + "\x00" + u.Component
		timeline[k] = append(timeline[k], u)
		g := gkey{u.Component, u.From, u.To}
		if _, ok := groups[g]; !ok {
			order = append(order, g)
		}
		groups[g] = append(groups[g], u)
	}
	events := map[string][]Event{}
	for _, e := range in.Events {
		events[e.Ref] = append(events[e.Ref], e)
	}

	var out []Rollout
	for _, g := range order {
		us := groups[g]
		// The latest such change per object.
		last := map[string]Upgrade{}
		for _, u := range us {
			last[u.Ref] = u
		}
		ro := Rollout{ID: g.c + "|" + g.f + "|" + g.t, Component: g.c, From: g.f, To: g.t, Started: us[0].At, Last: us[len(us)-1].At}
		ro.Downgrade = cmpVersions(g.t, g.f) < 0
		ro.Hours = now.Sub(ro.Started).Hours()
		// The same calendar window on both sides: from the first change.
		// With nothing left on the old version, the days before the rollout
		// are the comparison instead (as long as it ran, 1 to 7 days).
		winFrom := ro.Started
		pending := false
		for _, o := range in.Objects {
			if o.Component == g.c && o.Version == g.f {
				if _, up := last[o.Ref]; !up {
					pending = true
					break
				}
			}
		}
		if !pending {
			winFrom = ro.Started.Add(-min(max(now.Sub(ro.Started), 24*time.Hour), 7*24*time.Hour))
		}
		if winFrom.Before(in.From) {
			winFrom = in.From
		}

		type side struct {
			ref, name, place string
			at               time.Time
			newS, oldS       span
			hasNew           bool
		}
		var sides []side
		for ref, u := range last {
			k := ref + "\x00" + g.c
			o := cur[k]
			if ro.Kind == "" {
				ro.Kind = o.Kind
			}
			s := side{ref: ref, name: firstNonEmpty(o.Name, u.Name), place: o.Place, at: u.At, hasNew: true}
			// New version: from the change (plus settle) to the next change of this object.
			end := now
			low := in.From // its old version started here at the earliest
			for _, x := range timeline[k] {
				if x.At.After(u.At) {
					end = x.Since
					break
				}
				if x.At.Before(u.At) && x.To == g.f && x.At.After(low) {
					low = x.At.Add(r.Settle) // it came to the old version recently
				}
			}
			s.newS = clip(span{u.At.Add(r.Settle), end}, winFrom, now)
			before := u.Since
			if before.IsZero() {
				before = u.At
			}
			before = before.Add(-30 * time.Minute)
			// Old version: the rollout's window before its change, and at
			// least as long as its time on the new one (its own before and
			// after, so a fault it always had counts the same on both sides).
			oldFrom := winFrom
			if b := before.Add(-time.Duration(s.newS.hours() * float64(time.Hour))); b.Before(oldFrom) {
				oldFrom = b
			}
			s.oldS = clip(span{oldFrom, before}, low, now)
			sides = append(sides, s)
		}
		for _, o := range in.Objects {
			if o.Component != g.c || o.Version != g.f {
				continue
			}
			if _, up := last[o.Ref]; up {
				continue
			}
			if ro.Kind == "" {
				ro.Kind = o.Kind
			}
			startOld := winFrom
			for _, x := range timeline[o.Ref+"\x00"+g.c] {
				if x.To == g.f && x.At.After(startOld) {
					startOld = x.At.Add(r.Settle)
				}
			}
			sides = append(sides, side{ref: o.Ref, name: o.Name, place: o.Place, oldS: clip(span{startOld, now}, winFrom, now)})
		}
		sort.Slice(sides, func(i, j int) bool {
			if sides[i].hasNew != sides[j].hasNew {
				return sides[i].hasNew
			}
			if !sides[i].at.Equal(sides[j].at) {
				return sides[i].at.Before(sides[j].at)
			}
			return sides[i].name < sides[j].name
		})
		ro.Noun = noun(ro.Kind)
		for _, s := range sides {
			if s.hasNew {
				ro.Upgraded++
			}
		}
		ro.Total = len(sides)

		faults := map[string]int{}
		for _, kd := range Kinds {
			kind := kd[0]
			why, listed := in.Measured[kind]
			if !listed || !applies(kind, ro.Kind) {
				continue
			}
			sc := Score{Kind: kind, Label: kd[1], Measured: why == "", Note: why}
			if sc.Measured {
				for _, s := range sides {
					sc.NewHours += s.newS.hours()
					sc.OldHours += s.oldS.hours()
					var nv, no int
					for _, e := range events[s.ref] {
						if e.Kind != kind {
							continue
						}
						n := max(e.N, 1)
						switch {
						case s.hasNew && s.newS.has(e.At):
							nv += n
						case s.oldS.has(e.At):
							no += n
						}
					}
					// One object counts at most capPerDay faults a day on each
					// side: a port flapping all fortnight is one noisy object,
					// not the old version's fault rate.
					nv, no = min(nv, dayCap(s.newS.hours())), min(no, dayCap(s.oldS.hours()))
					sc.Votes += nv
					sc.Vetoes += no
					if nv > 0 {
						sc.NewObjects++
					}
					if no > 0 {
						sc.OldObjects++
					}
					faults[s.ref] += nv + no
				}
				score(&sc, r, ro.Upgraded, ro.Hours)
			}
			ro.Scores = append(ro.Scores, sc)
		}
		ro.Verdict, ro.Reason, ro.Early = verdict(ro, r)
		for _, s := range sides {
			m := Member{Ref: s.ref, Name: s.name, Place: s.place, At: s.at, Faults: faults[s.ref]}
			if s.hasNew {
				if len(ro.Members) < listMax {
					ro.Members = append(ro.Members, m)
				} else {
					ro.MembersMore++
				}
			} else if len(ro.Pending) < listMax {
				ro.Pending = append(ro.Pending, m)
			} else {
				ro.PendMore++
			}
		}
		out = append(out, ro)
	}
	rank := map[string]int{Stop: 0, Watch: 1, Fine: 2}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if rank[a.Verdict] != rank[b.Verdict] {
			return rank[a.Verdict] < rank[b.Verdict]
		}
		return a.Last.After(b.Last)
	})
	return out
}

// score fills Expected, Ratio, P and the kind's verdict.
func score(sc *Score, r Rules, upgraded int, hours float64) {
	if sc.OldHours > 0 {
		sc.Expected = sc.NewHours * float64(sc.Vetoes) / sc.OldHours
	}
	if sc.Votes > 0 {
		sc.Ratio = float64(sc.Votes) / math.Max(sc.Expected, 0.5)
	}
	sc.P = 1
	if all := sc.NewHours + sc.OldHours; all > 0 && sc.Votes > 0 {
		sc.P = BinomialTail(sc.Votes+sc.Vetoes, sc.Votes, sc.NewHours/all)
	}
	sc.Verdict = Fine
	guard := upgraded >= r.MinObjects && hours >= r.MinHours && sc.NewHours >= r.MinObjectHours && sc.OldHours >= r.MinObjectHours
	switch {
	case guard && sc.Votes >= r.StopMin && sc.Ratio >= r.StopRatio && sc.P < r.StopP:
		sc.Verdict = Stop
	case sc.Votes >= r.WatchMin && sc.Ratio >= r.WatchRatio && sc.P < r.WatchP:
		sc.Verdict = Watch
	}
}

// verdict is the rollout's worst kind, and the sentence that says why.
func verdict(ro Rollout, r Rules) (string, string, string) {
	var worst *Score
	for i := range ro.Scores {
		s := &ro.Scores[i]
		if !s.Measured || s.Verdict == Fine {
			continue
		}
		if worst == nil || rankV(s.Verdict) < rankV(worst.Verdict) ||
			(s.Verdict == worst.Verdict && s.Ratio > worst.Ratio) {
			worst = s
		}
	}
	early := ""
	switch {
	case ro.Upgraded < r.MinObjects:
		early = fmt.Sprintf("only %d of %d %s changed so far (a stop needs %d)", ro.Upgraded, ro.Total, ro.Noun, r.MinObjects)
	case ro.Hours < r.MinHours:
		early = fmt.Sprintf("first change %s ago (a stop needs %.0f hours)", dur(ro.Hours), r.MinHours)
	}
	on := fmt.Sprintf("%s on %s %s", ro.Noun, ro.Component, ro.To)
	if worst != nil {
		v := worst.Verdict
		txt := fmt.Sprintf("%s: %s have %s %s (%d vs %s expected)", v, on, times(worst.Ratio), worst.Label, worst.Votes, expText(worst.Expected))
		if v == Watch && early != "" {
			txt += "; too early for a stop: " + early
		}
		return v, txt, early
	}
	measured := 0
	for _, s := range ro.Scores {
		if s.Measured {
			measured++
		}
	}
	if measured == 0 {
		return Watch, "watch: no fault data for " + ro.Noun + " (" + notes(ro.Scores) + ")", early
	}
	if early != "" {
		return Watch, "watch: too early to tell, " + early, early
	}
	return Fine, fmt.Sprintf("looks fine: no fault rate is up on %s %s (%d of %d %s, %s)",
		ro.Component, ro.To, ro.Upgraded, ro.Total, ro.Noun, dur(ro.Hours)), ""
}

func notes(sc []Score) string {
	seen := map[string]bool{}
	var out []string
	for _, s := range sc {
		if s.Note != "" && !seen[s.Note] {
			seen[s.Note] = true
			out = append(out, s.Note)
		}
	}
	return strings.Join(out, "; ")
}

func rankV(v string) int {
	switch v {
	case Stop:
		return 0
	case Watch:
		return 1
	}
	return 2
}

func times(r float64) string {
	if r >= 10 {
		return fmt.Sprintf("%.0fx", r)
	}
	return fmt.Sprintf("%.1fx", r)
}

func expText(e float64) string {
	if e >= 10 || e == math.Trunc(e) {
		return fmt.Sprintf("%.0f", e)
	}
	return fmt.Sprintf("%.1f", e)
}

func dur(h float64) string {
	switch {
	case h < 1:
		return "under an hour"
	case h < 48:
		return fmt.Sprintf("%.0f hours", h)
	}
	return fmt.Sprintf("%.0f days", h/24)
}

// applies says whether a fault kind can be seen on an object kind.
func applies(kind, objKind string) bool {
	switch kind {
	case KindRebuild:
		return objKind == "powerflex"
	case KindEMS:
		return objKind == "ontap"
	case KindLatency:
		return objKind == "host"
	case KindPort, KindDrain, KindPath:
		return objKind != "powerflex" && objKind != "ontap"
	}
	return true
}

func noun(kind string) string {
	switch kind {
	case "host":
		return "hosts"
	case "switch":
		return "switches"
	case "array":
		return "arrays"
	case "powerflex":
		return "PowerFlex systems"
	case "ucs":
		return "UCS domains"
	case "ontap":
		return "ONTAP clusters"
	}
	return "objects"
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// BinomialTail is P(X >= k) for X ~ Binomial(n, p).
func BinomialTail(n, k int, p float64) float64 {
	if k <= 0 {
		return 1
	}
	if k > n {
		return 0
	}
	if p <= 0 {
		return 0
	}
	if p >= 1 {
		return 1
	}
	lp, lq := math.Log(p), math.Log1p(-p)
	ln, _ := math.Lgamma(float64(n + 1))
	sum := 0.0
	for i := k; i <= n; i++ {
		a, _ := math.Lgamma(float64(i + 1))
		b, _ := math.Lgamma(float64(n - i + 1))
		sum += math.Exp(ln - a - b + float64(i)*lp + float64(n-i)*lq)
	}
	return math.Min(1, sum)
}

// cmpVersions orders version strings by their numbers (as topology.CompareVersions).
func cmpVersions(a, b string) int {
	na, nb := nums(a), nums(b)
	for i := 0; i < len(na) && i < len(nb); i++ {
		if na[i] != nb[i] {
			if na[i] < nb[i] {
				return -1
			}
			return 1
		}
	}
	if len(na) != len(nb) {
		if len(na) < len(nb) {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}

func nums(s string) []int64 {
	var out []int64
	cur, in := int64(0), false
	for _, r := range s {
		if r >= '0' && r <= '9' {
			cur, in = cur*10+int64(r-'0'), true
			continue
		}
		if in {
			out = append(out, cur)
		}
		cur, in = 0, false
	}
	if in {
		out = append(out, cur)
	}
	return out
}

// Note is the three-line stop/continue note, from the numbers only. The API
// may have a model reword it; this is what shows without one.
func Note(ro Rollout) string {
	var b strings.Builder
	switch ro.Verdict {
	case Stop:
		fmt.Fprintf(&b, "Stop the %s %s → %s rollout: %d of %d %s are done.\n", ro.Component, ro.From, ro.To, ro.Upgraded, ro.Total, ro.Noun)
	case Watch:
		fmt.Fprintf(&b, "Go slowly with %s %s → %s: %d of %d %s are done.\n", ro.Component, ro.From, ro.To, ro.Upgraded, ro.Total, ro.Noun)
	default:
		fmt.Fprintf(&b, "Continue %s %s → %s: %d of %d %s are done.\n", ro.Component, ro.From, ro.To, ro.Upgraded, ro.Total, ro.Noun)
	}
	b.WriteString(upper(ro.Reason) + ".\n")
	var parts []string
	for _, s := range ro.Scores {
		if s.Measured {
			parts = append(parts, fmt.Sprintf("%s %d vs %s", s.Label, s.Votes, expText(s.Expected)))
		}
	}
	if len(parts) > 0 {
		b.WriteString("Faults after the change vs expected from the old version: " + strings.Join(parts, ", ") + ".")
	} else {
		b.WriteString("No fault data to compare.")
	}
	return b.String()
}

func upper(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
