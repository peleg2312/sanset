package api

// Slow drainer behind a UCS FI uplink (docs/congestion.md "Behind an FI").
// With the FIs in NPV mode every server vHBA logs in (FDISC) on the FI's F
// port-channel on the MDS, so slow drain on that port-channel names no host.
// The initiators behind it are ranked by SAN Analytics numbers the collector
// already stores per path (sanset_mds_path_*, docs/path-latency.md):
// exchange completion time, outstanding I/Os and aborts, set against the
// MB/s each moves. The slow drainer is the vHBA that keeps I/Os waiting
// without moving data, not the heaviest talker. No new call to any switch.

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// DrainRank is one vHBA behind the port with its analytics numbers (nil: no rows).
type DrainRank struct {
	VC, Host, WWPN, HBA, FCID string
	MBps, ECTMs               *float64 `json:",omitempty"`
	Outstanding, AbortsPerMin *float64 `json:",omitempty"`
	Score                     float64
	Why                       string `json:",omitempty"`
}

// FIDrain is the answer for one FI port: the likely slow drainer, when one
// stands out, and the ranked vHBAs. Note says why there is no answer.
type FIDrain struct {
	Read   bool        // analytics rows were found for vHBAs behind the port
	Note   string      `json:",omitempty"`
	Likely *DrainRank  `json:",omitempty"`
	Ranked []DrainRank `json:",omitempty"` // worst first, at most drainTop
	Text   string      // one line for people
	Window string
}

const (
	drainTop    = 5
	drainWindow = "30m"
)

// fiDrain ranks the vHBAs (hosts) logged in through an FI port on switch sw.
func (s *Server) fiDrain(ctx context.Context, t *topology.Snapshot, sw string, hosts []LoadHost) *FIDrain {
	out := &FIDrain{Window: drainWindow}
	sws, err := t.Switches(ctx)
	if err != nil {
		out.Note, out.Text = "switches not read: "+err.Error(), "slow drainer not known"
		return out
	}
	var swInfo *topology.Switch
	for i := range sws {
		if sws[i].Name == sw {
			swInfo = &sws[i]
		}
	}
	if swInfo == nil || len(swInfo.AnalyticsPorts) == 0 {
		out.Note = "SAN Analytics not enabled on this switch"
		// The switch's own note often says the same ("SAN Analytics is not enabled (...)"): add it only when it says more.
		if swInfo != nil && swInfo.AnalyticsNote != "" && !strings.Contains(swInfo.AnalyticsNote, "not enabled") {
			out.Note += " (" + swInfo.AnalyticsNote + ")"
		}
		out.Text = "slow drainer not known: " + out.Note
		return out
	}
	if len(hosts) == 0 {
		out.Note, out.Text = "no vHBA known behind this port", "slow drainer not known: no vHBA known behind this port"
		return out
	}
	x, err := s.zoneIndex(t)
	if err != nil {
		out.Note, out.Text = err.Error(), "slow drainer not known"
		return out
	}
	rows := make([]DrainRank, 0, len(hosts))
	byFCID := map[string]int{}
	var fcids []string
	for _, h := range hosts {
		r := DrainRank{VC: h.VC, Host: h.Host, WWPN: h.WWPN, HBA: h.HBA}
		for _, l := range x.LoginsOf(strings.ToLower(h.WWPN)) {
			if l.Switch == sw && l.FCID != "" {
				r.FCID = l.FCID
			}
		}
		if r.FCID != "" {
			byFCID[r.FCID] = len(rows)
			fcids = append(fcids, r.FCID)
		}
		rows = append(rows, r)
	}
	if len(fcids) == 0 {
		out.Note = "the vHBAs behind this port have no FCID on this switch (FLOGI database not read)"
		out.Text = "slow drainer not known: " + out.Note
		return out
	}
	sort.Strings(fcids)
	sel := `{instance=` + pql(sw) + `,initiator=~` + metricRE(fcids) + `}`
	key := func(l map[string]string) string { return l["initiator"] }
	q := func(f, m string) map[string]float64 {
		v, _ := s.instant(ctx, fmt.Sprintf("sum by (initiator) (%s(sanset_mds_path_%s%s[%s]))", f, m, sel, drainWindow), key)
		return v
	}
	var bytes, timed, ect, act, errs map[string]float64
	parallel(
		func() { bytes = q("rate", "bytes_total") },
		func() { timed = q("rate", "timed_ios_total") },
		func() { ect = q("rate", "ect_us_total") },
		func() { act = q("avg_over_time", "active_ios") },
		func() { errs = q("rate", "errors_total") },
	)
	for f, i := range byFCID {
		r := &rows[i]
		if v, ok := bytes[f]; ok {
			x := round2(v / 1e6)
			r.MBps = &x
		}
		if n := timed[f]; n > 0 {
			x := round2(ect[f] / n / 1000)
			r.ECTMs = &x
		}
		if v, ok := act[f]; ok {
			x := round2(v)
			r.Outstanding = &x
		}
		if v, ok := errs[f]; ok {
			x := round2(v * 60)
			r.AbortsPerMin = &x
		}
	}
	rankDrainers(out, rows)
	return out
}

