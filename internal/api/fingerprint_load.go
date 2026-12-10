package api

// Workload fingerprints: the reads that fill the collector's compact history
// (docs/fingerprints.md, "Data"). VictoriaMetrics only, never a source:
// per family, one range read of each raw metric, hourly for the IOPS and
// every 4 hours for the mix, from the last hour filled to now (no-gap rule 3:
// a collector that was down or a new leader reads what it missed, at most
// 5 weeks). Long ranges are cut by system (array, cluster, vCenter) so one
// answer stays a few million points at most.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/fingerprint"
)

// fpFamily is one kind of object and the series that describe its I/O.
type fpFamily struct {
	Kind string
	By   []string // first: the system label
	key  func(l map[string]string) (system, id string)
	grp  func(l map[string]string) string
	// IOPS: T (total) or R + W.
	T, R, W string
	// Throughput in KB/s: RB and WB per side (split), else MB total.
	RB, WB  string
	BScale  float64 // RB/WB unit to KB/s
	MB      string
	MBScale float64
	Rand    string // random share in percent
	// Unreducible share: Unred / (Unred + Red), keyed by UBy.
	Unred, Red string
	UBy        []string
}

var fpFamilies = []fpFamily{
	{Kind: "sg", By: []string{"array", "id"},
		key: func(l map[string]string) (string, string) { return l["array"], l["id"] },
		grp: func(l map[string]string) string { return l["array"] },
		R:   "sanset_powermax_storage_group_host_reads", W: "sanset_powermax_storage_group_host_writes",
		RB: "sanset_powermax_storage_group_mb_read", WB: "sanset_powermax_storage_group_mb_written", BScale: 1024,
		MB: "sanset_powermax_storage_group_host_mbs", MBScale: 1024,
		Rand:  "sanset_powermax_storage_group_percent_random_io",
		Unred: "sanset_powermax_sg_unreducible_bytes", Red: "sanset_powermax_sg_reducible_bytes", UBy: []string{"array", "sg"}},
	{Kind: "pflex", By: []string{"system", "volume", "pool"},
		key: func(l map[string]string) (string, string) { return l["system"], l["volume"] },
		grp: func(l map[string]string) string { return l["system"] + "/" + l["pool"] },
		R:   "sanset_powerflex_volume_read_iops", W: "sanset_powerflex_volume_write_iops",
		RB: "sanset_powerflex_volume_read_bytes_per_second", WB: "sanset_powerflex_volume_write_bytes_per_second", BScale: 1.0 / 1024},
	{Kind: "ontap", By: []string{"cluster", "svm", "volume", "lun"},
		key: func(l map[string]string) (string, string) {
			return l["cluster"], l["svm"] + "/" + l["volume"] + "/" + l["lun"]
		},
		grp: func(l map[string]string) string { return l["cluster"] },
		R:   "lun_read_ops", W: "lun_write_ops", RB: "lun_read_data", WB: "lun_write_data", BScale: 1.0 / 1024},
	{Kind: "vm", By: []string{"vc", "vm"},
		key: func(l map[string]string) (string, string) { return l["vc"], l["vm"] },
		grp: func(l map[string]string) string { return l["vc"] },
		R:   "sanset_vm_read_iops", W: "sanset_vm_write_iops", RB: "sanset_vm_read_kbps", WB: "sanset_vm_write_kbps", BScale: 1},
	{Kind: "dev", By: []string{"array", "device"},
		key: func(l map[string]string) (string, string) { return l["array"], l["device"] },
		grp: func(l map[string]string) string { return l["array"] },
		T:   "sanset_powermax_device_io_rate", MB: "sanset_powermax_device_host_mbs", MBScale: 1024},
}

// FingerprintKinds are the kinds the collector fingerprints by default.
var FingerprintKinds = []string{"sg", "pflex", "ontap", "vm", "dev"}

