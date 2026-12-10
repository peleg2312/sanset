package demo

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/incidents"
	"github.com/peleg2312/sanset/internal/memory"
)

// The rule tuner's demo (docs/rule-tuner.md): one quiet PowerMax FE
// director that the nightly backup pushes just past the "bad" busy limit
// (80 %) for 10 to 15 minutes almost every night of the last month, which
// the on-call engineer snoozes or acknowledges as expected the next
// morning, and three daytime overloads (91 to 96 %) that were real
// incidents, closed out with a fix. The tuner should propose a limit
// between the nightly peaks and the real ones that keeps all three.

// TunerSpike is one planted stretch over the limit.
type TunerSpike struct {
	From, To time.Time
	Peak     float64
	Real     bool
}

// tunerRealDays are the days back of the three real overloads.
var tunerRealDays = []int{6, 15, 23}

// TunerDirector is the planted director: the first quiet one of the first
// array that has one (no incident heat, low normal busy).
func (e *Estate) TunerDirector() (array, director string, ok bool) {
	var best *FEInfo
	for i := range e.FE {
		p := &e.FE[i]
		if p.Hot != 0 || p.Busy >= 45 || p.Director == "" {
			continue
		}
		if best == nil || cmp.Or(cmp.Compare(p.Array, best.Array), cmp.Compare(p.Director, best.Director)) < 0 {
			best = p
		}
	}
	if best == nil {
		return "", "", false
	}
	return best.Array, best.Director, true
}

// TunerSpikes are the planted stretches of the last 30 days, oldest first:
// a backup peak at about 01:05 local on most nights (81 to 87 %), and three
// overloads at 10:20 local (91 to 96 %, 50 minutes).
func TunerSpikes(now time.Time) []TunerSpike {
	now = now.In(time.Local)
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	var out []TunerSpike
	for d := 29; d >= 1; d-- {
		mid := day.AddDate(0, 0, -d)
		if d%9 != 4 { // a few nights the backup stays under the limit
			from := mid.Add(time.Hour + 5*time.Minute)
			out = append(out, TunerSpike{From: from, To: from.Add(time.Duration(10+5*(d%2)) * time.Minute), Peak: 81 + float64((d*37)%60)/10})
		}
		if slices.Contains(tunerRealDays, d) {
			from := mid.Add(10*time.Hour + 20*time.Minute)
			out = append(out, TunerSpike{From: from, To: from.Add(50 * time.Minute), Peak: 91 + float64((d*13)%50)/10, Real: true})
		}
	}
	return out
}

// tunerBusy is the planted director's busy % at t, when a spike covers it.
func tunerBusy(spikes []TunerSpike, t float64) (float64, bool) {
	for _, s := range spikes {
		if t >= float64(s.From.Unix()) && t <= float64(s.To.Unix()) {
			return s.Peak, true
		}
	}
	return 0, false
}

// TunerTriage is what the on-call engineers said about the nightly peaks:
// most snoozed until the end of that day, some acknowledged as expected
// (the backup), two nights with nothing said. Added to Triage's audit.
func (e *Estate) TunerTriage(now time.Time) []config.TriageEvent {
	arr, _, ok := e.TunerDirector()
	if !ok {
		return nil
	}
	key := "cause:director:" + arr
	people := []string{"dana", "yossi", "gilad"}
	var out []config.TriageEvent
	for i, s := range TunerSpikes(now) {
		if s.Real || i%11 == 7 {
			continue
		}
		at := s.From.Add(7*time.Hour + time.Duration(i%5)*9*time.Minute)
		ev := config.TriageEvent{At: at.UTC().Format(time.RFC3339), User: people[i%len(people)], Key: key}
		if i%4 == 3 {
			ev.What = "acknowledged: nightly backup, expected"
		} else {
			end := time.Date(at.Year(), at.Month(), at.Day(), 23, 59, 59, 0, time.Local)
			ev.What = "snoozed until " + end.UTC().Format(time.RFC3339) + ": backup window"
		}
		out = append(out, ev)
	}
	slices.SortFunc(out, func(a, b config.TriageEvent) int { return cmp.Compare(a.At, b.At) })
	return out
}

// TunerRecords are the three real overloads as closed-out incidents.
func (e *Estate) TunerRecords(now time.Time) []memory.Record {
	arr, dir, ok := e.TunerDirector()
	if !ok {
		return nil
	}
	fixes := []string{
		"Moved the new reporting cluster's initiators off " + dir + " (port group change).",
		"Stopped a runaway storage vMotion that read through " + dir + "; rescheduled to the night.",
		"Rebalanced the busiest initiators across the director ports (port group change by the PowerMax team).",
	}
	var out []memory.Record
	n := 0
	for _, s := range TunerSpikes(now) {
		if !s.Real {
			continue
		}
		r := memory.Record{
			ID: fmt.Sprintf("INC-%s-%04x", s.From.UTC().Format("20060102-1504"), 0x7a00+n), Kind: "incident",
			Title: "Busy FE directors on " + arr, Element: "array:" + arr, Severity: "warn",
			Start: s.From, End: s.To, Minutes: int(s.To.Sub(s.From).Minutes()),
			Sig: memory.Signature{Causes: []string{"rc:director"}, Kinds: []string{"array", "director"},
				Objects: []string{"array:" + arr, "director:" + arr + "/" + dir}, Metrics: []string{"fe_busy:up", "dur:medium"},
				Platforms: []string{"powermax"}, Hour: s.From.Hour()},
			Affected:  memory.Affected{VMs: 140 + 37*n, Hosts: 12 + 3*n},
			Confirmed: memory.ConfirmYes, Cause: "Director " + dir + " overloaded in business hours", Fix: fixes[n%len(fixes)],
			Links: []string{fmt.Sprintf("INC%d", 7310+n)}, ClosedBy: []string{"dana.l", "yossi.k", "gilad.p"}[n%3], ClosedAt: s.To.Add(2 * time.Hour),
			Created: s.To.Add(10 * time.Minute), CreatedBy: "sanset", Updated: s.To.Add(2 * time.Hour),
		}
		out = append(out, r)
		n++
	}
	return out
}

// MemoryWithTuner is MemoryHistory plus the rule tuner's three confirmed
// overloads (the browser demo's Seed).
func (e *Estate) MemoryWithTuner() func(st *incidents.State, now time.Time) ([]memory.Record, []memory.Note) {
	return func(st *incidents.State, now time.Time) ([]memory.Record, []memory.Note) {
		recs, notes := MemoryHistory(st, now)
		return append(recs, e.TunerRecords(now)...), notes
	}
}
