package defchange

import (
	"fmt"
	"sort"
	"time"
)

// A takeover is not an upgrade (docs/definition-changes.md). An ONTAP node
// is taken over by its HA partner for an upgrade, and also when it fails
// (panic, hardware fault) or is halted by hand. Only a change of that
// node's own version across the takeover makes it part of an upgrade; a
// takeover alone never makes a marker, and its numbers stay real.

// NodeDown is when one ONTAP node was not up (taken over, waiting for
// giveback, down): the sample times at which it read so.
type NodeDown struct {
	System, Member string
	Partner        string // its HA partner ("" unknown)
	Times          []float64
}

// Takeover is one span of a node not up, with its version before and after.
type Takeover struct {
	Platform, System, Object string
	Partner                  string    `json:",omitempty"`
	From, To                 time.Time // first and last sample not up
	Active                   bool      `json:",omitempty"` // still not up at the last sample
	Version, VersionAfter    string    // the node's own version before and after
	// Upgrade: the node's version changed across it (part of that upgrade).
	// False: an unplanned takeover (a failure or a halt): a real event, its
	// numbers count everywhere.
	Upgrade bool
	Text    string
}

// Takeovers turns not-up samples into spans (a hole of more than two steps
// ends one) and says for each whether the node's own version changed across
// it. versions are the same series Rolling reads.
func Takeovers(versions []VersionSeries, downs []NodeDown, step time.Duration) []Takeover {
	type key struct{ sys, mem string }
	vers := map[key]map[string][]float64{}
	for _, s := range versions {
		v := CleanVersion(s.Version)
		if s.System == "" || v == "" || len(s.Times) == 0 {
			continue
		}
		k := key{s.System, s.Member}
		if vers[k] == nil {
			vers[k] = map[string][]float64{}
		}
		vers[k][v] = append(vers[k][v], s.Times...)
	}
	lines := map[key][]sample{}
	line := func(k key) []sample {
		if l, ok := lines[k]; ok {
			return l
		}
		l := timeline(vers[k])
		lines[k] = l
		return l
	}
	type acc struct {
		partner string
		ts      []float64
	}
	by := map[key]*acc{}
	var keys []key
	for _, d := range downs {
		if d.System == "" || d.Member == "" || len(d.Times) == 0 {
			continue
		}
		k := key{d.System, d.Member}
		a := by[k]
		if a == nil {
			a = &acc{}
			by[k] = a
			keys = append(keys, k)
		}
		if a.partner == "" {
			a.partner = d.Partner
		}
		a.ts = append(a.ts, d.Times...)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].sys != keys[j].sys {
			return keys[i].sys < keys[j].sys
		}
		return keys[i].mem < keys[j].mem
	})
	hole := 2 * step.Seconds()
	var out []Takeover
	for _, k := range keys {
		a := by[k]
		sort.Float64s(a.ts)
		tl := line(k)
		last := 0.0 // the node's last sample of any kind (version or state)
		if len(tl) > 0 {
			last = tl[len(tl)-1].t
		}
		if t := a.ts[len(a.ts)-1]; t > last {
			last = t
		}
		emit := func(f, t float64) {
			o := Takeover{Platform: PlatONTAP, System: k.sys, Object: k.mem, Partner: a.partner, From: unix(f), To: unix(t)}
			o.Active = t >= last
			o.Version = versionBefore(tl, f)
			if o.Active {
				o.VersionAfter = versionLast(tl)
			} else {
				o.VersionAfter = versionAfter(tl, t)
			}
			o.Upgrade = o.Version != "" && o.VersionAfter != "" && o.Version != o.VersionAfter
			o.Text = takeoverText(o)
			out = append(out, o)
		}
		start, prev := a.ts[0], a.ts[0]
		for _, t := range a.ts[1:] {
			if t == prev {
				continue
			}
			if t-prev > hole {
				emit(start, prev)
				start = t
			}
			prev = t
		}
		emit(start, prev)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].From.Before(out[j].From) })
	return out
}

// versionBefore: the node's version at its last sample before t (the first
// at or after t when there is none).
func versionBefore(tl []sample, t float64) string {
	v := ""
	for _, s := range tl {
		if s.t >= t {
			if v == "" {
				v = s.v
			}
			break
		}
		v = s.v
	}
	return v
}

// versionAfter: the node's version at its first sample after t (its last
// known when there is none).
func versionAfter(tl []sample, t float64) string {
	for _, s := range tl {
		if s.t > t {
			return s.v
		}
	}
	return versionLast(tl)
}

func versionLast(tl []sample) string {
	if len(tl) == 0 {
		return ""
	}
	return tl[len(tl)-1].v
}

func takeoverText(o Takeover) string {
	by := o.Partner
	if by == "" {
		by = "its HA partner"
	}
	s := fmt.Sprintf("node %s taken over by %s", o.Object, by)
	switch {
	case o.Upgrade:
		s += fmt.Sprintf(" for the upgrade %s -> %s", o.Version, o.VersionAfter)
	case o.Version != "":
		s += fmt.Sprintf(" (not an upgrade: version unchanged, %s)", o.Version)
	default:
		s += " (not an upgrade: version unchanged)"
	}
	if o.Active {
		s += ", still taken over"
	}
	return s
}

// Unplanned lists the takeovers that are not part of an upgrade.
func Unplanned(ts []Takeover) []Takeover {
	var out []Takeover
	for _, t := range ts {
		if !t.Upgrade {
			out = append(out, t)
		}
	}
	return out
}
