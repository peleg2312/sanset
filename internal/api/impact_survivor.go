package api

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// The surviving side of a maintenance impact (docs/maintenance-impact.md).
// Taking an FI, a port-channel member, a switch or a fabric down moves its
// load to what is left: the other FI's uplinks, the FI's own uplinks left,
// or the other members of the port-channel. Counting paths says every VM
// keeps one; this says whether the survivor can carry the load. It reads
// the MDS port byte rates already stored (sanset_mds_port_{rx,tx}_bytes_per_second):
// now (15-minute average) and each hour of the last 7 days. No source is asked.

// survivorWindow is how far back the busiest hour is looked for.
const survivorWindow = 7 * 24 * time.Hour

// SurvivorRow is one surviving side and the load it would carry.
type SurvivorRow struct {
	Lost     string // what goes down: "ucs-dc19 FI-B"
	Survivor string // what carries its load: "ucs-dc19 FI-A uplinks (port-channel119 on mds-a-03)"
	Link     string // the survivor's page
	Ports    int    // survivor ports that are up
	CapMBps  float64
	// MovedMBps: the load of the ports that go down, now (busier direction).
	MovedMBps *float64 `json:",omitempty"`
	// NowPct: the survivor's own busy % now; AfterPct: with the moved load.
	NowPct, AfterPct *float64 `json:",omitempty"`
	// PeakPct: with the moved load, at the busiest hour of the last 7 days; PeakAt is that hour.
	PeakPct *float64 `json:",omitempty"`
	PeakAt  string   `json:",omitempty"`
	State   string   // ok, warn, bad (at or over the limit), nodata
	Note    string   `json:",omitempty"`
}

// Survivor is the impact answer's surviving-side block.
type Survivor struct {
	Rows  []SurvivorRow
	Total int
	// Over: rows whose survivor would reach the limit now or at the busiest hour.
	Over  int
	Limit float64 // busy %, the port limit (Settings: port_bad)
	// Headline: one line for the verdict when a survivor is over ("" when none).
	Headline string `json:",omitempty"`
	Note     string
}

// survivorRowsShown is how many rows the answer carries (worst first).
const survivorRowsShown = 12

var reSpeedNum = regexp.MustCompile(`\d+(\.\d+)?`)

// portSpeedMBps reads a switch port speed ("32G", "32 Gbps", "32000" Mb/s)
// as FC MB/s (32G: 3,200 MB/s); 0 when not known.
func portSpeedMBps(s string) float64 {
	m := reSpeedNum.FindString(s)
	if m == "" {
		return 0
	}
	g, _ := strconv.ParseFloat(m, 64)
	if g >= 1000 { // Mb/s
		g /= 1000
	}
	return g * 100
}

func portDownState(st string) bool {
	st = strings.ToLower(strings.TrimSpace(st))
	return st != "" && st != "up" && st != "trunking" && st != "link-up"
}

// survivorLoad reads the survivor groups of an impact and their load.
// Nil when the element moves no load to a survivor, or metrics are not
// configured.
func (s *Server) survivorLoad(ctx context.Context, t *topology.Snapshot, kind, value string) (*Survivor, error) {
	if s.Metrics == nil {
		return nil, nil
	}
	gs, err := t.SurvivorGroups(ctx, kind, value)
	if err != nil || len(gs) == 0 {
		return nil, err
	}
	return s.survivorFrom(ctx, gs, evalAt(ctx))
}

