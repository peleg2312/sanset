package events

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

// Set is the storage events of one window, parsed from the lines read.
type Set struct {
	From, To  time.Time
	Lines     int     // lines read
	Truncated bool    // the read hit its limit: counts are at least these
	Events    []Event // newest first
}

// Build parses lines into a set.
func Build(lines []Line, from, to time.Time, limit int) *Set {
	s := &Set{From: from, To: to, Lines: len(lines), Truncated: limit > 0 && len(lines) >= limit}
	for _, l := range lines {
		if e, ok := Parse(l); ok {
			s.Events = append(s.Events, e)
		}
	}
	slices.SortStableFunc(s.Events, func(a, b Event) int { return b.Time.Compare(a.Time) })
	return s
}

// Filter picks events. Empty fields match anything; Host matches with or
// without the domain; Kinds is any of.
type Filter struct {
	Host, NAA, Switch, Port, Src, Q string
	Kinds                           []string
	Since                           time.Time
}

// Match says whether e passes f.
func (f Filter) Match(e Event) bool {
	if !f.Since.IsZero() && e.Time.Before(f.Since) {
		return false
	}
	if f.Host != "" && ShortHost(e.Host) != ShortHost(f.Host) {
		return false
	}
	if f.Switch != "" && (e.Src != SrcMDS && e.Src != SrcUCS || ShortHost(e.Host) != ShortHost(f.Switch)) {
		return false
	}
	if f.NAA != "" && !strings.EqualFold(e.NAA, f.NAA) {
		return false
	}
	if f.Port != "" && !strings.EqualFold(e.Port, f.Port) {
		return false
	}
	if f.Src != "" && e.Src != f.Src {
		return false
	}
	if len(f.Kinds) > 0 && !slices.Contains(f.Kinds, e.Kind) {
		return false
	}
	if f.Q != "" && !strings.Contains(strings.ToLower(e.Line+" "+e.Host), strings.ToLower(f.Q)) {
		return false
	}
	return true
}

// Pick returns the events that pass f, newest first.
func (s *Set) Pick(f Filter) []Event {
	var out []Event
	for _, e := range s.Events {
		if f.Match(e) {
			out = append(out, e)
		}
	}
	return out
}

// Totals counts events per kind.
func Totals(evs []Event) map[string]int {
	m := map[string]int{}
	for _, e := range evs {
		m[e.Kind]++
	}
	return m
}

// DeviceRow is the ESXi events of one device seen from one host on one path.
type DeviceRow struct {
	Host, NAA, HBA, Path, Datastore string
	HostRef                         string `json:",omitempty"` // "vc/name" of the host page, when the topology knows the host
	Counts                          map[string]int
	Total                           int
	First, Last                     time.Time
	Code                            string // the most recent status or sense code
	Sample                          string // the most recent line
}

// PortRow is the fabric events of one switch or FI port.
type PortRow struct {
	Src, Switch, Port string
	Counts            map[string]int
	Total             int
	First, Last       time.Time
	Code              string
	Sample            string
}

// Stalls are the kinds where I/O stops until a failover or the LUN comes
// back (or a fabric link stops passing frames): rows with them sort first.
var Stalls = map[string]bool{KPathDead: true, KRedundancy: true, KAPD: true, KPDL: true, KLostAccess: true, KCreditLoss: true, KLinkFail: true}

// StallCount is the events of a row's counts that are stalls.
func StallCount(c map[string]int) int {
	n := 0
	for k, v := range c {
		if Stalls[k] {
			n += v
		}
	}
	return n
}

// Devices groups ESXi events by host, device and path: rows with stalls
// (dead path, APD, PDL) first, then most events. The page keeps the first
// rows only, so a dead path must not sit behind loud QUEUE FULL rows.
func Devices(evs []Event) []DeviceRow {
	idx := map[[4]string]int{}
	var out []DeviceRow
	// A vobd "path ... is dead" line names the path, not the device: take the
	// device from the host's other lines for that path when there is just one,
	// so one path is one row.
	pathNAA := map[[2]string]string{}
	for _, e := range evs {
		if e.Src != SrcESXi || e.Path == "" || e.NAA == "" {
			continue
		}
		k := [2]string{ShortHost(e.Host), e.Path}
		if n, ok := pathNAA[k]; !ok {
			pathNAA[k] = e.NAA
		} else if n != e.NAA {
			pathNAA[k] = "-" // two devices on one runtime name in the window: leave it
		}
	}
	for _, e := range evs { // newest first
		if e.Src != SrcESXi {
			continue
		}
		if e.NAA == "" && e.Path != "" {
			if n := pathNAA[[2]string{ShortHost(e.Host), e.Path}]; n != "" && n != "-" {
				e.NAA = n
			}
		}
		k := [4]string{ShortHost(e.Host), e.NAA, e.Path, e.Datastore}
		i, ok := idx[k]
		if !ok {
			i = len(out)
			idx[k] = i
			out = append(out, DeviceRow{Host: e.Host, NAA: e.NAA, HBA: e.HBA, Path: e.Path, Datastore: e.Datastore, Counts: map[string]int{},
				Last: e.Time, Code: e.Code, Sample: e.Line})
		}
		r := &out[i]
		r.Counts[e.Kind]++
		r.Total++
		r.First = e.Time
	}
	slices.SortStableFunc(out, func(a, b DeviceRow) int {
		return cmp.Or(cmp.Compare(StallCount(b.Counts), StallCount(a.Counts)), cmp.Compare(b.Total, a.Total),
			cmp.Compare(a.Host, b.Host), cmp.Compare(a.NAA, b.NAA), cmp.Compare(a.Path, b.Path))
	})
	return out
}

// Ports groups switch and FI events by port (switch-wide events such as a
// zone change have no port): rows with stalls (link failure, credit loss)
// first, then most events.
func Ports(evs []Event) []PortRow {
	idx := map[[3]string]int{}
	var out []PortRow
	for _, e := range evs {
		if e.Src != SrcMDS && e.Src != SrcUCS {
			continue
		}
		k := [3]string{e.Src, ShortHost(e.Host), e.Port}
		i, ok := idx[k]
		if !ok {
			i = len(out)
			idx[k] = i
			out = append(out, PortRow{Src: e.Src, Switch: e.Host, Port: e.Port, Counts: map[string]int{}, Last: e.Time, Code: e.Code, Sample: e.Line})
		}
		r := &out[i]
		r.Counts[e.Kind]++
		r.Total++
		r.First = e.Time
	}
	slices.SortStableFunc(out, func(a, b PortRow) int {
		return cmp.Or(cmp.Compare(StallCount(b.Counts), StallCount(a.Counts)), cmp.Compare(b.Total, a.Total),
			cmp.Compare(a.Switch, b.Switch), cmp.Compare(a.Port, b.Port))
	})
	return out
}
