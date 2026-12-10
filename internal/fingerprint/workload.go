package fingerprint

import (
	"hash/fnv"
	"math"
	"time"
)

// A workload model for the browser demo, sansim and the backtest: each
// object gets an archetype (database, backup, analytics, VDI, logs, file,
// steady, night batch) with its own level, mix, sizes, daily and weekly
// shape and noise, all from a hash of its key: the same object looks the
// same in every process. Planted cases change it from a given time.

// Archetypes.
const (
	ArchOLTP = iota
	ArchBackup
	ArchDSS
	ArchVDI
	ArchLogs
	ArchFile
	ArchSteady
	ArchBatch
	NArch
)

// ArchNames for tests and docs.
var ArchNames = [NArch]string{"oltp", "backup", "dss", "vdi", "logs", "file", "steady", "batch"}

// Plant kinds.
const (
	PlantBackupMoved = "backup_moved" // the nightly backup starts 3 hours later
	PlantRansomware  = "ransomware"   // 10 hours of big, unreducible writes, then unreducible data stays
	PlantNewApp      = "new_app"      // a second, different application starts on the object
	PlantQuiet       = "quiet"        // the object goes (almost) idle
)

// Plants lists the plant kinds.
var Plants = []string{PlantBackupMoved, PlantRansomware, PlantNewApp, PlantQuiet}

// Workload is one object's made-up behaviour.
type Workload struct {
	Arch    int
	Level   float64 // mean IOPS on a working day
	WFrac   float64
	RKB     float64
	WKB     float64
	Rand    float64
	Peak    float64 // local hour of the daily peak
	Width   float64 // hours
	Amp     float64 // peak height over the base
	Weekend float64 // weekend level factor
	Noise   float64 // hourly log-normal sigma
	Unred   float64
	seed    uint64

	Plant   string
	PlantAt time.Time
}

func hash64(s string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(s))
	return h.Sum64()
}

func mix(x uint64) uint64 {
	x += 0x9E3779B97F4A7C15
	x = (x ^ (x >> 30)) * 0xBF58476D1CE4E5B9
	x = (x ^ (x >> 27)) * 0x94D049BB133111EB
	return x ^ (x >> 31)
}

// u01 is a uniform number in [0,1) for (seed, a, b).
func u01(seed uint64, a, b int64) float64 {
	return float64(mix(seed^mix(uint64(a)*0x100000001B3+uint64(b)))>>11) / float64(1<<53)
}

// gauss is a standard normal number for (seed, a, b) (Box-Muller).
func gauss(seed uint64, a, b int64) float64 {
	u1 := math.Max(1e-12, u01(seed, a, b))
	u2 := u01(seed^0xABCDEF, a, b)
	return math.Sqrt(-2*math.Log(u1)) * math.Cos(2*math.Pi*u2)
}

