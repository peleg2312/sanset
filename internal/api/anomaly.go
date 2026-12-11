package api

// Seasonal anomalies (docs/anomaly.md). The flat 4-week median calls a
// backup window "off normal" every night. Here the normal is per hour of the
// week: the mean and spread of the same hour over the last 5 weeks, so 2 AM
// Sunday is compared with earlier 2 AM Sundays.
//
//   - The collector computes the normals once an hour (SeasonalNormals: two
//     1-hour reads per week and family) and stores them as
//     sanset_normal_latency_ms and sanset_normal_latency_std_ms.
//   - Every 5 minutes it scores the latency now against them (AnomalyScores)
//     and writes sanset_anomaly_score, which Grafana alerts on.
//   - Off normal = score over anomaly_z (3). The spread is floored so the
//     band is at least slow_ratio x the normal, and under slow_ms the score
//     is capped at 1: a 0.3 ms volume at 0.9 ms is not news.
//   - An object with less than learn_days of history is "learning": no
//     seasonal normal; Insights then falls back to the 4-week median.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
)

// Stored series.
const (
	NormalMetric    = "sanset_normal_latency_ms"     // mean for this hour of the week
	NormalStdMetric = "sanset_normal_latency_std_ms" // its standard deviation
	ScoreMetric     = "sanset_anomaly_score"         // (now - mean) / spread
)

// seasonWeeks is how many past seasons (weeks, or days while learn_days < 7) make a normal.
const seasonWeeks = 5

// season is the seasonal period and how many past periods with data an
// object needs before it has a normal.
func season(t *config.Thresholds) (period time.Duration, need int) {
	d := t.LearnDays
	if d >= 7 {
		return 7 * 24 * time.Hour, max(1, int(math.Ceil(d/7)))
	}
	return 24 * time.Hour, max(1, int(math.Ceil(d)))
}

// seasonBack is how far back the same local hour of the w-th past season is.
// Whole days and weeks are counted on the wall clock, not as 24 h each: after
// a DST change (Asia/Jerusalem: last Sunday of March and October) the weeks
// before it ran an hour apart in absolute time, so a nightly backup at 02:00
// looked unusual for five weeks.
func seasonBack(now time.Time, w int, period time.Duration) time.Duration {
	days := int(period/(24*time.Hour)) * w
	l := now.In(time.Local)
	return l.Sub(l.AddDate(0, 0, -days))
}

// anomFamily is one kind of object scored: write latency in ms.
type anomFamily struct {
	Kind, Metric string
	By           []string
	Scale        float64
	key          func(l map[string]string) (system, id string)
}

var anomFamilies = func() []anomFamily {
	var out []anomFamily
	for _, f := range baseFamilies {
		f := f
		out = append(out, anomFamily{f.Kind, f.Metric, f.By, f.Scale, func(l map[string]string) (string, string) {
			sys, id, _ := strings.Cut(f.key(l), "\x00")
			return sys, id
		}})
	}
	return append(out, anomFamily{"vm", "sanset_vm_write_latency_ms", []string{"vc", "vm"}, 1,
		func(l map[string]string) (string, string) { return l["vc"], vmKeyOf(l) }})
}()

// q is fn over window of the family's metric, offset when off > 0.
func (f anomFamily) q(fn, window string, off time.Duration) string {
	sel := f.Metric + "[" + window + "]"
	if off > 0 {
		sel += fmt.Sprintf(" offset %dm", int(off.Minutes()))
	}
	q := fmt.Sprintf("max by (%s) (%s(%s))", strings.Join(f.By, ", "), fn, sel)
	if f.Scale != 1 {
		q = fmt.Sprintf("(%s) * %g", q, f.Scale)
	}
	return q
}

// Normal is one object's normal for the hour starting at At.
type Normal struct {
	Kind, System, ID string
	Mean, Std        float64
	Seasons          int // past weeks (or days) with data
}

func normKey(kind, system, id string) string { return kind + "\x00" + system + "\x00" + id }

// SeasonalNormals computes every object's normal for the hour that starts
// at now: the same hour in each of the last seasonWeeks periods. Each period
// gives a mean and a standard deviation; they combine with equal weight
// (pooled variance: the spread inside each hour plus the spread between
// periods). Objects with fewer than `need` periods of data are learning and
// get none; learning counts them.
func SeasonalNormals(ctx context.Context, vc *VMClient, now time.Time, t *config.Thresholds) (out []Normal, learning int, err error) {
	period, need := season(t)
	var errs []error
	// Definition changes at upgrades (defchange.go): a week from before one is
	// read on today's definition (times the step), or left out when the step
	// was not measured, so the new level is not off normal.
	defs := DefChanges(ctx, vc, now)
	for _, f := range anomFamilies {
		type acc struct {
			sys, id       string
			n             int
			sum, sq, var_ float64
		}
		objs := map[string]*acc{}
		for w := 1; w <= max(seasonWeeks, need); w++ {
			off := seasonBack(now, w, period) - time.Hour
			means, err := vc.QueryRange(ctx, f.q("avg_over_time", "1h", off), now, now, time.Minute)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", f.Kind, err))
				break
			}
			sds, err := vc.QueryRange(ctx, f.q("stddev_over_time", "1h", off), now, now, time.Minute)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", f.Kind, err))
				break
			}
			sd := map[string]float64{}
			for _, x := range sds {
				if v, ok := lastPoint(x); ok {
					sys, id := f.key(x.Labels)
					sd[sys+"\x00"+id] = v
				}
			}
			for _, x := range means {
				v, ok := lastPoint(x)
				if !ok {
					continue
				}
				sys, id := f.key(x.Labels)
				k := sys + "\x00" + id
				fac, drop := defRebase(defs, f.Kind, sys, now.Add(-off), now)
				if drop {
					continue
				}
				a := objs[k]
				if a == nil {
					a = &acc{sys: sys, id: id}
					objs[k] = a
				}
				s := sd[k] * fac
				v *= fac
				a.n++
				a.sum += v
				a.sq += v * v
				a.var_ += s * s
			}
		}
		for _, a := range objs {
			if a.n < need {
				learning++
				continue
			}
			n := float64(a.n)
			mean := a.sum / n
			between := math.Max(0, a.sq/n-mean*mean)
			out = append(out, Normal{Kind: f.Kind, System: a.sys, ID: a.id, Mean: mean, Std: math.Sqrt(a.var_/n + between), Seasons: a.n})
		}
	}
	return out, learning, errors.Join(errs...)
}

