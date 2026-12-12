package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// LunQoS is GET /api/luns/{naa}/netapp-qos: the LUN page's QoS card and its
// misaligned writes, for a NetApp LUN. The policy is the one on the LUN, else
// the one on its volume (Harvest qos_workload_labels, read at page time as
// the volume page does); use is the LUN's (or the volume's) IOPS and MB/s now
// against the policy's max. Misaligned is lun_write_partial_blocks: the share
// of writes that are not 4 KB aligned, now and its 7-day median.
type LunQoS struct {
	Cluster, SVM, Volume, LUN string
	Policy                    string `json:",omitempty"`
	On                        string `json:",omitempty"` // lun | volume ("" without a policy)
	MaxText                   string `json:",omitempty"` // the max as ONTAP states it
	MaxIOPS, MaxMBs           float64
	IOPS, MBps                *float64 // of what the policy sits on, 15 minutes
	UsePct                    *float64 // the higher of IOPS and MB/s against the max
	Throttle                  *float64 // ms each I/O of the volume waits in QoS (qos_detail throttle)
	Misaligned                *float64 // % of writes not 4 KB aligned, 15 minutes
	MisalignedNormal          *float64 // its 7-day median
	MisalignedWarn            float64
	MisalignedBad             float64
}

func (s *Server) lunQoS(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	ctx := r.Context()
	naa := strings.ToLower(r.PathValue("naa"))
	m, err := t.NetAppLUNs(ctx, []string{naa})
	if err != nil {
		return nil, err
	}
	l := m[naa]
	if l == nil {
		return nil, errObjNotFound
	}
	out := &LunQoS{Cluster: l.Cluster, SVM: l.SVM, Volume: l.Volume, LUN: l.LUN, MisalignedWarn: partialWarn, MisalignedBad: partialBad}
	if s.Metrics == nil {
		return out, nil
	}
	s.loadLunQoS(ctx, out)
	return out, nil
}

func (s *Server) loadLunQoS(ctx context.Context, out *LunQoS) {
	qos := s.readQoS(ctx, out.Cluster, out.SVM, out.Volume)
	if pg, ok := qos.LUN[out.LUN]; ok {
		out.Policy, out.On = pg, "lun"
	} else if qos.Volume != "" {
		out.Policy, out.On = qos.Volume, "volume"
	}
	if out.Policy != "" {
		p := qos.Policies[out.Policy]
		out.MaxText, out.MaxIOPS, out.MaxMBs = p.MaxText, p.MaxIOPS, p.MaxMBs
	}
	ls := naLUNSel([]string{out.Cluster}, []string{out.Volume}, []string{out.LUN})
	vs := naExactSel(out.Cluster, out.SVM, "volume="+pql(out.Volume))
	one := func(q string) *float64 {
		v, _ := s.instant(ctx, q, func(map[string]string) string { return "" })
		if x, ok := v[""]; ok {
			return &x
		}
		return nil
	}
	by := "max by (" + naLUNBy + ") "
	fns := []func(){
		func() {
			out.Misaligned = one("max(" + by + "(avg_over_time(lun_write_partial_blocks" + ls + "[15m])))")
		},
		func() {
			out.MisalignedNormal = one("max(" + by + "(quantile_over_time(0.5, lun_write_partial_blocks" + ls + "[7d])))")
		},
	}
	// MB/s: read and write bytes each read on their own and added here, so the
	// answer is the series' own unit (bytes/s) whatever lays over it.
	var rdB, wrB *float64
	switch out.On {
	case "lun":
		fns = append(fns,
			func() {
				out.IOPS = one("max(" + by + naOps(func(m string) string { return "avg_over_time(" + m + ls + "[15m])" }) + ")")
			},
			func() { rdB = one("max(" + by + "(avg_over_time(lun_read_data" + ls + "[15m])))") },
			func() { wrB = one("max(" + by + "(avg_over_time(lun_write_data" + ls + "[15m])))") })
	case "volume":
		fns = append(fns,
			func() { out.IOPS = one("max(avg_over_time(volume_total_ops" + vs + "[15m]))") },
			func() { rdB = one("max(avg_over_time(volume_read_data" + vs + "[15m]))") },
			func() { wrB = one("max(avg_over_time(volume_write_data" + vs + "[15m]))") })
	}
	if out.On != "" {
		fns = append(fns, func() {
			out.Throttle = one(`max(avg_over_time({__name__=~"qos_detail_resource_latency|qos_detail_volume_resource_latency",resource=~"(?i)throttle",cluster=` + pql(out.Cluster) + `,volume=` + pql(out.Volume) + `}[15m])) / 1000`)
		})
	}
	parallel(fns...)
	if rdB != nil || wrB != nil {
		var mb float64
		for _, v := range []*float64{rdB, wrB} {
			if v != nil {
				mb += *v
			}
		}
		mb /= 1 << 20
		out.MBps = &mb
	}
	out.UsePct = qosUsePct(out.IOPS, out.MBps, out.MaxIOPS, out.MaxMBs)
}

// qosUsePct is the higher of IOPS/max IOPS and MB/s/max MB/s, %.
func qosUsePct(iops, mbps *float64, maxIOPS, maxMBs float64) *float64 {
	var best *float64
	for _, x := range []struct {
		v   *float64
		max float64
	}{{iops, maxIOPS}, {mbps, maxMBs}} {
		if x.v != nil && x.max > 0 {
			p := *x.v / x.max * 100
			if best == nil || p > *best {
				best = &p
			}
		}
	}
	return best
}