// fpMaxFillHours bounds the hours one fill reads per kind.
const fpMaxFillHours = 7 * 24

// fpShardAbove: ranges longer than this many steps are read per system.
const fpShardAbove = 12

// FillStats says what one fill read.
type FillStats struct {
	Reads, Series, Points int
	Hours, Blocks         map[string]int // steps read per kind
}

func (fs *FillStats) add(kind, suffix string, n int) {
	if suffix == "" {
		fs.Hours[kind] += n
	} else {
		fs.Blocks[kind] += n
	}
}

// FingerprintFill reads, per kind, the hours and blocks the store does not
// have yet (up to the last whole hour before now) and stores them.
func FingerprintFill(ctx context.Context, vc *VMClient, st *fingerprint.Store, now time.Time, kinds map[string]bool) (FillStats, error) {
	fs := FillStats{Hours: map[string]int{}, Blocks: map[string]int{}}
	end := fingerprint.HourOf(now) // hours < end are complete
	endB := end / fingerprint.BlockH
	var errs []error
	for _, f := range fpFamilies {
		if kinds != nil && !kinds[f.Kind] {
			continue
		}
		// Newest first: the hours since the last read, then (a cold start,
		// a long outage) at most a week further back per run, until the
		// 5 weeks are there. The analysis runs on what is there.
		for _, part := range []struct {
			suffix string
			end    int64
			span   int64
			fill   func(from, to int64) (int, error)
		}{
			{"", end, fingerprint.Hours, func(a, b int64) (int, error) { return fpFillHours(ctx, vc, st, f, a, b, &fs) }},
			{"/b", endB, fingerprint.Blocks, func(a, b int64) (int, error) { return fpFillBlocks(ctx, vc, st, f, a, b, &fs) }},
		} {
			key, backKey := f.Kind+part.suffix, f.Kind+part.suffix+"/back"
			week := int64(fpMaxFillHours)
			if part.suffix != "" {
				week /= fingerprint.BlockH
			}
			oldest := part.end - part.span
			through, ok := st.Through[key]
			back := st.Through[backKey]
			if !ok || through < oldest {
				through, back = part.end, part.end
				// cold: the newest week first
				from := max(oldest, part.end-week)
				n, err := part.fill(from, part.end)
				if err != nil {
					errs = append(errs, fmt.Errorf("%s%s: %w", f.Kind, part.suffix, err))
					continue
				}
				st.Through[key], st.Through[backKey] = part.end, from
				fs.add(f.Kind, part.suffix, n)
				continue
			}
			if through < part.end {
				from := max(through, part.end-week)
				if from > through {
					back = from // a gap longer than a week: refill it from the back
				}
				n, err := part.fill(from, part.end)
				if err != nil {
					errs = append(errs, fmt.Errorf("%s%s: %w", f.Kind, part.suffix, err))
					continue
				}
				st.Through[key] = part.end
				st.Through[backKey] = back
				fs.add(f.Kind, part.suffix, n)
			}
			if back > oldest {
				from := max(oldest, back-week)
				n, err := part.fill(from, back)
				if err != nil {
					errs = append(errs, fmt.Errorf("%s%s older: %w", f.Kind, part.suffix, err))
					continue
				}
				st.Through[backKey] = from
				fs.add(f.Kind, part.suffix, n)
			}
		}
	}
	return fs, errors.Join(errs...)
}

// fpQ is fn(metric[window]) grouped by the family's labels, optionally
// limited to one system.
func (f fpFamily) q(metric, fn, window string, by []string, shard string) string {
	sel := metric
	if shard != "" {
		sel += fmt.Sprintf(`{%s=%q}`, by[0], shard)
	}
	return fmt.Sprintf("max by (%s) (%s(%s[%s]))", strings.Join(by, ", "), fn, sel, window)
}

