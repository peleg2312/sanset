package fingerprint

import (
	"math"
	"time"
)

// Fingerprint features (one value per 24-hour window).
const (
	FLevel = iota // log10(mean IOPS + 1)
	FMBps         // log10(mean MB/s + 0.1)
	FWFrac        // write share of the I/Os
	FRSz          // log2 read size (KB)
	FWSz          // log2 write size (KB)
	FASz          // log2 average size (KB), only when reads and writes are not split
	FRand         // random share of the I/Os
	FUnred        // unreducible share of the data
	FBurst        // log2(p95 / p50) of the hourly IOPS
	FC1           // daily shape: IOPS-weighted cos(2 pi hour/24)
	FS1           // daily shape: IOPS-weighted sin(2 pi hour/24)
	NFeat
)

// Extra shape numbers used to describe a workload type (not in the distance).
const (
	XC2      = iota // 12-hour harmonic, cos
	XS2             // 12-hour harmonic, sin
	XWeekend        // log2(weekend / weekday IOPS)
	NExtra
)

// FeatureInfo describes a feature: its name, its noise floor (the least
// spread a feature may have: a perfectly flat feature does not score huge
// on a tiny wobble) and the least change that counts as a real change in
// plain terms (the "material" gate).
type FeatureInfo struct {
	Name     string
	Label    string
	Floor    float64
	Material float64
}

// Features is indexed by the F* constants.
var Features = [NFeat]FeatureInfo{
	FLevel: {"level", "IOPS", 0.06, math.Log10(2)},
	FMBps:  {"mbps", "MB/s", 0.06, math.Log10(2)},
	FWFrac: {"wfrac", "write share", 0.03, 0.12},
	FRSz:   {"rsz", "read size", 0.12, math.Log2(1.5)},
	FWSz:   {"wsz", "write size", 0.12, math.Log2(1.5)},
	FASz:   {"asz", "I/O size", 0.12, math.Log2(1.5)},
	FRand:  {"rand", "random I/O", 0.03, 0.15},
	FUnred: {"unred", "unreducible data", 0.02, 0.10},
	FBurst: {"burst", "peaks (p95/p50)", 0.12, math.Log2(1.5)},
	FC1:    {"shape_c", "daily shape", 0.04, 0.2},
	FS1:    {"shape_s", "daily shape", 0.04, 0.2},
}

// clock maps absolute hours to local hour of day and hour of week (Monday
// 00:00 = 0) and finds the same wall-clock hour whole weeks or days back
// (DST: a 02:00 backup stays at 02:00). Built once per run.
type clock struct {
	h0, h1 int64 // covered: [h0, h1)
	hod    []int8
	how    []int16
	loc    *time.Location
	now    time.Time
}

func newClock(now time.Time, loc *time.Location) *clock {
	h1 := HourOf(now) + 1
	h0 := h1 - Hours - 24*8
	c := &clock{h0: h0, h1: h1, hod: make([]int8, h1-h0), how: make([]int16, h1-h0), loc: loc, now: now}
	for h := h0; h < h1; h++ {
		t := HourTime(h).In(loc)
		c.hod[h-h0] = int8(t.Hour())
		wd := (int(t.Weekday()) + 6) % 7
		c.how[h-h0] = int16(wd*24 + t.Hour())
	}
	return c
}

func (c *clock) hourOfDay(h int64) int {
	if h < c.h0 || h >= c.h1 {
		return HourTime(h).In(c.loc).Hour()
	}
	return int(c.hod[h-c.h0])
}

func (c *clock) hourOfWeek(h int64) int {
	if h < c.h0 || h >= c.h1 {
		t := HourTime(h).In(c.loc)
		return ((int(t.Weekday())+6)%7)*24 + t.Hour()
	}
	return int(c.how[h-c.h0])
}

// back is the hour index of the same wall-clock hour as h, days earlier.
func (c *clock) back(h int64, days int) int64 {
	t := HourTime(h).In(c.loc)
	return HourOf(t.AddDate(0, 0, -days))
}

// Window is a 24-hour fingerprint: the F* features (NaN when not known),
// the X* shape extras and the volume.
type Window struct {
	X     [NFeat]float64
	Extra [NExtra]float64
	IOPS  float64 // mean IOPS
	MBps  float64 // mean MB/s, NaN when unknown
	Hours int     // hours with data
}

