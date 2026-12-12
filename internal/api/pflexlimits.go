package api

import (
	"context"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// PowerFlex per-SDC I/O limits on the VM page (docs/powerflex.md, "Volume
// limits per host"). The limits come from the hourly Volume answer
// (mappedSdcInfo limitIops / limitBwInMbps): no source call here. The
// peaks come from the per-volume metrics SANset already stores: 4
// query_range calls over the last hour, for all the VM's PowerFlex disks
// at once.

// pfNearRatio: a last-hour peak at or past this share of the limit is "near limit".
const pfNearRatio = 0.9

// PFDiskLimit is one PowerFlex disk of a VM with the limit its mapping
// puts on the VM's host, and the volume's last-hour peak against it.
type PFDiskLimit struct {
	NAA, System, Volume, SDC string
	// LimitIOPS, LimitMBps: 0 = unlimited, nil = not known (the gateway did not send it).
	LimitIOPS *int64 `json:",omitempty"`
	LimitMBps *int64 `json:",omitempty"`
	// PeakIOPS, PeakMBps: the volume's highest read + write in the last hour
	// (5-minute samples); nil = no samples.
	PeakIOPS *float64 `json:",omitempty"`
	PeakMBps *float64 `json:",omitempty"`
	// Hosts: SDCs the volume is mapped to. Exact: one, so the volume's
	// numbers are this host's own; with more they add every host's I/O and
	// the host's share is not stored.
	Hosts int
	Exact bool
	// Near: this host's last-hour peak IOPS or MB/s reached 90% of its limit
	// (only when Exact: a total over several hosts never raises it).
	Near bool
	Note string `json:",omitempty"`
}

// PFLimits is the answer of GET /api/vms/{vc}/{name}/pflexlimits.
type PFLimits struct {
	Host  string
	Disks []PFDiskLimit
}

func (s *Server) vmPflexLimits(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	d, err := s.vmDetail(t, r.PathValue("vc"), r.PathValue("name"))
	if err != nil || d == nil {
		return nil, err
	}
	out := &PFLimits{Host: d.Host, Disks: []PFDiskLimit{}}
	if d.Host == "" {
		return out, nil
	}
	naas := append([]string{}, d.RDMs...)
	if d.DatastoreNAA != "" {
		naas = append(naas, d.DatastoreNAA)
	}
	for _, ds := range d.Datastores {
		naas = append(naas, ds.NAAs...)
	}
	slices.Sort(naas)
	naas = slices.Compact(naas)
	lims, err := t.PFLimitsOnHost(r.Context(), d.VC, d.Host, naas)
	if err != nil || len(lims) == 0 {
		return out, err
	}
	var systems, vols []string
	for _, l := range lims {
		systems, vols = append(systems, l.System), append(vols, l.Volume)
	}
	iops, mbps := s.pfPeaks(r.Context(), systems, vols)
	for _, l := range lims {
		k := l.System + "\x00" + l.Volume
		out.Disks = append(out.Disks, pfDiskLimit(l, ptr(iops, k), ptr(mbps, k)))
	}
	return out, nil
}

// pfDiskLimit judges one mapping's limit against the volume's peaks.
func pfDiskLimit(l topology.PFLimit, iops, mbps *float64) PFDiskLimit {
	x := PFDiskLimit{NAA: l.NAA, System: l.System, Volume: l.Volume, SDC: l.SDC, LimitIOPS: l.IOPS, LimitMBps: l.MBps,
		PeakIOPS: iops, PeakMBps: mbps, Hosts: l.SDCs, Exact: l.SDCs == 1}
	near := func(peak *float64, lim *int64) bool {
		return peak != nil && lim != nil && *lim > 0 && *peak >= pfNearRatio*float64(*lim)
	}
	hit := near(iops, l.IOPS) || near(mbps, l.MBps)
	switch {
	case l.IOPS == nil && l.MBps == nil:
		x.Note = "limit not known: the gateway did not send it for this mapping"
	case !limited(l.IOPS) && !limited(l.MBps):
		x.Note = "no limit on this host"
	case iops == nil && mbps == nil:
		x.Note = "no volume numbers in the last hour"
	case x.Exact:
		x.Near = hit
	case hit:
		x.Note = "the peak is the volume's total over its hosts; this host's own share is not stored"
	default:
		x.Note = "the volume's total over its hosts stays under 90% of this host's limit"
	}
	return x
}

func limited(v *int64) bool { return v != nil && *v > 0 }

// pfPeaks is each volume's highest read + write IOPS and MB/s over the
// last hour, keyed system\x00volume. Read and write are added per
// timestamp in Go (as instantAdd does), so a side with no sample only
// lowers the peak: never a false "near limit".
func (s *Server) pfPeaks(ctx context.Context, systems, vols []string) (iops, mbps map[string]float64) {
	iops, mbps = map[string]float64{}, map[string]float64{}
	if s.Metrics == nil || len(vols) == 0 {
		return
	}
	slices.Sort(systems)
	slices.Sort(vols)
	sel := "{system=~" + metricRE(slices.Compact(systems)) + ",volume=~" + metricRE(slices.Compact(vols)) + "}"
	end := evalAt(ctx)
	start := end.Add(-time.Hour)
	peak := func(scale float64, out map[string]float64, names ...string) {
		sum := map[string]map[float64]float64{}
		for _, n := range names {
			ser, err := s.Metrics.QueryRange(ctx, "max by (system, volume) ("+n+sel+")", start, end, 5*time.Minute)
			if err != nil {
				continue
			}
			for _, x := range ser {
				k := x.Labels["system"] + "\x00" + x.Labels["volume"]
				if sum[k] == nil {
					sum[k] = map[float64]float64{}
				}
				for _, p := range x.Points {
					if !math.IsNaN(p[1]) {
						sum[k][p[0]] += p[1]
					}
				}
			}
		}
		for k, at := range sum {
			if len(at) == 0 {
				continue
			}
			m := math.Inf(-1)
			for _, v := range at {
				m = max(m, v)
			}
			out[k] = m * scale
		}
	}
	peak(1, iops, "sanset_powerflex_volume_read_iops", "sanset_powerflex_volume_write_iops")
	peak(1.0/1048576, mbps, "sanset_powerflex_volume_read_bytes_per_second", "sanset_powerflex_volume_write_bytes_per_second")
	return
}

// pfLimitText says a mapping's limit in words: "5,000 IOPS / 200 MB/s",
// "unlimited", "not known" (fields absent), or a mix.
func pfLimitText(iops, mbps *int64) string {
	if iops == nil && mbps == nil {
		return "not known"
	}
	if !limited(iops) && !limited(mbps) && iops != nil && mbps != nil {
		return "unlimited"
	}
	one := func(v *int64, unit string) string {
		switch {
		case v == nil:
			return unit + " not known"
		case *v == 0:
			return unit + " unlimited"
		}
		return groupDigits(*v) + " " + unit
	}
	return one(iops, "IOPS") + " / " + one(mbps, "MB/s")
}

// groupDigits writes n with thousands commas (5000 -> "5,000").
func groupDigits(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if neg {
		s = "-" + s
	}
	return s
}

// pfLimitCell is the "Limit on this SDC" cell of the volume page's SDC
// table; warn when the volume has this one SDC only and its last-hour peak
// reached 90% of the limit.
func pfLimitCell(m map[string]any, sdcs int, iops, mbps *float64) ObjCell {
	opt := func(k string) *int64 {
		if v := rowInt(m, k); v >= 0 {
			return &v
		}
		return nil
	}
	li, lm := opt("limit_iops"), opt("limit_mbps")
	c := cText(pfLimitText(li, lm))
	x := pfDiskLimit(topology.PFLimit{IOPS: li, MBps: lm, SDCs: sdcs}, iops, mbps)
	if x.Near {
		c.Tone, c.Hint = "warn", "near limit: the last-hour peak reached 90% of this limit"
	} else if x.Note != "" {
		c.Hint = x.Note
	}
	return c
}
