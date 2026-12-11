// Package incidents groups problems into incidents (docs/incidents.md).
//
// A signal is one problem SANset or Grafana sees: a root cause on Home, an
// object far off its normal, a new SAN check finding, a stale source, a
// Grafana alert. Each names the SAN path element it is about and carries
// every element on that element's path (VM -> host -> port -> switch ->
// fabric, device -> storage group -> director -> array, ...).
//
// Signals that start close together and share a path element become one
// incident, named after the lowest element they all share. Grouping is
// deterministic (no model): Apply is a pure function of the state, the time
// and what was observed. An optional model only writes ModelTitle.
//
// The package has no I/O beyond the Store interface: the API computes
// signals and blast radius from its topology snapshot and caches.
package incidents

import (
	"cmp"
	"fmt"
	"hash/fnv"
	"slices"
	"sort"
	"strings"
	"time"
)

// Signal sources.
const (
	SrcRootCause = "rootcause" // a root cause on Home (rootcause.go in internal/api)
	SrcOffNormal = "offnormal" // an object far off its normal, under no root cause
	SrcCheck     = "check"     // a new SAN health check finding
	SrcStale     = "stale"     // a source whose numbers are older than its limit
	SrcGrafana   = "grafana"   // an alert from Grafana's webhook contact point
	SrcTakeover  = "takeover"  // an ONTAP node taken over, not for an upgrade (takeover.go in internal/api)
)

// Sources lists every signal source.
var Sources = []string{SrcRootCause, SrcOffNormal, SrcCheck, SrcStale, SrcGrafana}

// Signal is one problem seen at one place.
type Signal struct {
	// Key is stable across cycles: "rc:director:000197900123",
	// "grafana:<fingerprint>", "stale:unisphere/unis01".
	Key      string
	Source   string
	Title    string
	Detail   string `json:",omitempty"`
	Severity string // crit | warn | info
	Link     string `json:",omitempty"` // the UI page that shows it
	// Element is what the signal is about ("sg:000197900123/SG_ORA"), the
	// name it gives an incident. Subjects are every element it is directly
	// about (default: Element); a busy-director cause is about the
	// directors and their array.
	Element  string
	Subjects []string `json:",omitempty"`
	// Elements is every element on the subjects' paths, subjects included.
	Elements []string `json:",omitempty"`
	// Affects: where the VMs it hits are, when narrower than its subjects
	// (busy directors: the slow storage groups behind them, not every group
	// on those directors). Empty: its subjects. For the blast radius only.
	Affects []string `json:",omitempty"`
	// Above is Element and the broader elements right above it on the SAN
	// path (a port's switch and fabric, a host's cluster), sorted. When all
	// members have it, the incident is named after the lowest element above
	// all of them: two host-side problems in one cluster name the cluster,
	// not a storage group their VMs happen to share.
	Above  []string `json:",omitempty"`
	Start  time.Time
	End    *time.Time        `json:",omitempty"` // nil: still active
	Seen   time.Time         // last time it was observed active
	Labels map[string]string `json:",omitempty"` // Grafana alert labels
}

// Active reports whether the signal has not ended.
func (s *Signal) Active() bool { return s.End == nil }

// Blast is how much an incident touches. VMs, Hosts and PVs are the ones
// affected: the union of what each member signal is about (busy directors:
// the VMs behind those directors, not every VM on their array). Reach* is
// everything whose storage runs through the incident's element, when that
// is more (context: "reachable through this array"). Members about a stale
// source count apart (StaleVMs): their numbers are old, they are not hit.
type Blast struct {
	VMs, Hosts, PVs int
	ReachVMs        int `json:",omitempty"`
	ReachHosts      int `json:",omitempty"`
	StaleVMs        int `json:",omitempty"`
	// A few names of each, for the list and the investigation agent.
	SampleVMs   []string `json:",omitempty"`
	SampleHosts []string `json:",omitempty"`
	SamplePVs   []string `json:",omitempty"`
}