func (s *Server) survivorFrom(ctx context.Context, gs []topology.SurvivorGroup, now time.Time) (*Survivor, error) {
	var sws, pts []string
	for _, g := range gs {
		for _, ps := range [][]topology.SurvivorPort{g.LostPorts, g.KeepPorts} {
			for _, p := range ps {
				sws, pts = append(sws, p.Switch), append(pts, p.Port)
			}
		}
	}
	key := func(l map[string]string) string { return l["instance"] + "/" + l["port"] }
	sel := fmt.Sprintf("{instance=~%s,port=~%s}", metricRE(uniq(sws)), metricRE(uniq(pts)))
	var (
		rxNow, txNow, up map[string]float64
		rxH, txH         map[string]map[float64]float64
		errs             [5]error
	)
	hourly := func(m string, dst *map[string]map[float64]float64, e *error) {
		end := now.Truncate(time.Hour)
		ser, err := s.Metrics.QueryRange(ctx, "max by (instance, port) (avg_over_time("+m+sel+"[1h]))", end.Add(-survivorWindow), end, time.Hour)
		if err != nil {
			*e = err
			return
		}
		out := map[string]map[float64]float64{}
		for _, x := range ser {
			k := key(x.Labels)
			if out[k] == nil {
				out[k] = map[float64]float64{}
			}
			for _, pt := range x.Points {
				if !math.IsNaN(pt[1]) {
					out[k][pt[0]] = pt[1]
				}
			}
		}
		*dst = out
	}
	parallel(
		func() {
			rxNow, errs[0] = s.instant(ctx, "max by (instance, port) (avg_over_time(sanset_mds_port_rx_bytes_per_second"+sel+"[15m]))", key)
		},
		func() {
			txNow, errs[1] = s.instant(ctx, "max by (instance, port) (avg_over_time(sanset_mds_port_tx_bytes_per_second"+sel+"[15m]))", key)
		},
		func() {
			up, errs[2] = s.instant(ctx, "max by (instance, port) (last_over_time(sanset_mds_port_up"+sel+"[15m]))", key)
		},
		func() { hourly("sanset_mds_port_rx_bytes_per_second", &rxH, &errs[3]) },
		func() { hourly("sanset_mds_port_tx_bytes_per_second", &txH, &errs[4]) },
	)
	for _, e := range errs {
		if e != nil {
			return nil, e
		}
	}
	return survivorRows(gs, rxNow, txNow, up, rxH, txH, lim().PortWarn, lim().PortBad), nil
}

