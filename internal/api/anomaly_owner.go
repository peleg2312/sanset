package api

// Seasonal anomalies, two more views (docs/anomaly.md):
//
//   - Off normal by owner: the objects off normal now (Insights' full list)
//     counted per owner, the owner named by the capacity owner rule
//     (breakdown.go): a storage group's owner, a PowerFlex volume's owner;
//     a NetApp volume (not in the capacity breakdown) is owned by its SVM.
//   - The device page's latency chart: its storage group's (or PowerFlex or
//     NetApp volume's) write and read latency with the stored hour-of-week
//     normal and band, the same as the VM chart. Four small range reads.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// OwnerOff is one owner with objects off normal now.
type OwnerOff struct {
	Owner, By string         // By: name (a rule matched) | use (who uses it) | svm (NetApp) | none
	Off       int            // objects off normal
	Seasonal  int            // of them judged by their hour-of-week normal
	Kinds     map[string]int // sg | pflex | ontap
	Worst     OffNormal      // the furthest from its normal
}

// ownerOffMax is how many owners /api/insights sends (ByOwnerTotal counts all).
const ownerOffMax = 15

// worseOff says whether a is further off normal than b: higher ratio, then
// higher latency (an object without a normal has ratio 0).
func worseOff(a, b OffNormal) bool {
	if a.Ratio != b.Ratio {
		return a.Ratio > b.Ratio
	}
	return a.NowMs > b.NowMs
}

// offByOwner counts off-normal objects per owner, most first.
func offByOwner(off []OffNormal, owner func(OffNormal) (string, string)) ([]OwnerOff, int) {
	m := map[string]*OwnerOff{}
	for _, o := range off {
		name, by := owner(o)
		r := m[name]
		if r == nil {
			r = &OwnerOff{Owner: name, By: by, Kinds: map[string]int{}, Worst: o}
			m[name] = r
		} else if worseOff(o, r.Worst) {
			r.Worst = o
		}
		r.Off++
		r.Kinds[o.Kind]++
		if o.Seasonal {
			r.Seasonal++
		}
	}
	out := make([]OwnerOff, 0, len(m))
	for _, r := range m {
		out = append(out, *r)
	}
	slices.SortFunc(out, func(a, b OwnerOff) int {
		if c := cmp.Compare(b.Off, a.Off); c != 0 {
			return c
		}
		if worseOff(a.Worst, b.Worst) {
			return -1
		}
		if worseOff(b.Worst, a.Worst) {
			return 1
		}
		return cmp.Compare(a.Owner, b.Owner)
	})
	return out[:min(len(out), ownerOffMax)], len(out)
}

// objOwner names the owner of an off-normal object from the capacity
// breakdown (cached per snapshot). Without it, the owner rules alone.
func (s *Server) objOwner(t *topology.Snapshot) func(OffNormal) (string, string) {
	cr := compileOwners(s.owners())
	groups := map[string][2]string{}
	var vols map[string][2]string
	if b, err := s.breakdown(t); err == nil {
		for _, g := range b.groups {
			if g.Platform == "powermax" {
				groups[g.Array+"\x00"+g.Group] = [2]string{g.Owner, g.OwnerBy}
			}
		}
		vols = b.volOwner
	}
	return func(o OffNormal) (string, string) {
		k := o.System + "\x00" + o.ID
		switch o.Kind {
		case "sg":
			if v, ok := groups[k]; ok {
				return v[0], v[1]
			}
			return ownerOf(cr, &topology.Holding{Platform: "powermax", Groups: []string{o.ID}})
		case "pflex":
			if v, ok := vols[k]; ok {
				return v[0], v[1]
			}
		case "ontap":
			svm, _, _ := strings.Cut(o.ID, "/")
			return o.System + " / " + svm, "svm"
		}
		return "Unknown", "none"
	}
}

// latObj is the storage object whose latency a device page charts.
type latObj struct {
	Kind, Label, System, ID string
	write, read             string // PromQL, in ms
	// lun: the LUN's own numbers (NetApp LUN, PowerMax device). The stored
	// normal band is per storage object (kind/system/id), so it is left out.
	lun bool
}

// deviceOwnObj is a PowerMax device's own latency (the per-device pull,
// unisphere.device_metrics), for when it has numbers.
func deviceOwnObj(d *topology.LUNDetail) (latObj, bool) {
	if d.PowerMax == nil || d.PowerMax.Device == "" {
		return latObj{}, false
	}
	q := strconv.Quote
	a, dev := d.PowerMax.Array, d.PowerMax.Device
	sel := fmt.Sprintf("{array=%s,device=%s}", q(a), q(dev))
	return latObj{"pmdev", "PowerMax device", a, dev,
		"max(sanset_powermax_device_write_response_time" + sel + ")",
		"max(sanset_powermax_device_read_response_time" + sel + ")", true}, true
}