// Incident is a group of signals on one part of the SAN.
type Incident struct {
	ID         string // stable: INC-20261208-0712-3fa2
	Title      string // SANset's own words (no model)
	ModelTitle string `json:",omitempty"` // short title from the model, when one is set up
	// Element is the lowest element every member shares.
	Element  string
	Severity string // worst member
	Start    time.Time
	End      *time.Time `json:",omitempty"` // nil: open
	// LastJoin is the start of the newest member: a signal must start
	// within StartGap of it to join.
	LastJoin time.Time
	Updated  time.Time
	// Shared is every element all members share.
	Shared []string `json:",omitempty"`
	// Members are the member signals, oldest first. Ended members past
	// MembersMax are dropped (Dropped counts them).
	Members []Signal
	Dropped int `json:",omitempty"`
	Blast   Blast
}

// Open reports whether the incident has not ended.
func (in *Incident) Open() bool { return in.End == nil }

// Name is the title to show: the model's when there is one.
func (in *Incident) Name() string { return cmp.Or(in.ModelTitle, in.Title) }

// Subjects is every member's subjects, sorted, without repeats.
func (in *Incident) Subjects() []string {
	var out []string
	for _, m := range in.Members {
		out = append(out, m.Subjects...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// State is everything kept between cycles (one JSON document in the Store).
type State struct {
	// Owner is the api replica that computes signals now, until OwnerUntil
	// (a lease kept in the store itself: one replica computes at a time).
	Owner      string    `json:",omitempty"`
	OwnerUntil time.Time `json:",omitempty"`
	Computed   time.Time `json:",omitempty"` // last full cycle
	// Sources are the signal sources the last full cycle could read.
	Sources   []string `json:",omitempty"`
	Incidents []*Incident
}

// Find returns the incident with id, or nil.
func (st *State) Find(id string) *Incident {
	for _, in := range st.Incidents {
		if in.ID == id {
			return in
		}
	}
	return nil
}

// Params tune the grouping. Zero values take the defaults.
type Params struct {
	// StartGap: a signal joins an incident when it starts within this of
	// the incident's newest member (15 minutes).
	StartGap time.Duration
	// MergeCutoff: nothing joins an incident this long after it started
	// (90 minutes, as Dynatrace does); a later signal opens a new one.
	MergeCutoff time.Duration
	// Quiet: an incident closes once every member has ended this long (10 minutes).
	Quiet time.Duration
	// Flap: a signal that comes back within this of ending is the same
	// signal again, not a new one (15 minutes).
	Flap time.Duration
	// AlertTTL: a firing Grafana alert not sent again for this long is
	// taken as ended (6 hours; Grafana repeats firing alerts every 4 h by default).
	AlertTTL time.Duration
	// Keep: closed incidents older than this are dropped (30 days).
	Keep time.Duration
	// MaxIncidents is how many incidents are kept (500, open ones always).
	MaxIncidents int
	// MembersMax: ended members past this many are dropped from an incident (60).
	MembersMax int
}

func (p Params) withDefaults() Params {
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&p.StartGap, 15*time.Minute)
	def(&p.MergeCutoff, 90*time.Minute)
	def(&p.Quiet, 10*time.Minute)
	def(&p.Flap, 15*time.Minute)
	def(&p.AlertTTL, 6*time.Hour)
	def(&p.Keep, 30*24*time.Hour)
	if p.MaxIncidents <= 0 {
		p.MaxIncidents = 500
	}
	if p.MembersMax <= 0 {
		p.MembersMax = 60
	}
	return p
}

// Observation is what one step saw.
type Observation struct {
	// Full holds, per source, every signal of that source active now: a
	// known signal of a source listed here and missing from its list has
	// ended. A source left out (could not be read) keeps its signals as they are.
	Full map[string][]Signal
	// Alerts are explicit updates (Grafana): firing (End nil) or resolved.
	Alerts []Signal
	// Remap are known active signals placed again with new elements, not
	// seen again: a Grafana alert that came before the topology (filed
	// under "alert:<name>") once its labels map to an object. Only their
	// elements change; the signal moves to the incident it now belongs to.
	Remap []Signal
}

// Unmapped reports whether an element is a Grafana alert's own name: its
// labels named nothing SANset knew when it came in.
func Unmapped(elem string) bool { return Kind(elem) == "alert" }

// Step is an observation at a time, for replaying history (the demo, tests).
type Step struct {
	At  time.Time
	Obs Observation
}

// Element levels: lower is more specific. Kinds:
//
//	0 vm:vc/name, pv:cluster/name
//	1 lun:naa, ds:vc/name
//	2 host:vc/name, port:switch/port, sg:array/sg, pfvol:system/volume,
//	  navol:cluster/svm/volume, wwpn:..
//	3 director:array/FA-1D, srdf:array/group, cluster:vc/cluster,
//	  pfpool:system/pool, aggr:cluster/aggr
//	4 array:id, switch:name, fi:domain/A, pfsystem:name, ontap:cluster, ocp:cluster
//	5 fabric:A, vcenter:name, source:type/name
var levels = map[string]int{
	"vm": 0, "pv": 0,
	"lun": 1, "ds": 1,
	"host": 2, "port": 2, "sg": 2, "pfvol": 2, "navol": 2, "wwpn": 2,
	"director": 3, "srdf": 3, "cluster": 3, "pfpool": 3, "aggr": 3,
	"array": 4, "switch": 4, "fi": 4, "pfsystem": 4, "ontap": 4, "ocp": 4,
	"fabric": 5, "vcenter": 5, "source": 5,
}

// Level is how broad an element is (0 a VM, 5 a whole fabric); unknown kinds are 5.
func Level(elem string) int {
	k, _, _ := strings.Cut(elem, ":")
	if l, ok := levels[k]; ok {
		return l
	}
	return 5
}

// joinLevel: two signals that share an element this specific (host, port,
// storage group, director, ESXi cluster, pool, aggregate) are related on
// their own. A broader shared element (an array, a switch with 400 hosts)
// only relates them when one of them is about that element.
const joinLevel = 3

// wide kinds relate nothing (an alert's own name or a check still groups its repeats).
var wide = map[string]bool{"fabric": true, "vcenter": true}

// Kind is an element's kind ("sg" for "sg:000197900123/SG_ORA").
func Kind(elem string) string { k, _, _ := strings.Cut(elem, ":"); return k }

// Value is an element's value ("000197900123/SG_ORA").
func Value(elem string) string { _, v, _ := strings.Cut(elem, ":"); return v }

var sevRank = map[string]int{"crit": 3, "warn": 2, "info": 1}

// worse reports whether severity a is worse than b.
func worse(a, b string) bool { return sevRank[a] > sevRank[b] }

// Apply runs one step: it updates the known signals from obs, places new
// ones into incidents, and closes and prunes incidents. Pure and
// deterministic: the same state, time and observation give the same result.
// It returns the incidents it changed.
func Apply(st *State, now time.Time, obs Observation, p Params) []*Incident {
	p = p.withDefaults()
	changed := map[*Incident]bool{}
	// Known signals: members of open incidents, and of incidents closed
	// within Flap (a signal coming back reopens its incident).
	type ref struct {
		in *Incident
		i  int
	}
	dedupe(st, now, p)
	// A key can be in several incidents (a signal that ended long ago came
	// back as a new problem): the active one, else the one that ended last.
	known := map[string]ref{}
	for _, in := range st.Incidents {
		if !in.Open() && now.Sub(*in.End) > p.Flap {
			continue
		}
		for i := range in.Members {
			m := &in.Members[i]
			if o, ok := known[m.Key]; ok {
				om := &o.in.Members[o.i]
				if om.End == nil || m.End != nil && m.End.Before(*om.End) {
					continue
				}
			}
			known[m.Key] = ref{in, i}
		}
	}
	type move struct {
		in  *Incident
		key string
	}
	var moves []move
	var fresh []Signal
	seen := map[string]bool{}
	observe := func(s Signal, explicit bool) {
		if s.Key == "" || seen[s.Key] {
			return
		}
		seen[s.Key] = true
		normalize(&s)
		r, ok := known[s.Key]
		if ok {
			m := &r.in.Members[r.i]
			if s.End != nil { // resolved (Grafana)
				if m.End == nil {
					e := *s.End
					if e.Before(m.Start) {
						e = m.Start
					}
					m.End = &e
					changed[r.in] = true
				}
				return
			}
			if explicit && m.End != nil && !s.Start.IsZero() && s.Start.Before(*m.End) {
				return // a firing message older than its resolve (a late retry): a new firing has a new start
			}
			if m.End != nil && now.Sub(*m.End) > p.Flap {
				ok = false // ended long ago: a new problem
			} else {
				if m.End != nil {
					m.End = nil
					if !r.in.Open() {
						r.in.End = nil // came back: reopen
					}
				}
				placed := m.Element
				m.Title, m.Detail, m.Severity, m.Link, m.Seen = s.Title, s.Detail, s.Severity, s.Link, now
				m.Element, m.Subjects, m.Elements, m.Above, m.Labels, m.Affects = s.Element, s.Subjects, s.Elements, s.Above, s.Labels, s.Affects
				changed[r.in] = true
				if Unmapped(placed) && !Unmapped(s.Element) {
					moves = append(moves, move{r.in, s.Key}) // now maps: place it again
				}
				return
			}
		}
		if !ok {
			if s.End != nil && !explicit {
				return
			}
			if s.End != nil && now.Sub(*s.End) > p.Flap {
				return // resolved before we ever saw it firing: nothing to show
			}
			if s.Start.IsZero() || s.Start.After(now) {
				s.Start = now
			}
			s.Seen = now
			fresh = append(fresh, s)
		}
	}
	for _, src := range sortedKeys(obs.Full) {
		for _, s := range obs.Full[src] {
			s.Source = src
			observe(s, false)
		}
	}
	for _, s := range obs.Alerts {
		s.Source = cmp.Or(s.Source, SrcGrafana)
		observe(s, true)
	}
	for _, s := range obs.Remap {
		r, ok := known[s.Key]
		if !ok || seen[s.Key] {
			continue
		}
		m := &r.in.Members[r.i]
		if m.End != nil || !Unmapped(m.Element) || Unmapped(s.Element) || s.Element == "" {
			continue
		}
		normalize(&s)
		m.Element, m.Subjects, m.Elements, m.Above = s.Element, s.Subjects, s.Elements, s.Above
		moves = append(moves, move{r.in, s.Key})
		changed[r.in] = true
	}
	// Signals of a fully observed source that were not seen have ended;
	// Grafana alerts not sent again for AlertTTL too.
	for key, r := range known {
		m := &r.in.Members[r.i]
		if m.End != nil || seen[key] {
			continue
		}
		_, full := obs.Full[m.Source]
		switch {
		case full:
			e := now
			m.End = &e
			changed[r.in] = true
		case m.Source == SrcGrafana && now.Sub(m.Seen) > p.AlertTTL:
			e := m.Seen.Add(p.AlertTTL)
			m.End = &e
			changed[r.in] = true
		}
	}
	// Alerts that now map leave the incident they were filed in by name and
	// are placed again (an incident left empty goes away: it only held them).
	for _, mv := range moves {
		i := slices.IndexFunc(mv.in.Members, func(m Signal) bool { return m.Key == mv.key && m.End == nil })
		if i < 0 {
			continue
		}
		fresh = append(fresh, mv.in.Members[i])
		mv.in.Members = slices.Delete(mv.in.Members, i, i+1)
		regroup(mv.in)
	}
	st.Incidents = slices.DeleteFunc(st.Incidents, func(in *Incident) bool { return len(in.Members) == 0 })
	// Place new signals, oldest first.
	sort.Slice(fresh, func(i, j int) bool {
		return cmp.Or(fresh[i].Start.Compare(fresh[j].Start), cmp.Compare(fresh[i].Key, fresh[j].Key)) < 0
	})
	for _, s := range fresh {
		in := best(st.Incidents, s, p)
		if in == nil {
			in = &Incident{Start: s.Start, LastJoin: s.Start, Shared: slices.Clone(s.Elements)}
			in.ID = newID(st, s)
			st.Incidents = append(st.Incidents, in)
		} else {
			in.Shared = intersect(in.Shared, s.Elements)
			if s.Start.After(in.LastJoin) {
				in.LastJoin = s.Start
			}
			if s.Start.Before(in.Start) {
				in.Start = s.Start
			}
		}
		in.Members = append(in.Members, s)
		changed[in] = true
	}
	// Close incidents whose members all ended Quiet ago.
	for _, in := range st.Incidents {
		if !in.Open() {
			continue
		}
		var last time.Time
		active := false
		for _, m := range in.Members {
			if m.End == nil {
				active = true
				break
			}
			if m.End.After(last) {
				last = *m.End
			}
		}
		if !active && len(in.Members) > 0 && now.Sub(last) >= p.Quiet {
			in.End = &last
			changed[in] = true
		}
	}
	var out []*Incident
	for _, in := range st.Incidents {
		if changed[in] {
			trim(in, p.MembersMax)
			describe(in)
			in.Updated = now
			out = append(out, in)
		}
	}
	prune(st, now, p)
	Sort(st.Incidents)
	return out
}

// dedupe drops repeats of an active signal: a key active in more than one
// place (states written before the fix of known above added a signal that
// came back to a newer incident every cycle) keeps only its newest copy.
func dedupe(st *State, now time.Time, p Params) {
	type ref struct {
		in *Incident
		i  int
	}
	last := map[string]ref{}
	n := 0
	for _, in := range st.Incidents {
		if !in.Open() && now.Sub(*in.End) > p.Flap {
			continue
		}
		for i, m := range in.Members {
			if m.End != nil {
				continue
			}
			n++
			if o, ok := last[m.Key]; ok && o.in.Members[o.i].Start.After(m.Start) {
				continue
			}
			last[m.Key] = ref{in, i}
		}
	}
	if n == len(last) {
		return
	}
	for _, in := range st.Incidents {
		if !in.Open() && now.Sub(*in.End) > p.Flap {
			continue
		}
		kept := in.Members[:0]
		for i, m := range in.Members {
			if r := last[m.Key]; m.End != nil || r.in == in && r.i == i {
				kept = append(kept, m)
			}
		}
		if len(kept) != len(in.Members) {
			in.Members = kept
			regroup(in)
			if len(kept) > 0 {
				describe(in)
				in.Updated = now
			}
		}
	}
	st.Incidents = slices.DeleteFunc(st.Incidents, func(in *Incident) bool { return len(in.Members) == 0 })
}

// regroup recomputes what an incident's members share after one left.
// Its start stays when older members were dropped (they are not here).
func regroup(in *Incident) {
	start := in.Start
	defer func() {
		if in.Dropped > 0 {
			in.Start = start
		}
	}()
	for i, m := range in.Members {
		if i == 0 {
			in.Shared, in.Start, in.LastJoin = slices.Clone(m.Elements), m.Start, m.Start
			continue
		}
		in.Shared = intersect(in.Shared, m.Elements)
		if m.Start.Before(in.Start) {
			in.Start = m.Start
		}
		if m.Start.After(in.LastJoin) {
			in.LastJoin = m.Start
		}
	}
}

// normalize fills Element, Subjects and Elements: Subjects default to the
// Element, and Elements hold both. Element may be a summary that is not a
// subject (slow-drain ports on several switches name their fabric, but a
// problem elsewhere in that fabric is not related through it).
func normalize(s *Signal) {
	if s.Element == "" && len(s.Subjects) > 0 {
		s.Element = s.Subjects[0]
	}
	if len(s.Subjects) == 0 && s.Element != "" {
		s.Subjects = []string{s.Element}
	}
	el := append(slices.Clone(s.Elements), s.Subjects...)
	el = append(el, s.Element)
	slices.Sort(el)
	s.Elements = slices.Compact(el)
	if s.Severity == "" {
		s.Severity = "warn"
	}
}

// best is the open incident s joins, or nil: it must have started at most
// MergeCutoff before s, have a member that started within StartGap of s,
// and share an element with s that relates them (see joinLevel). Of
// several, the one whose shared element stays the most specific wins, then
// the oldest.
func best(all []*Incident, s Signal, p Params) *Incident {
	var pick *Incident
	pickLevel := 99
	for _, in := range all {
		if !in.Open() || s.Start.Sub(in.Start) > p.MergeCutoff || absDur(s.Start.Sub(in.LastJoin)) > p.StartGap {
			continue
		}
		if !joins(in, s) {
			continue
		}
		lv := 99
		for _, e := range intersect(in.Shared, s.Elements) {
			lv = min(lv, Level(e))
		}
		if pick == nil || lv < pickLevel || lv == pickLevel && (in.Start.Before(pick.Start) || in.Start.Equal(pick.Start) && in.ID < pick.ID) {
			pick, pickLevel = in, lv
		}
	}
	return pick
}

// joins: s and the incident share an element that is specific enough on
// its own, or that s or a member is directly about.
//
// A whole fabric or vCenter never relates two signals, even one
// about it: a stale Aria is about its vCenters, and it took over whichever
// incident of a host or cluster in them started near it (renamed after the
// vCenter, blast radius every VM in it).
func joins(in *Incident, s Signal) bool {
	subj := in.Subjects()
	for _, e := range intersect(in.Shared, s.Elements) {
		if Level(e) <= joinLevel {
			return true
		}
		if wide[Kind(e)] {
			continue
		}
		if slices.Contains(s.Subjects, e) {
			return true
		}
		if _, ok := slices.BinarySearch(subj, e); ok {
			return true
		}
	}
	return false
}

// describe names the incident: its element, severity and title.
func describe(in *Incident) {
	in.Element = lowest(in)
	in.Severity = "info"
	lead := -1
	for i, m := range in.Members {
		if worse(m.Severity, in.Severity) {
			in.Severity = m.Severity
		}
		if lead < 0 || leads(m, in.Members[lead]) {
			lead = i
		}
	}
	if lead < 0 {
		return
	}
	t := in.Members[lead].Title
	if n := len(in.Members) + in.Dropped - 1; n > 0 {
		t += fmt.Sprintf(" (+%d signal%s)", n, plural(n))
	}
	in.Title = t
}

// leads: which member's title names the incident. Active before ended,
// SANset's own root causes before alerts and the rest, then the worst, then the
// one highest on the SAN path (the culprit, not its victim), then the oldest.
func leads(a, b Signal) bool {
	if (a.End == nil) != (b.End == nil) {
		return a.End == nil
	}
	ra, rb := srcRank(a.Source), srcRank(b.Source)
	if ra != rb {
		return ra < rb
	}
	if sevRank[a.Severity] != sevRank[b.Severity] {
		return sevRank[a.Severity] > sevRank[b.Severity]
	}
	// Same kind of signal, same weight: the one higher on the path names the
	// incident (the busy director, not the storage group that suffers from
	// it, even when the group's complaint was a minute older).
	if la, lb := leadLevel(a.Element), leadLevel(b.Element); la != lb {
		return la > lb
	}
	return a.Start.Before(b.Start)
}

// leadLevel is Level, with an alert filed under its own name (nothing known
// about it) below everything that is placed.
func leadLevel(elem string) int {
	if Unmapped(elem) {
		return -1
	}
	return Level(elem)
}

func srcRank(s string) int {
	if i := slices.Index(Sources, s); i >= 0 {
		return i
	}
	return len(Sources)
}

// lowest is the most specific shared element no more specific than any
// member's own element (two slow VMs on one datastore name the datastore's
// device; a stale Unisphere and a busy director on its array name the array).
func lowest(in *Incident) string {
	if len(in.Members) == 0 {
		return in.Element
	}
	floor := 0
	own := map[string]bool{}
	var above []string
	for i, m := range in.Members {
		floor = max(floor, Level(m.Element))
		own[m.Element] = true
		switch {
		case len(m.Above) == 0:
			above = nil
		case i == 0:
			above = m.Above
		default:
			above = intersect(above, m.Above)
		}
	}
	if len(in.Members) > 1 {
		pick, pl := "", 99
		for _, e := range above {
			if l := Level(e); l < pl || l == pl && e < pick {
				pick, pl = e, l
			}
		}
		if pick != "" {
			return pick
		}
	}
	pick, pl := "", 99
	top, tl := "", -1
	for _, e := range in.Shared {
		l := Level(e)
		if l >= floor && (l < pl || l == pl && better(e, pick, own)) {
			pick, pl = e, l
		}
		if l > tl || l == tl && better(e, top, own) {
			top, tl = e, l
		}
	}
	return cmp.Or(pick, top, in.Members[0].Element)
}

// better breaks a tie between two elements of one level: a member's own
// element first, then by name.
func better(a, b string, own map[string]bool) bool {
	if b == "" {
		return true
	}
	if own[a] != own[b] {
		return own[a]
	}
	return a < b
}

// trim drops the oldest ended members past max.
func trim(in *Incident, max int) {
	if len(in.Members) <= max {
		return
	}
	var ended []int
	for i, m := range in.Members {
		if m.End != nil {
			ended = append(ended, i)
		}
	}
	drop := map[int]bool{}
	for _, i := range ended[:min(len(ended), len(in.Members)-max)] {
		drop[i] = true
	}
	kept := in.Members[:0]
	for i, m := range in.Members {
		if !drop[i] {
			kept = append(kept, m)
		}
	}
	in.Dropped += len(drop)
	in.Members = kept
}

// prune drops closed incidents older than Keep, and the oldest closed past
// MaxIncidents (open ones are always kept). An incident closed longer than
// Flap neither groups nor reopens any more: its members' paths are dropped
// (most of the stored size; the page shows only each member's element).
func prune(st *State, now time.Time, p Params) {
	kept := st.Incidents[:0]
	for _, in := range st.Incidents {
		if in.Open() || now.Sub(*in.End) <= p.Keep {
			kept = append(kept, in)
		}
		if !in.Open() && now.Sub(*in.End) > p.Flap {
			in.Shared = nil
			for i := range in.Members {
				in.Members[i].Elements, in.Members[i].Above = nil, nil
			}
		}
	}
	st.Incidents = kept
	if len(st.Incidents) <= p.MaxIncidents {
		return
	}
	Sort(st.Incidents) // open first, then newest
	open := slices.IndexFunc(st.Incidents, func(in *Incident) bool { return !in.Open() })
	if open < 0 {
		return // all open
	}
	st.Incidents = st.Incidents[:max(p.MaxIncidents, open)]
}

// Shed drops the oldest closed incidents (a quarter at a time, at least
// one) so the stored document fits its store; false when none is left.
func Shed(st *State) bool {
	Sort(st.Incidents)
	first := slices.IndexFunc(st.Incidents, func(in *Incident) bool { return !in.Open() })
	if first < 0 {
		return false
	}
	closed := len(st.Incidents) - first
	st.Incidents = st.Incidents[:len(st.Incidents)-max(1, closed/4)]
	return true
}

// Sort orders incidents open first, then worst, then newest start.
func Sort(l []*Incident) {
	sort.SliceStable(l, func(i, j int) bool {
		a, b := l[i], l[j]
		if a.Open() != b.Open() {
			return a.Open()
		}
		if a.Open() && sevRank[a.Severity] != sevRank[b.Severity] {
			return sevRank[a.Severity] > sevRank[b.Severity]
		}
		if !a.Start.Equal(b.Start) {
			return a.Start.After(b.Start)
		}
		return a.ID < b.ID
	})
}

// newID is a stable, readable id: INC-<start UTC>-<hash of the first signal>.
func newID(st *State, s Signal) string {
	h := fnv.New32a()
	h.Write([]byte(s.Key))
	base := fmt.Sprintf("INC-%s-%04x", s.Start.UTC().Format("20060102-1504"), h.Sum32()&0xffff)
	id := base
	for n := 2; st.Find(id) != nil; n++ {
		id = fmt.Sprintf("%s-%d", base, n)
	}
	return id
}

// intersect returns the elements of a (sorted) also in b (sorted).
func intersect(a, b []string) []string {
	var out []string
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == b[j]:
			out = append(out, a[i])
			i++
			j++
		case a[i] < b[j]:
			i++
		default:
			j++
		}
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func absDur(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
