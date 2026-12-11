// Package defchange finds "definition changed" steps (docs/definition-changes.md):
// a source upgrade that changes how a number is computed, so a chart steps
// at the upgrade while the workload did not change. SANset marks the step as
// not real, and the baselines (anomaly, insights, decay, surge, runway,
// alert drafts) re-baseline from the change instead of raising an alarm.
//
// Pure logic, no I/O: the version history comes from the version series every
// poll writes (sanset_source_info, sanset_powermax_array_info, Harvest
// node_labels), the numbers around the change from VictoriaMetrics; the api
// package reads both and calls this package.
package defchange

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Platforms (the same names as the Capacity page's pools).
const (
	PlatPowerMax  = "powermax"
	PlatONTAP     = "ontap"
	PlatPowerFlex = "powerflex"
	PlatMDS       = "mds"
	// Per host, from the topology's version history (kuparashit esx export build).
	PlatESXi = "esxi"
	// Sources whose own upgrade can redefine the numbers they hand over, while
	// the arrays, clusters and hosts behind them did not change.
	PlatUnisphere = "unisphere"
	PlatVCenter   = "vcenter"
	PlatAria      = "aria"
	PlatHarvest   = "harvest"
)

// Families: what kind of number stepped. A baseline asks only for its own family.
const (
	FamLatency  = "latency"
	FamCapacity = "capacity"
	FamWorkload = "workload" // IOPS, MB/s, busy: only from a known-changes row (a measured step needs a steady workload)
)

// Statuses of a marker.
const (
	// Marked: the number stepped at the upgrade and IOPS and MB/s did not: not real.
	Marked = "marked"
	// Expected: a known-changes row says this upgrade changes the number; no
	// step measured (yet, or too small to see). Baselines still restart from it.
	Expected = "expected"
	// Real: the number stepped, but so did the workload: a real change, not marked.
	Real = "real"
	// Waiting: the upgrade is less than the window old: not judged yet.
	Waiting = "waiting"
)

// Component names, as the version history and the Rollouts page call them.
var Components = map[string]string{PlatPowerMax: "PowerMaxOS", PlatONTAP: "ONTAP", PlatPowerFlex: "PowerFlex", PlatMDS: "NX-OS",
	PlatESXi: "ESXi", PlatUnisphere: "Unisphere", PlatVCenter: "vCenter", PlatAria: "Aria Operations", PlatHarvest: "Harvest"}

// Known is one row of the known-changes table: an upgrade that crosses Version
// (from below it to it or above) changes how Metric is computed.
type Known struct {
	Vendor  string `json:"vendor" yaml:"vendor"`   // platform: ontap | powermax | powerflex | mds | esxi | unisphere | vcenter | aria | harvest
	Version string `json:"version" yaml:"version"` // first version with the new definition, e.g. 9.18.1
	// Scope: object (each ONTAP node, each ESXi host at its own upgrade) or
	// system (the ONTAP cluster when its last node is done, the array, the
	// switch, the source). "" = the vendor's default (DefaultScope).
	Scope  string `json:"scope,omitempty" yaml:"scope,omitempty"`
	Family string `json:"family" yaml:"family"` // latency | capacity | workload
	Metric string `json:"metric" yaml:"metric"` // what changed, in words
	Note   string `json:"note" yaml:"note"`
	Link   string `json:"link,omitempty" yaml:"link,omitempty"` // the vendor's release note (text only: SANset fetches nothing)
}

// Builtin is the known-changes table shipped in code. Rows from config
// (api.defchange.known) are added to it.
var Builtin = []Known{
	// Cluster-wide (scope system): marked when the cluster's last node runs 9.18.1.
	{Vendor: PlatONTAP, Version: "9.18.1", Scope: ScopeSystem, Family: FamCapacity,
		Metric: "logical referenced / unreferenced capacity (volume show-space)",
		Note:   "ONTAP 9.18.1 changed how volume show-space computes logical referenced and unreferenced capacity: used-space numbers can step at the upgrade.",
		Link:   "https://docs.netapp.com/us-en/ontap/release-notes/whats-new-9181.html"},
}

// Upgrade is one version change of one object: an ONTAP node or an ESXi host
// (scope object), or a whole system: an array, a switch, a PowerFlex system,
// a source, or an ONTAP cluster once its last node is done (scope system).
type Upgrade struct {
	Platform, System string
	Object           string `json:",omitempty"` // the node or host (scope object); "" for a system
	Group            string `json:",omitempty"` // the ESXi cluster (display)
	Scope            string // object | system
	From, To         string
	// At: the object's own first sample on the new version (source time,
	// 10-minute version steps; ESXi: the topology build that saw it). For an
	// ONTAP node that is its giveback; for the cluster, the last node's.
	At time.Time
	// Start: its last sample on the old version. Between Start and At the
	// object was taken over, reloading or in maintenance mode.
	Start time.Time
	// MixedFrom..MixedTo: the system's mixed-version window, from the first
	// member off the old version to the last one on the new (zero MixedTo:
	// still mixed now). A single system: Start..At.
	MixedFrom time.Time
	MixedTo   time.Time `json:",omitzero"`
	Members   []string  `json:",omitempty"` // ONTAP cluster: its nodes in upgrade order
	// Covers: other systems whose numbers this upgrade changes, as
	// "platform|system" (a Unisphere server: its arrays).
	Covers []string `json:",omitempty"`
}

// Component is the upgrade's component name ("ONTAP").
func (u Upgrade) Component() string { return Components[u.Platform] }

// Driver is one workload number around the change.
type Driver struct {
	Name          string
	Before, After float64
	Steady        bool // within the tolerance, no step of its own
}

// Marker is one definition change on one object or system and family of numbers.
type Marker struct {
	ID        string // platform|system|family|from|to (system/object for an object)
	Platform  string
	Component string
	System    string
	Object    string `json:",omitempty"` // the ONTAP node or ESXi host (scope object)
	Group     string `json:",omitempty"`
	Scope     string // object | system
	// Start: the object's last sample on the old version; MixedFrom..MixedTo:
	// the system's mixed-version window (zero MixedTo: still mixed).
	Start     time.Time
	MixedFrom time.Time
	MixedTo   time.Time `json:",omitzero"`
	// QuietFrom..QuietTo: left out of the step test (takeover and giveback of
	// the node and its neighbours, reload, maintenance mode).
	QuietFrom, QuietTo time.Time `json:",omitzero"`
	// CountersReset: the counters restarted at the upgrade (an MDS reload); the drop is left out.
	CountersReset bool     `json:",omitempty"`
	Covers        []string `json:",omitempty"`
	Family        string
	Metric        string // the number that stepped, in words
	Unit          string
	From, To      string
	At            time.Time
	Status        string  // marked | expected | real | waiting
	Before        float64 `json:",omitempty"` // median of the window before
	After         float64 `json:",omitempty"` // and after
	ChangePct     float64 `json:",omitempty"` // (After-Before)/Before x 100
	Drivers       []Driver
	Known         *Known `json:",omitempty"`
	Why           string // one line: why it is (or is not) marked
	Text          string // "Definition changed with upgrade ONTAP 9.15.1 -> 9.18.1, not real"
	// Dismissed: an admin said the step was real; baselines no longer ignore it.
	Dismissed   bool   `json:",omitempty"`
	DismissedBy string `json:",omitempty"`
	DismissedAt string `json:",omitempty"`
	Note        string `json:",omitempty"`
}

// Active: baselines ignore the step (marked or expected, not dismissed).
func (m *Marker) Active() bool {
	return !m.Dismissed && (m.Status == Marked || m.Status == Expected)
}

// MarkerID names a marker; dismissals are kept by it.
func MarkerID(platform, system, family, from, to string) string {
	return strings.Join([]string{platform, system, family, from, to}, "|")
}

// ---- versions ----

var (
	reVer   = regexp.MustCompile(`\d+(?:\.\d+)+(?:(?:P|RC|D|X)\d+)?`)
	reBuild = regexp.MustCompile(`(\d+(?:\.\d+)+)\s*(?:build|Build|-)\s*(\d{4,})`)
)

// CleanVersion keeps the version number of a version text
// ("NetApp Release 9.14.1P3: Mon Sep ..." -> "9.14.1P3", vCenter
// "8.0.3 build 24022515" -> "8.0.3-24022515": a patch is a new build).
func CleanVersion(s string) string {
	if m := reBuild.FindStringSubmatch(s); m != nil {
		return m[1] + "-" + m[2]
	}
	if m := reVer.FindString(s); m != "" {
		return m
	}
	return strings.TrimSpace(s)
}

// Compare orders two version strings by their numbers ("9.15.1P2" < "9.18.1").
func Compare(a, b string) int {
	na, nb := nums(a), nums(b)
	for i := 0; i < len(na) && i < len(nb); i++ {
		if na[i] != nb[i] {
			if na[i] < nb[i] {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(na) < len(nb):
		return -1
	case len(na) > len(nb):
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

// Crosses: an upgrade from -> to reaches version v for the first time.
func Crosses(from, to, v string) bool {
	return Compare(from, v) < 0 && Compare(to, v) >= 0
}

// VersionSeries is one version series: the system, an optional member (an
// ONTAP node), the version and the times it was present.
type VersionSeries struct {
	System, Member, Version string
	Times                   []float64 // unix seconds with the version present
}

// ---- steps ----

// StepCfg tunes the step test.
type StepCfg struct {
	Window    time.Duration // each side of the change (2 h)
	Gap       time.Duration // left out right around the change: reboots, takeovers (15 min)
	MinRel    float64       // a step is at least this share of the level before (0.15)
	NoiseK    float64       // and this many noise widths (robust sigma) (4)
	DriverTol float64       // the workload is steady when it moved less than this share (0.25)
	MinPoints int           // samples each side (6)
}

// DefaultStep is the step test's defaults.
func DefaultStep() StepCfg {
	return StepCfg{Window: 2 * time.Hour, Gap: 15 * time.Minute, MinRel: 0.15, NoiseK: 4, DriverTol: 0.25, MinPoints: 6}
}

// Step is the step test's answer for one series.
type Step struct {
	Before, After float64 // medians
	Noise         float64 // robust sigma of each side around its own median
	Step          bool    // a level change at the moment
	Enough        bool    // enough samples each side
}

// RelChange is (After-Before)/|Before| (0 when Before is 0).
func (s Step) RelChange() float64 {
	if s.Before == 0 {
		return 0
	}
	return (s.After - s.Before) / math.Abs(s.Before)
}

// DetectStep compares the median of the window before at with the median of
// the window after it, leaving out Gap each side (StepAround).
func DetectStep(pts [][2]float64, at time.Time, c StepCfg) Step {
	return StepAround(pts, at.Add(-c.Gap), at.Add(c.Gap), c)
}

// StepAround compares the median of the Window before beforeEnd with the
// median of the Window after afterStart; what lies between is left out (a
// takeover and giveback, a reload, maintenance mode). It is a step when all hold:
//   - the medians differ by at least MinRel of the level before and NoiseK
//     robust sigmas (1.4826 x the median absolute deviation, both sides pooled);
//   - at least 80% of the samples before sit on the before side of the midpoint
//     between the medians, and 80% of the samples after on the after side: a
//     spike, a ramp or a step an hour earlier fails this.
func StepAround(pts [][2]float64, beforeEnd, afterStart time.Time, c StepCfg) Step {
	b0, a0 := float64(beforeEnd.Unix()), float64(afterStart.Unix())
	w := c.Window.Seconds()
	var bef, aft []float64
	for _, p := range pts {
		if math.IsNaN(p[1]) || math.IsInf(p[1], 0) {
			continue
		}
		switch {
		case p[0] >= b0-w && p[0] < b0:
			bef = append(bef, p[1])
		case p[0] > a0 && p[0] <= a0+w:
			aft = append(aft, p[1])
		}
	}
	var s Step
	if len(bef) < max(c.MinPoints, 2) || len(aft) < max(c.MinPoints, 2) {
		return s
	}
	s.Enough = true
	s.Before, s.After = median(bef), median(aft)
	var dev []float64
	for _, v := range bef {
		dev = append(dev, math.Abs(v-s.Before))
	}
	for _, v := range aft {
		dev = append(dev, math.Abs(v-s.After))
	}
	s.Noise = 1.4826 * median(dev)
	diff := math.Abs(s.After - s.Before)
	if diff == 0 || diff < c.NoiseK*s.Noise || diff < c.MinRel*math.Abs(s.Before) {
		return s
	}
	mid := (s.Before + s.After) / 2
	up := s.After > s.Before
	side := func(vs []float64, after bool) float64 {
		n := 0
		for _, v := range vs {
			if (v > mid) == (up == after) {
				n++
			}
		}
		return float64(n) / float64(len(vs))
	}
	s.Step = side(bef, false) >= 0.8 && side(aft, true) >= 0.8
	return s
}

// Steady: a workload number did not move at the change (within DriverTol and
// no step of its own at the stricter tolerance).
func Steady(pts [][2]float64, at time.Time, c StepCfg) (Step, bool) {
	return SteadyAround(pts, at.Add(-c.Gap), at.Add(c.Gap), c)
}

// SteadyAround is Steady with the left-out span of StepAround.
func SteadyAround(pts [][2]float64, beforeEnd, afterStart time.Time, c StepCfg) (Step, bool) {
	dc := c
	dc.MinRel = c.DriverTol
	s := StepAround(pts, beforeEnd, afterStart, dc)
	if !s.Enough {
		return s, false
	}
	rel := math.Abs(s.RelChange())
	if s.Before == 0 {
		rel = math.Abs(s.After)
		if rel > 0 {
			rel = 1
		}
	}
	return s, !s.Step && rel < c.DriverTol
}

func median(v []float64) float64 {
	if len(v) == 0 {
		return math.NaN()
	}
	c := append([]float64(nil), v...)
	sort.Float64s(c)
	n := len(c)
	if n%2 == 1 {
		return c[n/2]
	}
	return (c[n/2-1] + c[n/2]) / 2
}

// Judge decides a marker from the step of its number and the workload
// drivers. hasStep: the family's number was read; known: a known-changes row
// for this upgrade and family (nil: none).
func Judge(m *Marker, num Step, drivers []Driver, known *Known) {
	m.Known, m.Drivers = known, drivers
	if num.Enough {
		m.Before, m.After = round(num.Before), round(num.After)
		m.ChangePct = math.Round(num.RelChange()*1000) / 10
	}
	steady := len(drivers) > 0
	var moved, names []string
	for _, d := range drivers {
		names = append(names, d.Name)
		if !d.Steady {
			steady = false
			moved = append(moved, d.Name)
		}
	}
	up := fmt.Sprintf("%s %s → %s", m.Component, m.From, m.To)
	if m.Object != "" {
		up += " on " + m.Object
	}
	switch {
	case num.Step && steady:
		m.Status = Marked
		m.Why = fmt.Sprintf("%s stepped %+.0f%% at the upgrade while %s stayed steady", m.Metric, m.ChangePct, strings.Join(names, " and "))
	case num.Step && len(drivers) == 0 && known != nil:
		m.Status = Marked
		m.Why = fmt.Sprintf("%s stepped %+.0f%% at the upgrade; a known change (no workload numbers to compare)", m.Metric, m.ChangePct)
	case num.Step:
		m.Status = Real
		if len(drivers) == 0 {
			m.Why = fmt.Sprintf("%s stepped %+.0f%% at the upgrade, but no workload numbers say the load stayed the same: not marked", m.Metric, m.ChangePct)
		} else {
			m.Why = fmt.Sprintf("%s stepped %+.0f%% at the upgrade, and so did %s: a real change, not marked", m.Metric, m.ChangePct, strings.Join(moved, " and "))
		}
	case known != nil:
		m.Status = Expected
		m.Why = "known change for this upgrade (" + known.Metric + "); no step measured"
		if !num.Enough {
			m.Why += " (too few samples around the upgrade)"
		}
	default:
		m.Status = ""
	}
	if m.Status == Marked || m.Status == Expected {
		m.Text = "Definition changed with upgrade " + up + ", not real"
	}
}

func round(v float64) float64 {
	if a := math.Abs(v); a >= 100 {
		return math.Round(v)
	} else if a >= 1 {
		return math.Round(v*100) / 100
	}
	return math.Round(v*10000) / 10000
}

// KnownFor is the first known-changes row this upgrade crosses for a family
// at the upgrade's scope (a cluster-wide ONTAP row: the cluster upgrade, not each node's).
func KnownFor(rows []Known, u Upgrade, family string) *Known {
	for i := range rows {
		k := rows[i]
		if KnownMatches(k, u) && k.Family == family {
			return &rows[i]
		}
	}
	return nil
}

// KnownMatches: the row is about this upgrade (vendor, versions crossed, scope).
func KnownMatches(k Known, u Upgrade) bool {
	return strings.EqualFold(k.Vendor, u.Platform) && Crosses(u.From, u.To, k.Version) && RowScope(k) == u.Scope
}

// RowScope is a row's scope with the vendor's default.
func RowScope(k Known) string {
	switch strings.ToLower(k.Scope) {
	case ScopeObject, "node", "host":
		return ScopeObject
	case ScopeSystem, "cluster", "array", "switch":
		return ScopeSystem
	}
	return DefaultScope(strings.ToLower(k.Vendor))
}

// DefaultScope: ESXi rows are per host; every other vendor's per system (an
// ONTAP row: the cluster once its last node runs the release, the effective
// cluster version).
func DefaultScope(platform string) string {
	if platform == PlatESXi {
		return ScopeObject
	}
	return ScopeSystem
}

// ---- the set the baselines ask ----

// Set is every marker, indexed for the baselines.
type Set struct {
	Markers []Marker
	idx     map[string][]int // platform|system -> markers; "*|system" for any platform
}

// NewSet indexes markers.
func NewSet(ms []Marker) *Set {
	s := &Set{Markers: ms, idx: map[string][]int{}}
	for i, m := range ms {
		s.idx[m.Platform+"|"+m.System] = append(s.idx[m.Platform+"|"+m.System], i)
		s.idx["*|"+m.System] = append(s.idx["*|"+m.System], i)
		for _, c := range m.Covers { // a Unisphere server's marker counts for each of its arrays
			if p, sys, ok := strings.Cut(c, "|"); ok {
				s.idx[c] = append(s.idx[c], i)
				if p != "*" {
					s.idx["*|"+sys] = append(s.idx["*|"+sys], i)
				}
			}
		}
	}
	return s
}

// In lists the active markers of a system and family with the change in
// (from, to]. platform "" matches any platform.
func (s *Set) In(platform, system, family string, from, to time.Time) []*Marker {
	if s == nil {
		return nil
	}
	if platform == "" {
		platform = "*"
	}
	var out []*Marker
	for _, i := range s.idx[platform+"|"+system] {
		m := &s.Markers[i]
		if m.Active() && m.Family == family && m.At.After(from) && !m.At.After(to) {
			out = append(out, m)
		}
	}
	return out
}

// FirstOn is First for one member (object: an ONTAP node's series): a
// marker of another member is not about it (that node upgraded, this one
// did not: a failure of this one in the other's mixed window stays real).
// object "" (the series names no member): every marker, as First.
func (s *Set) FirstOn(platform, system, object, family string, from, to time.Time) *Marker {
	var best *Marker
	for _, m := range s.In(platform, system, family, from, to) {
		if object != "" && m.Scope == ScopeObject && m.Object != "" && m.Object != object {
			continue
		}
		if best == nil || m.At.Before(best.At) {
			best = m
		}
	}
	return best
}

// First is the earliest active marker in (from, to], or nil.
func (s *Set) First(platform, system, family string, from, to time.Time) *Marker {
	var best *Marker
	for _, m := range s.In(platform, system, family, from, to) {
		if best == nil || m.At.Before(best.At) {
			best = m
		}
	}
	return best
}

// Last is the latest active marker in (from, to], or nil.
func (s *Set) Last(platform, system, family string, from, to time.Time) *Marker {
	var best *Marker
	for _, m := range s.In(platform, system, family, from, to) {
		if best == nil || m.At.After(best.At) {
			best = m
		}
	}
	return best
}

// Factor is what a number from before the changes in (from, to] is
// multiplied by to read on today's definition: the product of After/Before.
// ok is false when a marker has no measured step (expected), or is about one
// node or host only (the system's number cannot be scaled by one member's
// step): the old number cannot be translated and should be left out.
func (s *Set) Factor(platform, system, family string, from, to time.Time) (f float64, ok bool) {
	f, ok = 1, true
	for _, m := range s.In(platform, system, family, from, to) {
		if m.Status != Marked || m.Before <= 0 || m.After <= 0 || m.Scope == ScopeObject {
			return 1, false
		}
		f *= m.After / m.Before
	}
	return f, ok
}

// Len counts the markers.
func (s *Set) Len() int {
	if s == nil {
		return 0
	}
	return len(s.Markers)
}

// MetricFamily says which platform, family and system label a metric name
// belongs to, for the alert-draft replay ("", "", "" when none).
func MetricFamily(name string) (platform, family, sysLabel string) {
	n := strings.ToLower(name)
	switch {
	case strings.HasPrefix(n, "sanset_powermax_"):
		platform, sysLabel = PlatPowerMax, "array"
	case strings.HasPrefix(n, "sanset_powerflex_"):
		platform, sysLabel = PlatPowerFlex, "system"
	case strings.HasPrefix(n, "sanset_mds_"):
		platform, sysLabel = PlatMDS, "instance"
	case strings.HasPrefix(n, "lun_"), strings.HasPrefix(n, "volume_"), strings.HasPrefix(n, "aggr_"), strings.HasPrefix(n, "namespace_"):
		platform, sysLabel = PlatONTAP, "cluster"
	default:
		return "", "", ""
	}
	switch {
	case strings.Contains(n, "latency"), strings.Contains(n, "response_time"):
		family = FamLatency
	case strings.Contains(n, "used"), strings.Contains(n, "capacity"), strings.Contains(n, "_size"), strings.Contains(n, "space"), strings.Contains(n, "logical"):
		family = FamCapacity
	case strings.Contains(n, "ops"), strings.Contains(n, "ios"), strings.Contains(n, "iops"), strings.Contains(n, "mbs"), strings.Contains(n, "_data"),
		strings.Contains(n, "bytes_per_second"), strings.Contains(n, "busy"), strings.Contains(n, "io_rate"):
		family = FamWorkload
	default:
		return "", "", ""
	}
	return platform, family, sysLabel
}
