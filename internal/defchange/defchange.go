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
var Components = map[string]string{PlatPowerMax: "PowerMaxOS", PlatONTAP: "ONTAP", PlatPowerFlex: "PowerFlex", PlatMDS: "NX-OS"}

// Known is one row of the known-changes table: an upgrade that crosses Version
// (from below it to it or above) changes how Metric is computed.
type Known struct {
	Vendor  string `json:"vendor" yaml:"vendor"`   // platform: ontap | powermax | powerflex | mds
	Version string `json:"version" yaml:"version"` // first version with the new definition, e.g. 9.18.1
	Family  string `json:"family" yaml:"family"`   // latency | capacity | workload
	Metric  string `json:"metric" yaml:"metric"`   // what changed, in words
	Note    string `json:"note" yaml:"note"`
	Link    string `json:"link,omitempty" yaml:"link,omitempty"` // the vendor's release note (text only: SANset fetches nothing)
}

// Builtin is the known-changes table shipped in code. Rows from config
// (api.defchange.known) are added to it.
var Builtin = []Known{
	{Vendor: PlatONTAP, Version: "9.18.1", Family: FamCapacity,
		Metric: "logical referenced / unreferenced capacity (volume show-space)",
		Note:   "ONTAP 9.18.1 changed how volume show-space computes logical referenced and unreferenced capacity: used-space numbers can step at the upgrade.",
		Link:   "https://docs.netapp.com/us-en/ontap/release-notes/whats-new-9181.html"},
}

// Upgrade is one version change of one system: an array, cluster, PowerFlex system or switch.
type Upgrade struct {
	Platform, System string
	From, To         string
	At               time.Time // first sample on the new version (source time, version series step)
}

// Component is the upgrade's component name ("ONTAP").
func (u Upgrade) Component() string { return Components[u.Platform] }

// Driver is one workload number around the change.
type Driver struct {
	Name          string
	Before, After float64
	Steady        bool // within the tolerance, no step of its own
}

// Marker is one definition change on one system and family of numbers.
type Marker struct {
	ID        string // platform|system|family|from|to
	Platform  string
	Component string
	System    string
	Family    string
	Metric    string // the number that stepped, in words
	Unit      string
	From, To  string
	At        time.Time
	Status    string  // marked | expected | real | waiting
	Before    float64 `json:",omitempty"` // median of the window before
	After     float64 `json:",omitempty"` // and after
	ChangePct float64 `json:",omitempty"` // (After-Before)/Before x 100
	Drivers   []Driver
	Known     *Known `json:",omitempty"`
	Why       string // one line: why it is (or is not) marked
	Text      string // "Definition changed with upgrade ONTAP 9.15.1 -> 9.18.1, not real"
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

var reVer = regexp.MustCompile(`\d+(?:\.\d+)+(?:(?:P|RC|D|X)\d+)?`)

// CleanVersion keeps the version number of a version text
// ("NetApp Release 9.14.1P3: Mon Sep ..." -> "9.14.1P3").
func CleanVersion(s string) string {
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

// Upgrades turns version series into version changes per system. Several
// members (ONTAP nodes) make one system: its version is the lowest of its
// members' (an ONTAP cluster runs the new release once every node has it).
// At each time a member's version is the newest one that appeared, so the
// overlap of two series while a lookback window holds both does not flap.
func Upgrades(platform string, ss []VersionSeries) []Upgrade {
	type memb struct {
		first map[string]float64 // version -> first time
		times map[float64]map[string]bool
	}
	sys := map[string]map[string]*memb{}
	all := map[string]map[float64]bool{}
	for _, s := range ss {
		v := CleanVersion(s.Version)
		if s.System == "" || v == "" {
			continue
		}
		if sys[s.System] == nil {
			sys[s.System], all[s.System] = map[string]*memb{}, map[float64]bool{}
		}
		m := sys[s.System][s.Member]
		if m == nil {
			m = &memb{first: map[string]float64{}, times: map[float64]map[string]bool{}}
			sys[s.System][s.Member] = m
		}
		for _, t := range s.Times {
			if f, ok := m.first[v]; !ok || t < f {
				m.first[v] = t
			}
			if m.times[t] == nil {
				m.times[t] = map[string]bool{}
			}
			m.times[t][v] = true
			all[s.System][t] = true
		}
	}
	var out []Upgrade
	names := make([]string, 0, len(sys))
	for n := range sys {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		ts := make([]float64, 0, len(all[name]))
		for t := range all[name] {
			ts = append(ts, t)
		}
		sort.Float64s(ts)
		cur := map[string]string{} // member -> version now (carried over gaps)
		prev := ""
		for _, t := range ts {
			for mn, m := range sys[name] {
				best, bt := "", -1.0
				for v := range m.times[t] {
					if f := m.first[v]; f > bt || f == bt && Compare(v, best) > 0 {
						best, bt = v, f
					}
				}
				if best != "" {
					cur[mn] = best
				}
			}
			low := ""
			for _, v := range cur {
				if low == "" || Compare(v, low) < 0 {
					low = v
				}
			}
			if prev != "" && low != prev {
				out = append(out, Upgrade{Platform: platform, System: name, From: prev, To: low, At: time.Unix(int64(t), 0).UTC()})
			}
			prev = low
		}
	}
	return out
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
// the window after it, leaving out Gap each side. It is a step when all hold:
//   - the medians differ by at least MinRel of the level before and NoiseK
//     robust sigmas (1.4826 x the median absolute deviation, both sides pooled);
//   - at least 80% of the samples before sit on the before side of the midpoint
//     between the medians, and 80% of the samples after on the after side: a
//     spike, a ramp or a step an hour earlier fails this.
func DetectStep(pts [][2]float64, at time.Time, c StepCfg) Step {
	t0 := float64(at.Unix())
	w, g := c.Window.Seconds(), c.Gap.Seconds()
	var bef, aft []float64
	for _, p := range pts {
		if math.IsNaN(p[1]) || math.IsInf(p[1], 0) {
			continue
		}
		switch d := p[0] - t0; {
		case d >= -w-g && d < -g:
			bef = append(bef, p[1])
		case d > g && d <= w+g:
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
	dc := c
	dc.MinRel = c.DriverTol
	s := DetectStep(pts, at, dc)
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

// KnownFor is the first known-changes row this upgrade crosses for a family.
func KnownFor(rows []Known, u Upgrade, family string) *Known {
	for i := range rows {
		k := rows[i]
		if strings.EqualFold(k.Vendor, u.Platform) && k.Family == family && Crosses(u.From, u.To, k.Version) {
			return &rows[i]
		}
	}
	return nil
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
// ok is false when a marker has no measured step (expected): the old number
// cannot be translated and should be left out.
func (s *Set) Factor(platform, system, family string, from, to time.Time) (f float64, ok bool) {
	f, ok = 1, true
	for _, m := range s.In(platform, system, family, from, to) {
		if m.Status != Marked || m.Before <= 0 || m.After <= 0 {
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
