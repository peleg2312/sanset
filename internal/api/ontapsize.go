package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/sources/ontap"
)

// NetApp volume right-sizing (Reclaim page, NetApp tab). For every ONTAP
// volume that holds LUNs, Harvest's default Rest Volume and Lun templates give
// what the volume must hold:
//
//	LUNs        sum of lun_size in the volume
//	reserve     volume_snapshot_reserve_percent (share of the volume kept for snapshots)
//	snapshots   volume_snapshots_size_used, highest of the last 7 days
//	overwrite   volume_overwrite_reserve_total (fractional reserve on thick LUNs)
//
// need  = max((LUNs + overwrite) / (1 - reserve), LUNs + overwrite + snapshots)
// The volume's snapshot reserve % is kept as it is: the size is worked out
// around it, and SANset never suggests lowering it.
// right = need + 10%, rounded up to a GiB (NetApp: keep a LUN 5-10% smaller than
// its volume). Too small: the volume is under need + 5%. Too big: it is over
// right by at least 10% of its size and 10 GiB. docs/capacity.md.
const (
	naRoomPct    = 0.10     // room on top of need in the right size
	naTightPct   = 0.05     // under need + this is too small
	naShrinkPct  = 0.10     // too big only when the excess is this share of the volume...
	naShrinkMin  = 10 << 30 // ...and at least this much
	naSnapWindow = "7d"     // snapshot space: the week's high, not one moment
)

// NetAppVol is one ONTAP volume with LUNs whose size does not fit them.
type NetAppVol struct {
	Cluster, SVM, Volume, Aggr string
	LUNs                       int
	LUNBytes, WrittenBytes     float64 // provisioned and written (lun_size_used)
	SizeBytes                  float64 // volume size now
	ReservePct                 float64 // snapshot reserve %
	SnapBytes                  float64 // snapshot space used, week's high
	OverwriteBytes             float64
	NeedBytes, RightBytes      float64
	Dir                        string  // "shrink" or "grow"
	Change                     float64 // bytes to give back or to add
	AutosizeMode, SnapPolicy   string
	AutosizeMax                float64
	Autosize                   bool   // grow: autosize already reaches the right size
	Why                        string // the reason, one short line
	Detail                     string // the sum behind the right size
}

type naSizing struct {
	Checked, Fine int // volumes with LUNs, and those sized right
	Shrink, Grow  struct {
		Count int
		Bytes float64
	}
	GrowAuto int // too small, but autosize covers it
	// Unsure: looks too big, but Harvest gave no snapshot use, snapshot
	// reserve or volume type for it, so no shrink is suggested.
	Unsure int
	Rows   []NetAppVol
	Errors []string
}

type naSizingResp struct {
	Checked, Fine int
	Shrink, Grow  struct {
		Count int
		Bytes float64
	}
	GrowAuto int
	Unsure   int
	Rows     []NetAppVol
	Total    int
	Errors   []string
}

// netappSizing answers /api/reclaim/netapp?dir=shrink|grow&q=&offset=&limit=.
func (s *Server) netappSizing(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	all, err := s.naCache.get("", func() (*naSizing, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.loadNetAppSizing(ctx)
	})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	q := r.URL.Query()
	dir, text := q.Get("dir"), strings.ToLower(strings.TrimSpace(q.Get("q")))
	p := page(r)
	out := &naSizingResp{Checked: all.Checked, Fine: all.Fine, Shrink: all.Shrink, Grow: all.Grow, GrowAuto: all.GrowAuto, Unsure: all.Unsure, Rows: []NetAppVol{}, Errors: all.Errors}
	for _, v := range all.Rows {
		if dir != "" && v.Dir != dir {
			continue
		}
		if text != "" && !strings.Contains(strings.ToLower(v.Cluster+" "+v.SVM+" "+v.Volume+" "+v.Aggr), text) {
			continue
		}
		if out.Total >= p.Offset && len(out.Rows) < p.Limit {
			out.Rows = append(out.Rows, v)
		}
		out.Total++
	}
	writeJSON(w, out)
}

type naKey struct{ cluster, svm, volume string }

func naKeyOf(l map[string]string) naKey { return naKey{l["cluster"], l["svm"], l["volume"]} }