func lastPoint(x Series) (float64, bool) {
	n := len(x.Points)
	if n == 0 || math.IsNaN(x.Points[n-1][1]) {
		return 0, false
	}
	return x.Points[n-1][1], true
}

// NormalSamples are the stored form of the normals.
func NormalSamples(ns []Normal, at time.Time) []metrics.Sample {
	out := make([]metrics.Sample, 0, 2*len(ns))
	for _, n := range ns {
		l := []metrics.Label{metrics.L("kind", n.Kind), metrics.L("system", n.System), metrics.L("id", n.ID)}
		out = append(out, metrics.NewSample(NormalMetric, round3(n.Mean), at, l...), metrics.NewSample(NormalStdMetric, round3(n.Std), at, l...))
	}
	return out
}

func round3(v float64) float64 { return math.Round(v*1000) / 1000 }

// minSpreadMs keeps a near-constant series from scoring 50 on a 0.1 ms wobble.
const minSpreadMs = 0.05

// spread is the standard deviation the score divides by: at least what
// puts the alert edge (mean + anomaly_z x spread) at slow_ratio x the mean.
func spread(mean, std float64, t *config.Thresholds) float64 {
	return math.Max(math.Max(std, (t.SlowRatio-1)*mean/t.AnomalyZ), minSpreadMs)
}

// anomalyScore is how far now is above its normal, in spreads. Under the
// slow floor it is capped at 1. off: past anomaly_z (above the band and
// over the floor).
func anomalyScore(now, mean, std float64, t *config.Thresholds) (score float64, off bool) {
	score = (now - mean) / spread(mean, std, t)
	if now < t.SlowMs {
		score = math.Min(score, 1)
	}
	score = math.Max(-10, math.Min(score, 99))
	return math.Round(score*100) / 100, score > t.AnomalyZ
}

// bandHigh is the top of the normal band: above it (and over slow_ms) is off normal.
func bandHigh(mean, std float64, t *config.Thresholds) float64 {
	return mean + t.AnomalyZ*spread(mean, std, t)
}

// AnomalyScores scores the latency now (15-minute average, one read per
// family) of every object that has a normal.
func AnomalyScores(ctx context.Context, vc *VMClient, ns map[string]Normal, now time.Time, t *config.Thresholds) (out []metrics.Sample, off int, err error) {
	var errs []error
	for _, f := range anomFamilies {
		ser, err := vc.QueryRange(ctx, f.q("avg_over_time", "15m", 0), now, now, time.Minute)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", f.Kind, err))
			continue
		}
		for _, x := range ser {
			v, ok := lastPoint(x)
			if !ok {
				continue
			}
			sys, id := f.key(x.Labels)
			n, ok := ns[normKey(f.Kind, sys, id)]
			if !ok {
				continue
			}
			s, bad := anomalyScore(v, n.Mean, n.Std, t)
			if bad {
				off++
			}
			out = append(out, metrics.NewSample(ScoreMetric, s, now, metrics.L("kind", f.Kind), metrics.L("system", sys), metrics.L("id", id)))
		}
	}
	return out, off, errors.Join(errs...)
}

// NormalIndex keys normals for AnomalyScores.
func NormalIndex(ns []Normal) map[string]Normal {
	m := make(map[string]Normal, len(ns))
	for _, n := range ns {
		m[normKey(n.Kind, n.System, n.ID)] = n
	}
	return m
}

// normalBand turns stored normal and spread series into the normal line
// and the top of its band (one series each), or nil without a normal.
func normalBand(mean, std []Series, t *config.Thresholds) []Series {
	if len(mean) == 0 || len(mean[0].Points) == 0 {
		return nil
	}
	sd := map[float64]float64{}
	if len(std) > 0 {
		for _, p := range std[0].Points {
			sd[p[0]] = p[1]
		}
	}
	m := Series{Labels: map[string]string{}}
	hi := Series{Labels: map[string]string{}}
	for _, p := range mean[0].Points {
		m.Points = append(m.Points, [2]float64{p[0], round3(p[1])})
		hi.Points = append(hi.Points, [2]float64{p[0], round3(bandHigh(p[1], sd[p[0]], t))})
	}
	return []Series{m, hi}
}