func nanArr() (a [NFeat]float64) {
	for i := range a {
		a[i] = math.NaN()
	}
	return
}

var cos1, sin1 [24]float64

func init() {
	for h := range cos1 {
		a := 2 * math.Pi * float64(h) / 24
		cos1[h], sin1[h] = math.Cos(a), math.Sin(a)
	}
}

// minHours: a window needs this many of its 24 hours.
const minHours = 18

// window computes the fingerprint of hours [end-n, end).
func (c *clock) window(o *Object, end int64, n int) Window {
	w := Window{X: nanArr(), MBps: math.NaN()}
	for i := range w.Extra {
		w.Extra[i] = math.NaN()
	}
	var sumI, sumMB, nMB float64
	var sumWF, wWF, sumR, sumRS, sumW, sumWS, sumA, sumAS, sumRand, wRand, sumUn, nUn float64
	var c1, s1, c2, s2 float64
	hours := make([]float64, 0, n)
	for h := end - int64(n); h < end; h++ {
		x := o.Hour(h)
		if math.IsNaN(x) {
			continue
		}
		hours = append(hours, x)
		sumI += x
		b := floorDiv(h, BlockH)
		if a := o.blockKB(BASz, b); !math.IsNaN(a) {
			sumMB += x * a / 1024
			nMB++
			sumA += x
			sumAS += x * a
		}
		wf := o.BlockAt(BWFrac, b)
		if !math.IsNaN(wf) {
			sumWF += x * wf
			wWF += x
			r, wr := x*(1-wf), x*wf
			if s := o.blockKB(BRSz, b); !math.IsNaN(s) {
				sumR += r
				sumRS += r * s
			}
			if s := o.blockKB(BWSz, b); !math.IsNaN(s) {
				sumW += wr
				sumWS += wr * s
			}
		}
		if v := o.BlockAt(BRand, b); !math.IsNaN(v) {
			sumRand += x * v
			wRand += x
		}
		if v := o.BlockAt(BUnred, b); !math.IsNaN(v) {
			sumUn += v
			nUn++
		}
		hd := c.hourOfDay(h)
		c1 += x * cos1[hd]
		s1 += x * sin1[hd]
		c2 += x * cos1[(2*hd)%24]
		s2 += x * sin1[(2*hd)%24]
	}
	w.Hours = len(hours)
	if w.Hours < minHours*n/24 {
		return w
	}
	nh := float64(w.Hours)
	w.IOPS = sumI / nh
	w.X[FLevel] = math.Log10(w.IOPS + 1)
	if nMB >= nh/2 {
		w.MBps = sumMB / nMB
		w.X[FMBps] = math.Log10(w.MBps + 0.1)
	}
	if wWF >= sumI/2 && sumI > 0 {
		w.X[FWFrac] = sumWF / wWF
	}
	// A side needs some traffic for its size to mean anything.
	if sumR/nh >= 0.5 && sumR >= 0.03*sumI {
		w.X[FRSz] = math.Log2(sumRS / sumR)
	}
	if sumW/nh >= 0.5 && sumW >= 0.03*sumI {
		w.X[FWSz] = math.Log2(sumWS / sumW)
	}
	if math.IsNaN(w.X[FRSz]) && math.IsNaN(w.X[FWSz]) && sumA > 0 {
		w.X[FASz] = math.Log2(sumAS / sumA)
	}
	if wRand >= sumI/2 && sumI > 0 {
		w.X[FRand] = sumRand / wRand
	}
	if nUn > 0 {
		w.X[FUnred] = sumUn / nUn
	}
	if sumI > 0 {
		p50 := quantile(hours, 0.5)
		if p50 >= 0.5 {
			w.X[FBurst] = math.Log2(math.Max(1, quantile(hours, 0.95)/p50))
		} else {
			w.X[FBurst] = math.Log2(math.Max(1, (quantile(hours, 0.95)+0.5)/(p50+0.5)))
		}
		w.X[FC1], w.X[FS1] = c1/sumI, s1/sumI
		w.Extra[XC2], w.Extra[XS2] = c2/sumI, s2/sumI
	}
	return w
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}