// rankDrainers scores each vHBA and names the likely slow drainer. Pure, for tests.
//
// A slow drainer holds I/Os open without taking the data: its exchange
// completion time is well above the others' behind the same port, and it
// has many I/Os outstanding for the MB/s it moves, or aborts. A busy vHBA
// with normal ECT is a heavy talker (over-utilization), not a slow drainer.
func rankDrainers(out *FIDrain, rows []DrainRank) {
	var ects, outPer []float64
	for _, r := range rows {
		if r.ECTMs != nil {
			ects = append(ects, *r.ECTMs)
		}
		if r.Outstanding != nil {
			outPer = append(outPer, *r.Outstanding/max(val(r.MBps), 1))
		}
	}
	if len(ects) == 0 && len(outPer) == 0 {
		out.Note = "SAN Analytics is on, but has no rows for the vHBAs behind this port in the last " + drainWindow + " (analytics not enabled on this port?)"
		out.Text = "slow drainer not known: " + out.Note
		return
	}
	out.Read = true
	medECT, medOut := median(ects), median(outPer)
	var ranked []DrainRank
	for _, r := range rows {
		if r.ECTMs == nil && r.Outstanding == nil && r.AbortsPerMin == nil {
			continue
		}
		ratio := 1.0
		if r.ECTMs != nil && medECT > 0 {
			ratio = *r.ECTMs / medECT
		}
		op := 0.0
		if r.Outstanding != nil {
			op = *r.Outstanding / max(val(r.MBps), 1)
		}
		ab := max(val(r.AbortsPerMin), 0)
		r.Score = round2(ratio*(1+op/max(medOut, 0.5)) + 2*ab)
		var why []string
		if r.ECTMs != nil {
			why = append(why, fmt.Sprintf("ECT %.1f ms against %.1f ms median of the %d vHBAs behind the port", *r.ECTMs, medECT, len(ects)))
		}
		if r.Outstanding != nil {
			why = append(why, fmt.Sprintf("%.0f I/Os outstanding at %.1f MB/s", *r.Outstanding, max(val(r.MBps), 0)))
		}
		if ab > 0 {
			why = append(why, fmt.Sprintf("%.1f aborts/min", ab))
		}
		r.Why = strings.Join(why, ", ")
		ranked = append(ranked, r)
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].Score != ranked[j].Score {
			return ranked[i].Score > ranked[j].Score
		}
		return ranked[i].WWPN < ranked[j].WWPN
	})
	if len(ranked) > drainTop {
		ranked = ranked[:drainTop]
	}
	out.Ranked = ranked
	top := ranked[0]
	slowECT := top.ECTMs != nil && medECT > 0 && *top.ECTMs >= 2*medECT && *top.ECTMs-medECT >= 2
	stuck := top.Outstanding != nil && *top.Outstanding >= 4 && *top.Outstanding/max(val(top.MBps), 1) >= 3*max(medOut, 0.5)
	aborts := val(top.AbortsPerMin) >= 1
	if !(slowECT || stuck || aborts) || len(ranked) > 1 && ranked[1].Score >= 0.9*top.Score {
		out.Text = "no vHBA behind the port stands out as a slow drainer (analytics: ECT, outstanding I/Os and aborts alike)"
		return
	}
	out.Likely = &ranked[0]
	who := top.Host
	if who == "" {
		who = top.WWPN
	}
	hba := top.HBA
	if hba == "" {
		hba = top.WWPN
	} else {
		hba += " (" + top.WWPN + ")"
	}
	out.Text = fmt.Sprintf("likely slow drainer: %s vHBA %s (%s)", who, hba, top.Why)
}

// fiDrainMax caps the FI ports one page answers the slow drainer for.
const fiDrainMax = 8

// fiDrainers names the likely slow drainer of up to fiDrainMax FI ports of
// a list: at(i) gives a row's switch and port and whether to look; set
// stores the answer.
func (s *Server) fiDrainers(ctx context.Context, t *topology.Snapshot, n int, at func(int) (string, string, bool), set func(int, *FIDrain)) {
	if s.Metrics == nil {
		return
	}
	done := 0
	for i := 0; i < n && done < fiDrainMax; i++ {
		sw, port, ok := at(i)
		if !ok {
			continue
		}
		done++
		pl, _, err := portHostsOf(ctx, t, sw, port)
		if err != nil {
			continue
		}
		set(i, s.fiDrain(ctx, t, sw, pl.Hosts))
	}
}