// deviceLatObj picks the object a device's latency is measured on: its
// (first) PowerMax storage group, its PowerFlex volume or its NetApp volume.
func deviceLatObj(d *topology.LUNDetail) (latObj, bool) {
	q := strconv.Quote
	switch {
	case d.PowerMax != nil && len(d.PowerMax.StorageGroups) > 0:
		a, g := d.PowerMax.Array, d.PowerMax.StorageGroups[0]
		sel := fmt.Sprintf("{array=%s,id=%s}", q(a), q(g))
		return latObj{"sg", "Storage group", a, g,
			"max(sanset_powermax_storage_group_write_response_time" + sel + ")",
			"max(sanset_powermax_storage_group_read_response_time" + sel + ")", false}, true
	case d.PowerFlex != nil:
		sys, v := d.PowerFlex.System, d.PowerFlex.Name
		sel := fmt.Sprintf("{system=%s,volume=%s}", q(sys), q(v))
		return latObj{"pflex", "PowerFlex volume", sys, v,
			"max(sanset_powerflex_volume_write_latency_ms" + sel + ")",
			"max(sanset_powerflex_volume_read_latency_ms" + sel + ")", false}, true
	case d.NetApp != nil:
		n := d.NetApp
		if n.LUN != "" {
			// This LUN's own numbers (Harvest reports microseconds).
			sel := fmt.Sprintf("{cluster=%s,svm=%s,volume=%s,lun=%s}", q(n.Cluster), q(n.SVM), q(n.Volume), q(n.LUN))
			return latObj{"ontaplun", "NetApp LUN", n.Cluster, n.SVM + "/" + n.Volume + "/" + n.LUN,
				"max" + latAlt("lun_avg_write_latency", func(m string) string { return m + sel }) + " * 0.001",
				"max" + latAlt("lun_avg_read_latency", func(m string) string { return m + sel }) + " * 0.001", true}, true
		}
		sel := fmt.Sprintf("{cluster=%s,svm=%s,volume=%s}", q(n.Cluster), q(n.SVM), q(n.Volume))
		// Harvest reports microseconds; the volume's slowest LUN, as Insights.
		return latObj{"ontap", "NetApp volume", n.Cluster, n.SVM + "/" + n.Volume,
			"max" + latAlt("lun_avg_write_latency", func(m string) string { return m + sel }) + " * 0.001",
			"max" + latAlt("lun_avg_read_latency", func(m string) string { return m + sel }) + " * 0.001", false}, true
	}
	return latObj{}, false
}

// objLatency serves GET /api/luns/{naa}/latency?range=6h: the device's
// storage object's latency with its normal band. A device with no such
// object answers with no series.
func (s *Server) objLatency(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errMetricsOff)
		return
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	d, err := ref.Snap.LUN(r.Context(), r.PathValue("naa"))
	ref.Release()
	if err != nil {
		writeErr(w, http.StatusNotFound, errors.New("not found"))
		return
	}
	rng := rangeParam(r.URL.Query().Get("range"))
	step := max(rng/300, 5*time.Minute).Truncate(time.Minute)
	o, ok := deviceLatObj(d)
	end := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	// A PowerMax device with numbers of its own charts those, not its group.
	if dev, dok := deviceOwnObj(d); dok {
		if ser, err := s.Metrics.QueryRange(ctx, "count(last_over_time("+strings.TrimPrefix(strings.TrimSuffix(dev.write, ")"), "max(")+"[30m]))", end, end, time.Minute); err == nil && len(ser) > 0 {
			o, ok = dev, true
		}
	}
	resp := map[string]any{"Range": rng.String(), "Step": step.String(), "Series": map[string][]Series{}}
	if !ok {
		writeJSON(w, resp)
		return
	}
	resp["Kind"], resp["Label"], resp["System"], resp["ID"] = o.Kind, o.Label, o.System, o.ID
	qs := []string{o.write, o.read}
	sel := fmt.Sprintf("{kind=%s,system=%s,id=%s}", strconv.Quote(o.Kind), strconv.Quote(o.System), strconv.Quote(o.ID))
	if !o.lun {
		for _, m := range []string{NormalMetric, NormalStdMetric} {
			qs = append(qs, "max("+m+sel+")")
		}
	}
	res := make([][]Series, len(qs))
	errs := make([]error, len(qs))
	loads := make([]func(), len(qs))
	for i, q := range qs {
		loads[i] = func() { res[i], errs[i] = s.Metrics.QueryRange(ctx, q, end.Add(-rng), end, step) }
	}
	parallel(loads...)
	if errs[0] != nil {
		writeErr(w, http.StatusBadGateway, errs[0])
		return
	}
	out := map[string][]Series{"write": res[0], "read": res[1]} // read and the normal are optional
	if len(res) < 4 {
		// a LUN's own numbers: no stored band
	} else if band := normalBand(res[2], res[3], lim()); band != nil {
		out["normal"], out["band_high"] = band[:1], band[1:]
	}
	resp["Series"] = out
	writeJSON(w, resp)
}
