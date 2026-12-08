package events

import (
	"cmp"
	"slices"
)

// Pattern is a log template that is new in the last day, or far above its
// usual rate. Every number here comes from counting; Label and Why are
// filled by the model when one is set up (optional).
type Pattern struct {
	Src      string
	Template string
	Kind     string  // new | spike
	Hits     int     // in the recent window
	PerDay   float64 // its usual hits per day before (0 for new)
	Ratio    float64 `json:",omitempty"` // Hits / PerDay for a spike
	Samples  []string
	Label    string `json:",omitempty"`
	Why      string `json:",omitempty"`
}

// Spike limits: at least SpikeMin lines in the window and SpikeRatio times
// the usual daily rate.
const (
	SpikeMin    = 20
	SpikeRatio  = 5.0
	MaxPatterns = 20
)

func msgOf(l Line) (msg, raw string) {
	raw = l.Sample
	if raw == "" {
		raw = l.Msg
	}
	return l.Msg, raw
}

// NewPatterns mines templates per source type from before (the days before)
// and lists the templates of recent that are new or spiking, at most max:
// new ones first (most lines first), then spikes (highest ratio first).
// beforeDays is how many days before covers.
func NewPatterns(recent, before []Line, beforeDays float64, maxN int) []Pattern {
	if maxN <= 0 {
		maxN = MaxPatterns
	}
	base := map[string]*Drain{}
	tree := func(m map[string]*Drain, src string) *Drain {
		if m[src] == nil {
			m[src] = NewDrain()
		}
		return m[src]
	}
	for _, l := range before {
		msg, raw := msgOf(l)
		tree(base, Classify(l)).Add(msg, l.Hits, raw)
	}
	fresh := map[string]*Drain{}
	type seen struct {
		src  string
		hits int
		raw  []string
	}
	known := map[*Cluster]*seen{}
	for _, l := range recent {
		src := Classify(l)
		msg, raw := msgOf(l)
		if b := base[src]; b != nil {
			if c := b.Match(msg); c != nil {
				k := known[c]
				if k == nil {
					k = &seen{src: src}
					known[c] = k
				}
				k.hits += max(l.Hits, 1)
				if len(k.raw) < 3 {
					k.raw = append(k.raw, raw)
				}
				continue
			}
		}
		tree(fresh, src).Add(msg, l.Hits, raw)
	}
	var news, spikes []Pattern
	for src, d := range fresh {
		for _, c := range d.Clusters {
			news = append(news, Pattern{Src: src, Template: c.Template(), Kind: "new", Hits: c.Hits, Samples: c.Samples})
		}
	}
	days := max(beforeDays, 1)
	for c, k := range known {
		per := float64(c.Hits) / days
		if k.hits >= SpikeMin && float64(k.hits) >= SpikeRatio*per {
			spikes = append(spikes, Pattern{Src: k.src, Template: c.Template(), Kind: "spike", Hits: k.hits, PerDay: per, Ratio: float64(k.hits) / max(per, 1e-9), Samples: k.raw})
		}
	}
	slices.SortFunc(news, func(a, b Pattern) int {
		return cmp.Or(cmp.Compare(b.Hits, a.Hits), cmp.Compare(a.Template, b.Template))
	})
	slices.SortFunc(spikes, func(a, b Pattern) int {
		return cmp.Or(cmp.Compare(b.Ratio, a.Ratio), cmp.Compare(b.Hits, a.Hits), cmp.Compare(a.Template, b.Template))
	})
	// Spikes keep a quarter of the list when there are many new templates.
	keep := min(len(spikes), max(maxN/4, maxN-len(news)))
	if len(news) > maxN-keep {
		news = news[:maxN-keep]
	}
	return append(news, spikes[:keep]...)
}