// loadNetAppSizing runs 9 instant queries (one per Harvest metric) and sums
// LUNs per volume in Go, so it costs the same with 100 or 30,000 LUNs.
func (s *Server) loadNetAppSizing(ctx context.Context) (*naSizing, error) {
	byVol := "max by (cluster, svm, vserver, volume) (last_over_time(%s[2h]))"
	// qtree and path too: a template without the lun label (path only) or
	// LUNs sharing a name in two qtrees would otherwise fold into one size.
	byLUN := "max by (cluster, svm, vserver, volume, qtree, lun, path) (last_over_time(%s[2h]))"
	type res struct {
		q   string
		out map[string]float64
	}
	lunKey := func(l map[string]string) string {
		l = ontap.LUNLabels(l) // the last part holds no \x00: the volume key is what is before it
		return l["cluster"] + "\x00" + l["svm"] + "\x00" + l["volume"] + "\x00" + l["qtree"] + "/" + l["lun"]
	}
	volKey := func(l map[string]string) string {
		l = ontap.LUNLabels(l) // svm from vserver on old ZAPI templates
		return l["cluster"] + "\x00" + l["svm"] + "\x00" + l["volume"]
	}
	var (
		mu       sync.Mutex
		errs     []string
		lunSize  = res{q: fmt.Sprintf(byLUN, "lun_size")}
		lunUsed  = res{q: fmt.Sprintf(byLUN, "lun_size_used")}
		volSize  = res{q: fmt.Sprintf(byVol, "volume_size")}
		reserve  = res{q: fmt.Sprintf(byVol, "volume_snapshot_reserve_percent")}
		snaps    = res{q: "max by (cluster, svm, vserver, volume) (max_over_time(volume_snapshots_size_used[" + naSnapWindow + "]))"}
		overw    = res{q: fmt.Sprintf(byVol, "volume_overwrite_reserve_total")}
		autoMax  = res{q: fmt.Sprintf(byVol, "volume_autosize_maximum_size")}
		labels   []Series
		labelErr error
	)
	run := func(r *res, key func(map[string]string) string) func() {
		return func() {
			m, err := s.instant(ctx, r.q, key)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, fmt.Sprintf("%s: %v", r.q, err))
				m = map[string]float64{}
			}
			r.out = m
		}
	}
	parallel(
		run(&lunSize, lunKey), run(&lunUsed, lunKey), run(&volSize, volKey), run(&reserve, volKey),
		run(&snaps, volKey), run(&overw, volKey), run(&autoMax, volKey),
		func() {
			now := time.Now()
			labels, labelErr = s.Metrics.QueryRange(ctx, "max by (cluster, svm, vserver, volume, aggr, type, autosize_mode, snapshot_policy) (last_over_time(volume_labels[2h]))", now, now, time.Minute)
		},
	)
	if lunSize.out == nil || volSize.out == nil {
		return nil, errors.New("no answer from VictoriaMetrics")
	}
	if len(lunSize.out) == 0 && len(errs) > 0 {
		return nil, errors.New(strings.Join(errs, "; "))
	}
	if labelErr != nil {
		errs = append(errs, "volume_labels: "+labelErr.Error())
	}
	type info struct{ aggr, typ, mode, policy string }
	meta := map[string]info{}
	for _, x := range labels {
		meta[volKey(x.Labels)] = info{x.Labels["aggr"], x.Labels["type"], x.Labels["autosize_mode"], x.Labels["snapshot_policy"]}
	}
	type sum struct {
		n          int
		size, used float64
	}
	vols := map[string]*sum{}
	for k, b := range lunSize.out {
		vk := k[:strings.LastIndexByte(k, 0)]
		v := vols[vk]
		if v == nil {
			v = &sum{}
			vols[vk] = v
		}
		v.n++
		v.size += b
		v.used += lunUsed.out[k]
	}
	out := &naSizing{Rows: []NetAppVol{}, Errors: errs}
	for vk, l := range vols {
		size, ok := volSize.out[vk]
		if !ok || size <= 0 || l.size <= 0 {
			continue // Harvest has the LUNs but not their volume yet
		}
		m := meta[vk]
		if m.typ == "dp" || m.typ == "ls" {
			continue // a SnapMirror destination follows its source's size
		}
		parts := strings.SplitN(vk, "\x00", 3)
		v := NetAppVol{Cluster: parts[0], SVM: parts[1], Volume: parts[2], Aggr: m.aggr, LUNs: l.n,
			LUNBytes: l.size, WrittenBytes: l.used, SizeBytes: size, ReservePct: reserve.out[vk],
			SnapBytes: snaps.out[vk], OverwriteBytes: overw.out[vk], AutosizeMode: m.mode, SnapPolicy: m.policy, AutosizeMax: autoMax.out[vk]}
		out.Checked++
		if !sizeVolume(&v) {
			out.Fine++
			continue
		}
		if v.Dir == "shrink" {
			_, hasSnap := snaps.out[vk]
			_, hasRes := reserve.out[vk]
			_, hasMeta := meta[vk]
			if len(shrinkGaps(hasSnap, hasRes, hasMeta)) > 0 {
				out.Unsure++
				continue
			}
			out.Shrink.Count++
			out.Shrink.Bytes += v.Change
		} else {
			out.Grow.Count++
			out.Grow.Bytes += v.Change
			if v.Autosize {
				out.GrowAuto++
			}
		}
		out.Rows = append(out.Rows, v)
	}
	// Risks first (not covered by autosize, biggest gap), then the biggest wins.
	sort.Slice(out.Rows, func(i, j int) bool {
		a, b := out.Rows[i], out.Rows[j]
		ra, rb := naRank(a), naRank(b)
		if ra != rb {
			return ra < rb
		}
		if a.Change != b.Change {
			return a.Change > b.Change
		}
		return a.Cluster+a.SVM+a.Volume < b.Cluster+b.SVM+b.Volume
	})
	return out, nil
}

