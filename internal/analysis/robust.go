// Package analysis holds SANset's estate-wide statistics, with no I/O: peer
// outliers (robust median and MAD), "what do the slow VMs share" (BubbleUp
// lift over path attributes) and contention attribution (self-inflicted or
// a neighbour, by correlation and change point). The API feeds it numbers it
// already read; an investigation agent can call the same functions.
//
// Every verdict and number comes from here, never from a model.
package analysis

import (
	"math"
	"slices"
	"sort"
)

// Median of xs (NaN when empty). xs is not changed.
func Median(xs []float64) float64 {
	if len(xs) == 0 {
		return math.NaN()
	}
	s := slices.Clone(xs)
	slices.Sort(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// MAD is the median absolute deviation from the median, unscaled.
func MAD(xs []float64) float64 {
	if len(xs) == 0 {
		return math.NaN()
	}
	m := Median(xs)
	d := make([]float64, len(xs))
	for i, x := range xs {
		d[i] = math.Abs(x - m)
	}
	return Median(d)
}

// madScale makes MAD comparable to a standard deviation for normal data.
const madScale = 1.4826

// RobustZ is how many robust standard deviations x is from the median of
// peers: (x - median) / (1.4826 * MAD). When MAD is 0 (most peers equal) the
// mean absolute deviation stands in, and then minScale, so one odd member
// among identical peers gets a large but finite score.
func RobustZ(x float64, peers []float64, minScale float64) (z, median, scale float64) {
	median = Median(peers)
	scale = madScale * MAD(peers)
	if scale == 0 {
		sum := 0.0
		for _, p := range peers {
			sum += math.Abs(p - median)
		}
		scale = 1.2533 * sum / float64(len(peers))
	}
	scale = math.Max(scale, minScale)
	if scale <= 0 || math.IsNaN(scale) {
		return math.Inf(1), median, scale
	}
	return (x - median) / scale, median, scale
}

// Member is one object of a peer group and its value (latency, busy %, errors).
type Member struct {
	Name  string
	Value float64
	// N is how many samples made the value (VMs behind a host's number); 0: one.
	N int `json:",omitempty"`
}

// Group is a set of objects that should behave alike: the hosts that see one
// storage group, the front-end ports of one array, the SDSs of one pool, the
// HBAs of one host.
type Group struct {
	Kind    string // host-on-sg, fe-port, sds, hba-crc, hba-util, ...
	Key     string // what they share (array/SG, array, system/pool, vc/host)
	Members []Member
}

// Rule says when a member stands out from its peers. Only the high side is
// checked: one host slower, one port busier, one HBA with errors.
type Rule struct {
	// MinPeers: fewer peers than this (the member left out) use the small-group
	// rule (SmallRatio) or are skipped when SmallRatio is 0.
	MinPeers int
	Z        float64 // robust z-score at or above (default 3.5)
	Ratio    float64 // and value at least Ratio x the peers' median
	Floor    float64 // and value at least Floor (an absolute level that matters)
	// MinScale is the smallest spread used for z (units of the value), so a
	// group of identical peers does not make every wobble an outlier.
	MinScale float64
	// SmallRatio: in a small group (2 or 3 HBAs of a host), the member is an
	// outlier when it is at least SmallRatio x the largest of its peers and
	// at least Floor while every peer is under Floor.
	SmallRatio float64
}

// Outlier is a member that stands out from its peers.
type Outlier struct {
	Kind, Group, Member string
	Value               float64
	PeerMedian          float64
	Peers               int     // peers it was compared with (itself left out)
	Ratio               float64 // Value / PeerMedian (+Inf shown as 0 when the median is 0)
	Z                   float64 // robust z (0 in the small-group rule)
	Small               bool    `json:",omitempty"` // judged by the small-group rule
	N                   int     `json:",omitempty"`
}

func (r Rule) withDefaults() Rule {
	if r.Z == 0 {
		r.Z = 3.5
	}
	if r.MinPeers == 0 {
		r.MinPeers = 3
	}
	return r
}

// Outliers finds the members of g that stand out. Each member is compared
// with its peers with itself left out, so a group of four with one bad
// member still finds it. Sorted by ratio, then z, highest first.
func Outliers(g Group, r Rule) []Outlier {
	r = r.withDefaults()
	var out []Outlier
	if len(g.Members) < 2 {
		return nil
	}
	peers := make([]float64, 0, len(g.Members)-1)
	for i, m := range g.Members {
		if math.IsNaN(m.Value) || m.Value < r.Floor {
			continue
		}
		peers = peers[:0]
		for j, p := range g.Members {
			if j != i && !math.IsNaN(p.Value) {
				peers = append(peers, p.Value)
			}
		}
		if len(peers) == 0 {
			continue
		}
		o := Outlier{Kind: g.Kind, Group: g.Key, Member: m.Name, Value: m.Value, Peers: len(peers), N: m.N}
		if len(peers) < r.MinPeers {
			if r.SmallRatio <= 0 {
				continue
			}
			top := slices.Max(peers)
			if top >= r.Floor || m.Value < r.SmallRatio*top {
				continue
			}
			o.PeerMedian, o.Small = Median(peers), true
			o.Ratio = ratio(m.Value, top)
			out = append(out, o)
			continue
		}
		z, med, _ := RobustZ(m.Value, peers, r.MinScale)
		if z < r.Z || r.Ratio > 0 && m.Value < r.Ratio*med {
			continue
		}
		o.PeerMedian, o.Z, o.Ratio = med, z, ratio(m.Value, med)
		out = append(out, o)
	}
	sortOutliers(out)
	return out
}

// FindOutliers runs Outliers over every group with one rule.
func FindOutliers(groups []Group, r Rule) []Outlier {
	var out []Outlier
	for _, g := range groups {
		out = append(out, Outliers(g, r)...)
	}
	sortOutliers(out)
	return out
}

func ratio(x, base float64) float64 {
	if base <= 0 {
		return 0 // "no normal to compare": shown as a plain value
	}
	return x / base
}

func sortOutliers(out []Outlier) {
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		ra, rb := a.Ratio, b.Ratio
		if ra == 0 {
			ra = math.Inf(1)
		}
		if rb == 0 {
			rb = math.Inf(1)
		}
		if ra != rb {
			return ra > rb
		}
		if a.Z != b.Z {
			return a.Z > b.Z
		}
		return a.Kind+a.Group+a.Member < b.Kind+b.Group+b.Member
	})
}