// NewWorkload makes the workload of an object. level <= 0: pick one.
// arch < 0: pick one from the key.
func NewWorkload(key string, arch int, level float64) Workload {
	s := hash64(key)
	u := func(i int64) float64 { return u01(s, 999, i) }
	if arch < 0 {
		// Estate mix: databases and file/general most common.
		cum := []float64{0.30, 0.40, 0.48, 0.56, 0.64, 0.80, 0.94, 1}
		x := u(1)
		arch = 0
		for arch < NArch-1 && x > cum[arch] {
			arch++
		}
	}
	w := Workload{Arch: arch, seed: s, Weekend: 0.4 + 0.4*u(2), Noise: 0.10 + 0.12*u(3), Unred: 0.1 + 0.2*u(4)}
	if level <= 0 {
		level = math.Exp(math.Log(50) + u(5)*math.Log(8000/50))
	}
	w.Level = level
	j := func(i int64, a, b float64) float64 { return a + (b-a)*u(i) }
	switch arch {
	case ArchOLTP:
		w.WFrac, w.RKB, w.WKB, w.Rand = j(10, 0.3, 0.55), j(11, 8, 16), j(12, 8, 16), j(13, 0.7, 0.9)
		w.Peak, w.Width, w.Amp = j(14, 11, 15), 5, j(15, 0.8, 1.6)
	case ArchBackup:
		w.WFrac, w.RKB, w.WKB, w.Rand = j(10, 0.75, 0.9), j(11, 64, 256), j(12, 128, 512), j(13, 0.05, 0.2)
		w.Peak, w.Width, w.Amp = j(14, 22.5, 25.5), 2, j(15, 6, 12)
		w.Weekend = 1
	case ArchDSS:
		w.WFrac, w.RKB, w.WKB, w.Rand = j(10, 0.1, 0.25), j(11, 128, 512), j(12, 32, 128), j(13, 0.1, 0.3)
		w.Peak, w.Width, w.Amp = j(14, 9, 17), 4, j(15, 1, 2.5)
	case ArchVDI:
		w.WFrac, w.RKB, w.WKB, w.Rand = j(10, 0.2, 0.35), j(11, 8, 24), j(12, 4, 8), j(13, 0.8, 0.95)
		w.Peak, w.Width, w.Amp = j(14, 7.5, 9), 1.5, j(15, 3, 5)
		w.Weekend = 0.2
	case ArchLogs:
		w.WFrac, w.RKB, w.WKB, w.Rand = j(10, 0.8, 0.95), j(11, 4, 16), j(12, 4, 16), j(13, 0.1, 0.3)
		w.Peak, w.Width, w.Amp = j(14, 10, 16), 6, j(15, 0.3, 0.8)
	case ArchFile:
		w.WFrac, w.RKB, w.WKB, w.Rand = j(10, 0.08, 0.2), j(11, 32, 64), j(12, 16, 64), j(13, 0.4, 0.7)
		w.Peak, w.Width, w.Amp = j(14, 10, 15), 5, j(15, 0.8, 1.5)
	case ArchSteady:
		w.WFrac, w.RKB, w.WKB, w.Rand = j(10, 0.3, 0.7), j(11, 4, 32), j(12, 4, 32), j(13, 0.5, 0.9)
		w.Peak, w.Width, w.Amp = 12, 6, j(15, 0, 0.15)
		w.Weekend = 0.9
	case ArchBatch:
		w.WFrac, w.RKB, w.WKB, w.Rand = j(10, 0.3, 0.6), j(11, 32, 64), j(12, 32, 64), j(13, 0.3, 0.6)
		w.Peak, w.Width, w.Amp = j(14, 1, 4), 3, j(15, 2, 4)
		w.Weekend = 0.8
	}
	return w
}

// bump is a smooth daily peak (circular Gaussian in hours).
func bump(h, peak, width float64) float64 {
	d := math.Mod(h-peak+36, 24) - 12
	return math.Exp(-0.5 * d * d / (width * width / 4))
}

// Sample is one hour of an object: IOPS and the mix.
type Sample struct {
	R, W     float64 // read and write IOPS
	RKB, WKB float64 // read and write size
	Rand     float64 // random share
	Unred    float64 // unreducible share
}

// At is the object's hour starting at t (local time decides the shape).
func (w Workload) At(t time.Time, loc *time.Location) Sample {
	lt := t.In(loc)
	h := float64(lt.Hour()) + 0.5
	hi := HourOf(t)
	day := int64(math.Floor(float64(hi) / 24))
	wd := lt.Weekday()
	weekend := wd == time.Saturday || wd == time.Sunday
	s := w.shapeSample(h, weekend, w.Peak, hi, day)
	if w.Plant == "" || t.Before(w.PlantAt) {
		return s
	}
	since := t.Sub(w.PlantAt).Hours()
	switch w.Plant {
	case PlantBackupMoved:
		s = w.shapeSample(h, weekend, w.Peak+3, hi, day)
	case PlantRansomware:
		if since < 10 {
			extra := 6 * w.Level * (1 + 0.2*gauss(w.seed, hi, 77))
			s.WKB = (s.W*s.WKB + extra*64) / (s.W + extra)
			s.W += extra
			s.Rand = (s.Rand*(s.R+s.W-extra) + 0.3*extra) / (s.R + s.W)
		}
		s.Unred = math.Min(0.95, s.Unred+0.6*math.Min(1, since/10))
	case PlantNewApp:
		// A daytime analytics job: large reads, 1.5x the object's level.
		a := 1.5 * w.Level * (0.3 + 1.2*bump(h, 14, 5)) * math.Exp(w.Noise*gauss(w.seed, hi, 55))
		if weekend {
			a *= 0.5
		}
		r := a * 0.85
		s.RKB = (s.R*s.RKB + r*256) / (s.R + r)
		s.WKB = (s.W*s.WKB + (a-r)*64) / (s.W + a - r)
		s.R += r
		s.W += a - r
		s.Rand = 0.5 * s.Rand
	case PlantQuiet:
		s.R *= 0.03
		s.W *= 0.03
	}
	return s
}

