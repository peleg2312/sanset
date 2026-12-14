package api

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/vcenter"
)

// The 20 s store (docs/vcenter.md "20 s for 30 days"): a vcenter source's
// VM samples at 20 s, kept 30 days in their own VictoriaMetrics pair. The VM
// chart draws them in place of the 5-minute line wherever they exist, never
// both: a 5-minute point (and its peak) whose 5 minutes hold 20 s samples
// is left out, so a gap in the 20 s store still shows its 5-minute numbers.

const (
	fineStep = 20 * time.Second
	// fineRange: the longest range drawn at 20 s (4,320 points a line). A
	// longer range keeps 5-minute averages and worst-20-s peaks, which say
	// the same at that width.
	fineRange = 24 * time.Hour
	// fiveMin is the main store's VM sample spacing.
	fiveMin = 5 * time.Minute
	// fineTimeout: the longest wait for one copy (a day of one line is
	// ~30 ms on a full-scale store).
	fineTimeout = 5 * time.Second
)

// fineRead is one chart's read of the 20 s store: loads to run, then join.
type fineRead struct {
	res  [][]Series // [copy*len(FineNames)+metric]
	errs []error
}

// fineLoads reads sel's 20 s series over (start-5m, end] from every copy.
func (s *Server) fineLoads(ctx context.Context, sel string, start, end time.Time) ([]func(), *fineRead) {
	if len(s.Fine) == 0 {
		return nil, nil
	}
	n := len(vcenter.FineNames)
	fr := &fineRead{res: make([][]Series, len(s.Fine)*n), errs: make([]error, len(s.Fine)*n)}
	var loads []func()
	for c, cl := range s.Fine {
		for i, m := range vcenter.FineNames {
			q := fmt.Sprintf("max(last_over_time(%s%s%s[%s]))", vcenter.FinePrefix, m, sel, fineStep)
			k := c*n + i
			loads = append(loads, func() {
				// A copy that hangs must not hold the chart: the other copy, or
				// the 5-minute line, answers.
				qctx, cancel := context.WithTimeout(ctx, fineTimeout)
				defer cancel()
				fr.res[k], fr.errs[k] = cl.QueryRange(qctx, q, start.Add(-fiveMin+fineStep), end, fineStep)
			})
		}
	}
	return loads, fr
}

// points joins the copies: per metric (FineNames) the union of their
// points by time, the first copy's value where both have one. err only
// when no copy answered.
func (fr *fineRead) points() (map[string][][2]float64, error) {
	n := len(vcenter.FineNames)
	out := map[string][][2]float64{}
	var firstErr error
	answered := false
	for i, m := range vcenter.FineNames {
		at := map[float64]float64{}
		for k := i; k < len(fr.res); k += n {
			if fr.errs[k] != nil {
				if firstErr == nil {
					firstErr = fr.errs[k]
				}
				continue
			}
			answered = true
			for _, s := range fr.res[k] {
				for _, p := range s.Points {
					if _, ok := at[p[0]]; !ok {
						at[p[0]] = p[1]
					}
				}
			}
		}
		if len(at) == 0 {
			continue
		}
		pts := make([][2]float64, 0, len(at))
		for t, v := range at {
			pts = append(pts, [2]float64{t, v})
		}
		slices.SortFunc(pts, func(a, b [2]float64) int { return cmp.Compare(a[0], b[0]) })
		out[m] = pts
	}
	if !answered {
		return nil, firstErr
	}
	return out, nil
}

// fineFamily is the FineNames entry a VM chart series is the 5-minute form
// of: sanset_vm_read_iops and sanset_vm_read_iops_peak are read_iops. ""
// for one with no 20 s form (outstanding IO, memory).
func fineFamily(name string) string {
	f, ok := strings.CutPrefix(name, "sanset_vm_")
	if !ok {
		return ""
	}
	f = strings.TrimSuffix(f, vmMax5Suffix)
	f = strings.Replace(strings.TrimSuffix(f, "_peak"), "_peak_", "_", 1)
	if f == "latency_ms" { // the older read+write peak: the 20 s read and write lines replace it
		f = "read_latency_ms"
	}
	if slices.Contains(vcenter.FineNames, f) {
		return f
	}
	return ""
}

// mergeFine puts the 20 s points into the chart answer in place of the
// 5-minute ones they cover. It returns the time of the first 20 s point
// (0: none).
func mergeFine(out map[string][]Series, fine map[string][][2]float64) float64 {
	first := 0.0
	for _, pts := range fine {
		if len(pts) > 0 && (first == 0 || pts[0][0] < first) {
			first = pts[0][0]
		}
	}
	if first == 0 {
		return 0
	}
	// covered: some 20 s sample of fam lies in the 5 minutes ending at t.
	covered := func(fam string, t float64) bool {
		pts := fine[fam]
		i, _ := slices.BinarySearchFunc(pts, t-fiveMin.Seconds(), func(p [2]float64, x float64) int {
			switch {
			case p[0] <= x:
				return -1
			default:
				return 1
			}
		})
		return i < len(pts) && pts[i][0] <= t
	}
	for m, ss := range out {
		fam := fineFamily(m)
		if fam == "" || len(fine[fam]) == 0 {
			continue
		}
		for j := range ss {
			keep := ss[j].Points[:0:0]
			for _, p := range ss[j].Points {
				if !covered(fam, p[0]) {
					keep = append(keep, p)
				}
			}
			ss[j].Points = keep
		}
	}
	for _, fam := range vcenter.FineNames {
		pts := fine[fam]
		if len(pts) == 0 {
			continue
		}
		m := "sanset_vm_" + fam
		labels := map[string]string{"source": "vcenter"}
		var five [][2]float64
		if ss := out[m]; len(ss) > 0 {
			labels = ss[0].Labels
			five = ss[0].Points
		}
		all := append(append(make([][2]float64, 0, len(five)+len(pts)), five...), pts...)
		slices.SortStableFunc(all, func(a, b [2]float64) int { return cmp.Compare(a[0], b[0]) })
		out[m] = []Series{{Labels: labels, Points: all}}
	}
	return first
}
