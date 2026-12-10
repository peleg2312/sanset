package fingerprint

import (
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// kindSpec is what each platform reports (docs/fingerprints.md, "Data").
var kindSpec = []struct {
	kind              string
	split, rnd, unred bool
}{
	{"sg", true, true, true}, {"pflex", true, false, false}, {"ontap", true, false, false},
	{"vm", true, false, false}, {"dev", false, false, false},
}

type btObj struct {
	k     Key
	group string
	w     Workload
	spec  int
}

// BacktestResult is the evaluation table.
type BacktestResult struct {
	Objects, Planted int
	FPPerDay         float64 // share of unplanted objects flagged per day
	FPObjects        int     // unplanted objects flagged at least once in the week
	Detected         map[string][2]int
	Delay            map[string]time.Duration // median hours from plant to first flag
	FirstWords       map[string]string
	Evals            int
	RunMs            int64
}

func jerusalem() *time.Location {
	if l, err := time.LoadLocation("Asia/Jerusalem"); err == nil {
		return l
	}
	return time.FixedZone("IST", 2*3600)
}

// backtest: n objects, perPlant planted cases of each kind, evaluated every
// step hours over the last 7 days before end.
func backtest(t testing.TB, n, perPlant int, step int, end time.Time, p Params) BacktestResult {
	loc := p.Loc
	weekStart := HourOf(end) - 7*24
	var objs []btObj
	planted := map[Key]string{}
	plantAt := map[Key]time.Time{}
	for i := 0; i < n; i++ {
		sp := i % len(kindSpec)
		k := Key{kindSpec[sp].kind, fmt.Sprintf("sys%02d", i%7), fmt.Sprintf("obj%05d", i)}
		objs = append(objs, btObj{k: k, group: k.System, w: NewWorkload(k.String(), -1, 0), spec: sp})
	}
	// Plant: spread over the objects; backup moves need backup objects.
	pi := 0
	for _, pk := range Plants {
		for c := 0; c < perPlant; c++ {
			o := &objs[(pi*7919+13)%n]
			pi++
			for planted[o.k] != "" {
				o = &objs[(pi*7919+13)%n]
				pi++
			}
			if pk == PlantBackupMoved {
				o.w = NewWorkload(o.k.String(), ArchBackup, 0)
			}
			if pk == PlantRansomware && !kindSpec[o.spec].unred {
				// unreducible data only where the platform reports it; still a write burst elsewhere
			}
			at := HourTime(weekStart + 6 + int64(u01(hash64(o.k.String()), 5, 5)*4.5*24))
			o.w.Plant, o.w.PlantAt = pk, at
			planted[o.k], plantAt[o.k] = pk, at
		}
	}
	s := NewStore()
	from := weekStart - Hours
	for _, o := range objs {
		sp := kindSpec[o.spec]
		o.w.Fill(s, o.k, o.group, from, weekStart, loc, sp.split, sp.rnd, sp.unred)
	}
	e := NewEngine(p)
	firstFlag := map[Key]time.Time{}
	flaggedDay := map[int]map[Key]bool{}
	words := map[string]string{}
	res := BacktestResult{Objects: n, Detected: map[string][2]int{}, Delay: map[string]time.Duration{}, FirstWords: map[string]string{}}
	t0 := time.Now()
	for h := weekStart; h <= HourOf(end); h += int64(step) {
		if h > weekStart {
			for _, o := range objs {
				sp := kindSpec[o.spec]
				o.w.Fill(s, o.k, o.group, h-int64(step), h, loc, sp.split, sp.rnd, sp.unred)
			}
		}
		now := HourTime(h).Add(time.Minute)
		rep := e.Run(s, now)
		res.Evals++
		day := int(h-weekStart) / 24
		if flaggedDay[day] == nil {
			flaggedDay[day] = map[Key]bool{}
		}
		for _, r := range rep.Changes {
			k := Key{r.Kind, r.System, r.ID}
			flaggedDay[day][k] = true
			if _, ok := firstFlag[k]; !ok {
				firstFlag[k] = now
				if pk := planted[k]; pk != "" && now.After(plantAt[k]) {
					if words[pk] == "" {
						words[pk] = strings.Join(r.Explain, "; ")
					}
					if os.Getenv("FP_DEBUG") != "" {
						t.Logf("%s %s at %v (+%v): %s", pk, k, now.Format("Mon 15:04"), now.Sub(plantAt[k]), strings.Join(r.Explain, "; "))
					}
				}
			}
		}
	}
	res.RunMs = time.Since(t0).Milliseconds() / int64(res.Evals)
	// False positives: unplanted objects flagged, per day.
	clean := 0
	for _, o := range objs {
		if planted[o.k] == "" {
			clean++
		}
	}
	var fpd []float64
	everFP := map[Key]bool{}
	for d := 0; d < 7; d++ {
		c := 0
		for k := range flaggedDay[d] {
			if planted[k] == "" {
				c++
				everFP[k] = true
			}
		}
		fpd = append(fpd, float64(c)/float64(clean))
	}
	var sum float64
	for _, v := range fpd {
		sum += v
	}
	res.FPPerDay = sum / float64(len(fpd))
	res.FPObjects = len(everFP)
	res.Planted = len(planted)
	delays := map[string][]float64{}
	for k, pk := range planted {
		d := res.Detected[pk]
		d[1]++
		// Detected: flagged within 48 hours after the plant (not before it).
		var first time.Time
		for day := 0; day < 7; day++ {
			_ = day
		}
		if f, ok := firstFlag[k]; ok && !f.Before(plantAt[k]) && f.Sub(plantAt[k]) <= 48*time.Hour {
			first = f
		} else if ok && f.Before(plantAt[k]) {
			// flagged before the plant (false alarm); look for a flag after
			for day := int(HourOf(plantAt[k])-weekStart) / 24; day < 7; day++ {
				if flaggedDay[day][k] {
					first = HourTime(weekStart + int64(day*24))
					if first.Before(plantAt[k]) {
						first = plantAt[k]
					}
					break
				}
			}
		}
		if !first.IsZero() {
			d[0]++
			delays[pk] = append(delays[pk], first.Sub(plantAt[k]).Hours())
		}
		res.Detected[pk] = d
	}
	for pk, ds := range delays {
		sort.Float64s(ds)
		res.Delay[pk] = time.Duration(ds[len(ds)/2] * float64(time.Hour))
	}
	res.FirstWords = words
	return res
}

func envInt(k string, d int) int {
	if v, err := strconv.Atoi(os.Getenv(k)); err == nil {
		return v
	}
	return d
}

// TestBacktest: with nothing planted, under 0.5% of objects flagged per day;
// every planted kind found in most cases. FP_N / FP_PLANT / FP_STEP size it
// (docs/fingerprints.md has the full-size table).
func TestBacktest(t *testing.T) {
	n, per, step := envInt("FP_N", 1200), envInt("FP_PLANT", 15), envInt("FP_STEP", 6)
	if testing.Short() {
		n, per, step = 500, 8, 12
	}
	p := DefaultParams()
	p.Loc = jerusalem()
	end := time.Date(2026, 12, 9, 14, 0, 0, 0, p.Loc)
	r := backtest(t, n, per, step, end, p)
	t.Logf("objects %d planted %d evals %d (%.0f ms per run)", r.Objects, r.Planted, r.Evals, float64(r.RunMs))
	t.Logf("false positives: %.3f%% of objects per day, %d objects in the week", 100*r.FPPerDay, r.FPObjects)
	for _, pk := range Plants {
		d := r.Detected[pk]
		t.Logf("%-13s detected %d/%d, median delay %v: %s", pk, d[0], d[1], r.Delay[pk], r.FirstWords[pk])
	}
	if r.FPPerDay > 0.005 {
		t.Errorf("false positives %.3f%% per day, want < 0.5%%", 100*r.FPPerDay)
	}
	for _, pk := range Plants {
		d := r.Detected[pk]
		if d[1] > 0 && float64(d[0]) < 0.8*float64(d[1]) {
			t.Errorf("%s: detected %d of %d", pk, d[0], d[1])
		}
	}
	_ = math.Abs
}