func (w Workload) shapeSample(h float64, weekend bool, peak float64, hi, day int64) Sample {
	base := 1.0
	if w.Arch == ArchBackup || w.Arch == ArchBatch {
		base = 0.15
	}
	f := base + w.Amp*bump(h, peak, w.Width)
	if weekend {
		f *= w.Weekend
	}
	// Normalize so the daily mean is about Level.
	norm := base + w.Amp*w.Width*0.6267/24*2
	dayDrift := math.Exp(0.06 * gauss(w.seed, day, 11))
	iops := w.Level * f / norm * dayDrift * math.Exp(w.Noise*gauss(w.seed, hi, 1))
	wf := clamp01(w.WFrac + 0.03*gauss(w.seed, hi, 2))
	rkb := w.RKB * math.Exp2(0.12*gauss(w.seed, hi, 3))
	wkb := w.WKB * math.Exp2(0.12*gauss(w.seed, hi, 4))
	if w.Arch == ArchBackup || w.Arch == ArchBatch {
		// Outside the job: a little small housekeeping I/O.
		b := bump(h, peak, w.Width)
		if b < 0.2 {
			rkb, wkb, wf = 8, 8, 0.4
		}
	}
	return Sample{R: iops * (1 - wf), W: iops * wf, RKB: rkb, WKB: wkb,
		Rand: clamp01(w.Rand + 0.03*gauss(w.seed, hi, 5)), Unred: clamp01(w.Unred + 0.005*gauss(w.seed, day, 6))}
}

func clamp01(v float64) float64 { return math.Max(0, math.Min(1, v)) }

// Fill writes the object's hours [from, to) into the store, with blocks
// aggregated over their hours (writing a block when its last hour is in).
// split: reads and writes are reported apart (sizes per side); rand, unred:
// the platform reports them.
func (w Workload) Fill(s *Store, k Key, group string, from, to int64, loc *time.Location, split, rnd, unred bool) {
	for b := floorDiv(from, BlockH); b*BlockH < to; b++ {
		var R, W, RB, WB, RA, UN, n float64
		for h := b * BlockH; h < (b+1)*BlockH; h++ {
			x := w.At(HourTime(h), loc)
			if h >= from && h < to {
				s.PutHour(k, group, h, x.R+x.W)
			}
			R += x.R
			W += x.W
			RB += x.R * x.RKB
			WB += x.W * x.WKB
			RA += (x.R + x.W) * x.Rand
			UN += x.Unred
			n++
		}
		if (b+1)*BlockH > to {
			break
		}
		s.PutBlock(k, group, b, BlockOf(R, W, RB, WB, RB+WB, split, ratio(RA, R+W, rnd), ratio(UN, n, unred)))
	}
}

func ratio(a, b float64, ok bool) float64 {
	if !ok || b <= 0 {
		return math.NaN()
	}
	return a / b
}

// BlockOf turns a block's average read and write IOPS and KB/s into its
// features. split: the sides are reported apart. totalKB is used when not.
func BlockOf(R, W, RKBs, WKBs, totalKBs float64, split bool, rnd, unred float64) Block {
	b := NaNBlock()
	if R+W > 0 && !math.IsNaN(R+W) {
		b[BWFrac] = W / (R + W)
		if !math.IsNaN(totalKBs) && totalKBs > 0 {
			b[BASz] = math.Log2(totalKBs / (R + W))
		}
	}
	if split {
		if R > 0 && RKBs > 0 {
			b[BRSz] = math.Log2(RKBs / R)
		}
		if W > 0 && WKBs > 0 {
			b[BWSz] = math.Log2(WKBs / W)
		}
	}
	b[BRand] = rnd
	b[BUnred] = unred
	return b
}