func naRank(v NetAppVol) int {
	switch {
	case v.Dir == "grow" && !v.Autosize:
		return 0
	case v.Dir == "grow":
		return 1
	}
	return 2
}

const gib = 1 << 30

// shrinkGaps names what a shrink needs that Harvest did not give for the
// volume. A missing series reads as 0, so the volume looks emptier than it
// is (or a SnapMirror destination looks like a normal volume): shrinking it
// could leave snapshots no room and take space-reserved LUNs offline.
func shrinkGaps(snap, reserve, labels bool) []string {
	var out []string
	if !snap {
		out = append(out, "snapshot use")
	}
	if !reserve {
		out = append(out, "snapshot reserve")
	}
	if !labels {
		out = append(out, "volume type")
	}
	return out
}

// sizeVolume fills Need, Right, Dir, Change and Why. It reports false when
// the volume fits its LUNs.
func sizeVolume(v *NetAppVol) bool {
	p := math.Min(math.Max(v.ReservePct, 0), 90) / 100
	base := v.LUNBytes + v.OverwriteBytes
	v.NeedBytes = math.Max(base/(1-p), base+v.SnapBytes)
	v.RightBytes = math.Ceil(v.NeedBytes*(1+naRoomPct)/gib) * gib
	reserveBytes := v.SizeBytes * p
	what := fmt.Sprintf("%d LUN%s %s", v.LUNs, plural(v.LUNs), gibText(v.LUNBytes))
	if v.ReservePct > 0 {
		what += fmt.Sprintf(" + snapshot reserve %.0f%%", v.ReservePct)
	}
	if v.SnapBytes > reserveBytes {
		what += " + snapshots " + gibText(v.SnapBytes)
	}
	if v.OverwriteBytes > 0 {
		what += " + overwrite reserve " + gibText(v.OverwriteBytes)
	}
	v.Detail = what + " = " + gibText(v.NeedBytes) + ", + 10% room = " + gibText(v.RightBytes)
	switch {
	case v.SizeBytes < v.NeedBytes*(1+naTightPct):
		v.Dir, v.Change = "grow", v.RightBytes-v.SizeBytes
		switch {
		case v.SizeBytes < base && v.OverwriteBytes == 0:
			v.Why = "Thin LUNs add up to more than the volume"
		case v.SizeBytes < base:
			v.Why = "LUNs and their overwrite reserve add up to more than the volume"
		case v.SnapBytes > reserveBytes && v.SizeBytes < v.NeedBytes:
			if v.ReservePct > 0 {
				v.Why = fmt.Sprintf("Snapshots (%s) spill past the %.0f%% reserve into LUN space", gibText(v.SnapBytes), v.ReservePct)
			} else {
				v.Why = "Snapshots (" + gibText(v.SnapBytes) + ") take LUN space: no snapshot reserve"
			}
		case v.OverwriteBytes > 0:
			v.Why = "Thick LUNs with fractional reserve leave under 5% free"
		default:
			v.Why = "Under 5% free once the LUNs are full"
		}
		auto := strings.HasPrefix(v.AutosizeMode, "grow")
		if auto && v.AutosizeMax >= v.RightBytes {
			v.Autosize = true
			v.Why += "; autosize can grow it to " + gibText(v.AutosizeMax)
		} else if auto && v.AutosizeMax > v.SizeBytes {
			v.Why += "; autosize stops at " + gibText(v.AutosizeMax)
		}
	case v.SizeBytes-v.RightBytes >= math.Max(naShrinkPct*v.SizeBytes, naShrinkMin):
		v.Dir, v.Change = "shrink", v.SizeBytes-v.RightBytes
		v.Why = fmt.Sprintf("LUNs fill %.0f%% of the volume", 100*v.LUNBytes/v.SizeBytes)
		if v.ReservePct > 0 { // the reserve % is the owner's choice: size around it, never suggest lowering it
			v.Why += fmt.Sprintf(", snapshot reserve %.0f%% kept", v.ReservePct)
		} else if v.SnapBytes > 0 {
			v.Why += ", snapshots " + gibText(v.SnapBytes)
		}
	default:
		return false
	}
	return true
}

// gibText writes binary GB/TB, like the UI's bytes().
func gibText(b float64) string {
	if b >= 1<<40 {
		return fmt.Sprintf("%.1f TB", b/(1<<40))
	}
	return fmt.Sprintf("%.0f GB", b/gib)
}