// fpShards lists the systems that reported metric in the last day.
func fpShards(ctx context.Context, vc *VMClient, f fpFamily, metric string, at time.Time) ([]string, error) {
	ser, err := vc.QueryRange(ctx, fmt.Sprintf("count by (%s) (last_over_time(%s[1d]))", f.By[0], metric), at, at, time.Hour)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, x := range ser {
		if s := x.Labels[f.By[0]]; !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out, nil
}

// fpRead reads fn(metric[window]) at steps ending at the step ends
// (from+1 .. to) x step, per system when the range is long. vals: key ->
// step index -> value; groups: key -> group.
func fpRead(ctx context.Context, vc *VMClient, f fpFamily, metric, fn string, by []string, keyOf func(map[string]string) string,
	from, to int64, step time.Duration, fs *FillStats) (map[string]map[int64]float64, map[string]string, error) {
	out := map[string]map[int64]float64{}
	grp := map[string]string{}
	if metric == "" {
		return out, grp, nil
	}
	endT := time.Unix(to*int64(step/time.Second), 0)
	shards := []string{""}
	if to-from > fpShardAbove {
		s, err := fpShards(ctx, vc, f, metric, endT)
		if err != nil {
			return nil, nil, err
		}
		shards = s
		fs.Reads++
	}
	win := fmt.Sprintf("%dm", int(step.Minutes()))
	for _, sh := range shards {
		// Long ranges also in pieces of at most a week of steps.
		chunk := int64(7 * 24 * time.Hour / step)
		for a := from; a < to; a += chunk {
			b := min(to, a+chunk)
			s0 := time.Unix((a+1)*int64(step/time.Second), 0)
			s1 := time.Unix(b*int64(step/time.Second), 0)
			ser, err := vc.QueryRange(ctx, f.q(metric, fn, win, by, sh), s0, s1, step)
			fs.Reads++
			if err != nil {
				return nil, nil, err
			}
			for _, x := range ser {
				k := keyOf(x.Labels)
				m := out[k]
				if m == nil {
					m = map[int64]float64{}
					out[k] = m
					if f.grp != nil {
						grp[k] = f.grp(x.Labels)
					}
				}
				fs.Series++
				for _, p := range x.Points {
					if math.IsNaN(p[1]) {
						continue
					}
					// The value at t covers the step ending at t.
					idx := int64(p[0])/int64(step/time.Second) - 1
					if idx >= a && idx < b {
						m[idx] = p[1]
						fs.Points++
					}
				}
			}
		}
	}
	return out, grp, nil
}

func fpKey(f fpFamily) func(map[string]string) string {
	return func(l map[string]string) string {
		s, id := f.key(l)
		return s + "\x00" + id
	}
}

func fpSplitKey(k string) (string, string) {
	s, id, _ := strings.Cut(k, "\x00")
	return s, id
}

func fpFillHours(ctx context.Context, vc *VMClient, st *fingerprint.Store, f fpFamily, from, to int64, fs *FillStats) (int, error) {
	kf := fpKey(f)
	var ios map[string]map[int64]float64
	var grp map[string]string
	if f.T != "" {
		var err error
		ios, grp, err = fpRead(ctx, vc, f, f.T, "avg_over_time", f.By, kf, from, to, time.Hour, fs)
		if err != nil {
			return 0, err
		}
	} else {
		r, g1, err := fpRead(ctx, vc, f, f.R, "avg_over_time", f.By, kf, from, to, time.Hour, fs)
		if err != nil {
			return 0, err
		}
		w, g2, err := fpRead(ctx, vc, f, f.W, "avg_over_time", f.By, kf, from, to, time.Hour, fs)
		if err != nil {
			return 0, err
		}
		ios, grp = map[string]map[int64]float64{}, g1
		for k, g := range g2 {
			grp[k] = g
		}
		for k, rm := range r {
			wm := w[k]
			m := map[int64]float64{}
			for h, rv := range rm {
				if wv, ok := wm[h]; ok {
					m[h] = rv + wv
				}
			}
			ios[k] = m
		}
	}
	for k, m := range ios {
		sys, id := fpSplitKey(k)
		key := fingerprint.Key{Kind: f.Kind, System: sys, ID: id}
		for h := from; h < to; h++ {
			if v, ok := m[h]; ok {
				st.PutHour(key, grp[k], h, v)
			}
		}
	}
	return int(to - from), nil
}

func fpFillBlocks(ctx context.Context, vc *VMClient, st *fingerprint.Store, f fpFamily, from, to int64, fs *FillStats) (int, error) {
	kf := fpKey(f)
	step := fingerprint.BlockH * time.Hour
	read := func(m string, by []string, kf func(map[string]string) string) (map[string]map[int64]float64, map[string]string, error) {
		return fpRead(ctx, vc, f, m, "avg_over_time", by, kf, from, to, step, fs)
	}
	var R, W, T, RB, WB, MB, RA map[string]map[int64]float64
	grp := map[string]string{}
	var err error
	for _, x := range []struct {
		m   string
		dst *map[string]map[int64]float64
	}{{f.R, &R}, {f.W, &W}, {f.T, &T}, {f.RB, &RB}, {f.WB, &WB}, {f.MB, &MB}, {f.Rand, &RA}} {
		var g map[string]string
		*x.dst, g, err = read(x.m, f.By, kf)
		if err != nil {
			return 0, err
		}
		for k, v := range g {
			grp[k] = v
		}
	}
	// Unreducible share, by the reduction series' own labels (hourly inventory).
	var UN, RD map[string]map[int64]float64
	if f.Unred != "" {
		ukf := func(l map[string]string) string { return l[f.UBy[0]] + "\x00" + l[f.UBy[1]] }
		if UN, _, err = fpRead(ctx, vc, f, f.Unred, "last_over_time", f.UBy, ukf, from, to, step, fs); err != nil {
			return 0, err
		}
		if RD, _, err = fpRead(ctx, vc, f, f.Red, "last_over_time", f.UBy, ukf, from, to, step, fs); err != nil {
			return 0, err
		}
	}
	keys := map[string]bool{}
	for _, m := range []map[string]map[int64]float64{R, W, T} {
		for k := range m {
			keys[k] = true
		}
	}
	nan := math.NaN()
	get := func(m map[string]map[int64]float64, k string, b int64, scale float64) float64 {
		if v, ok := m[k][b]; ok {
			return v * scale
		}
		return nan
	}
	for k := range keys {
		sys, id := fpSplitKey(k)
		key := fingerprint.Key{Kind: f.Kind, System: sys, ID: id}
		for b := from; b < to; b++ {
			r, w := get(R, k, b, 1), get(W, k, b, 1)
			if f.T != "" {
				// Totals only: all of it in the "read" side for the size.
				r, w = get(T, k, b, 1), 0
			}
			if math.IsNaN(r) || math.IsNaN(w) {
				continue
			}
			rb, wb := get(RB, k, b, f.BScale), get(WB, k, b, f.BScale)
			mb := get(MB, k, b, f.MBScale)
			if math.IsNaN(mb) && !math.IsNaN(rb) && !math.IsNaN(wb) {
				mb = rb + wb
			}
			split := f.RB != "" && !math.IsNaN(rb) && !math.IsNaN(wb)
			rnd := get(RA, k, b, 0.01)
			un := nan
			if f.Unred != "" {
				u, d := get(UN, k, b, 1), get(RD, k, b, 1)
				if !math.IsNaN(u) && !math.IsNaN(d) && u+d > 0 {
					un = u / (u + d)
				}
			}
			blk := fingerprint.BlockOf(r, w, rb, wb, mb, split, rnd, un)
			if f.T != "" {
				blk[fingerprint.BWFrac] = nan // not known: reads and writes are not split
			}
			st.PutBlock(key, grp[k], b, blk)
		}
	}
	return int(to - from), nil
}