// survivorRows works out each group's load from the port rates (bytes/s,
// by "switch/port"): now, and per hour (unix seconds) for the busiest hour.
// A pure function, for the tests.
func survivorRows(gs []topology.SurvivorGroup, rxNow, txNow, up map[string]float64, rxH, txH map[string]map[float64]float64, warn, bad float64) *Survivor {
	out := &Survivor{Limit: bad, Total: len(gs)}
	pk := func(p topology.SurvivorPort) string { return p.Switch + "/" + p.Port }
	isUp := func(p topology.SurvivorPort) bool {
		if v, ok := up[pk(p)]; ok {
			return v > 0
		}
		return !portDownState(p.State)
	}
	pct := func(v float64) *float64 { x := math.Round(v*10) / 10; return &x }
	for _, g := range gs {
		r := SurvivorRow{Lost: g.Lost, Survivor: g.Survivor, Link: g.Link, State: "nodata"}
		var keep []topology.SurvivorPort
		unknownSpeed := 0
		for _, p := range g.KeepPorts {
			if !isUp(p) {
				continue
			}
			sp := portSpeedMBps(p.Speed)
			if sp == 0 && g.UplinkGbps > 0 && !strings.HasPrefix(strings.ToLower(p.Port), "port-channel") {
				sp = float64(g.UplinkGbps) * 100
			}
			if sp == 0 {
				unknownSpeed++
				continue
			}
			r.CapMBps += sp
			r.Ports++
			keep = append(keep, p)
		}
		r.CapMBps = math.Round(r.CapMBps)
		if r.CapMBps == 0 {
			r.State = "bad"
			r.Note = "no surviving port is up: the load has nowhere to go"
			if unknownSpeed > 0 {
				r.State, r.Note = "nodata", "the surviving ports' speed is not known"
			}
			out.Rows = append(out.Rows, r)
			continue
		}
		// Now: the busier direction of the survivor alone, and with the moved load.
		sum := func(ps []topology.SurvivorPort, m map[string]float64) (float64, bool) {
			t, any := 0.0, false
			for _, p := range ps {
				if v, ok := m[pk(p)]; ok {
					t += v
					any = true
				}
			}
			return t, any
		}
		kr, okr := sum(keep, rxNow)
		kt, okt := sum(keep, txNow)
		lr, lokr := sum(g.LostPorts, rxNow)
		lt, lokt := sum(g.LostPorts, txNow)
		lostHourly := false
		for _, p := range g.LostPorts {
			if len(rxH[pk(p)]) > 0 || len(txH[pk(p)]) > 0 {
				lostHourly = true
			}
		}
		lostKnown := lokr || lokt || lostHourly || len(g.LostPorts) == 0
		if okr || okt {
			capB := r.CapMBps * 1e6
			r.NowPct = pct(math.Max(kr, kt) / capB * 100)
			// The moved load unknown (no figure stored for the ports that go
			// down) is not zero: no "after" figure, so it cannot read as fits.
			if lokr || lokt || len(g.LostPorts) == 0 {
				r.AfterPct = pct(math.Max(kr+lr, kt+lt) / capB * 100)
				mv := math.Round(math.Max(lr, lt) / 1e6)
				r.MovedMBps = &mv
			}
		}
		// The busiest hour of the window: survivor and moved load added hour by hour.
		hours := map[float64][2]float64{}
		for _, ps := range [][]topology.SurvivorPort{keep, g.LostPorts} {
			for _, p := range ps {
				for ts, v := range rxH[pk(p)] {
					h := hours[ts]
					h[0] += v
					hours[ts] = h
				}
				for ts, v := range txH[pk(p)] {
					h := hours[ts]
					h[1] += v
					hours[ts] = h
				}
			}
		}
		best, at := -1.0, 0.0
		for ts, h := range hours {
			if v := math.Max(h[0], h[1]); v > best || (v == best && ts > at) {
				best, at = v, ts
			}
		}
		if best >= 0 {
			r.PeakPct = pct(best / (r.CapMBps * 1e6) * 100)
			r.PeakAt = time.Unix(int64(at), 0).UTC().Format(time.RFC3339)
		}
		worst := -1.0
		for _, v := range []*float64{r.AfterPct, r.PeakPct} {
			if v != nil && *v > worst {
				worst = *v
			}
		}
		switch {
		case worst < 0:
			r.State, r.Note = "nodata", "no load figures stored for these ports"
		case !lostKnown && worst < bad:
			r.State, r.Note = "nodata", "no load figure stored for the ports that go down: the moved load is not known"
		case worst >= bad:
			r.State = "bad"
		case worst >= warn:
			r.State = "warn"
		default:
			r.State = "ok"
		}
		if unknownSpeed > 0 && r.Note == "" {
			r.Note = fmt.Sprintf("%d surviving port%s of unknown speed not counted", unknownSpeed, map[bool]string{true: "", false: "s"}[unknownSpeed == 1])
		}
		out.Rows = append(out.Rows, r)
	}
	rank := map[string]int{"bad": 0, "warn": 1, "ok": 2, "nodata": 3}
	val := func(r SurvivorRow) float64 {
		v := -1.0
		for _, p := range []*float64{r.AfterPct, r.PeakPct} {
			if p != nil && *p > v {
				v = *p
			}
		}
		return v
	}
	sort.SliceStable(out.Rows, func(i, j int) bool {
		a, b := out.Rows[i], out.Rows[j]
		if rank[a.State] != rank[b.State] {
			return rank[a.State] < rank[b.State]
		}
		return val(a) > val(b)
	})
	for _, r := range out.Rows {
		if r.State == "bad" {
			out.Over++
		}
	}
	if out.Over > 0 {
		r := out.Rows[0]
		switch {
		case r.CapMBps == 0:
			out.Headline = r.Survivor + ": no surviving port is up"
		case r.AfterPct != nil && *r.AfterPct >= bad:
			out.Headline = fmt.Sprintf("%s would be %.0f%% busy now", r.Survivor, *r.AfterPct)
		default:
			out.Headline = fmt.Sprintf("%s would be %.0f%% busy at the busiest hour", r.Survivor, *r.PeakPct)
		}
		if out.Over > 1 {
			out.Headline += fmt.Sprintf(" (%d survivors over %.0f%%)", out.Over, bad)
		}
	}
	out.Note = fmt.Sprintf("The moved load is the busier direction of the ports that go down, read at the MDS (15-minute average now, hourly averages for the last 7 days). Over %.0f%% busy, frames queue on the survivor and VMs slow down.", bad)
	if len(out.Rows) > survivorRowsShown {
		out.Rows = out.Rows[:survivorRowsShown]
	}
	return out
}
