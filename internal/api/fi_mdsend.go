package api

import (
	"context"
	"fmt"

	"github.com/peleg2312/sanset/internal/topology"
)

// fiMDSEnd fills the MDS end of each FI step of a VM's or host's path
// (HopHealth.FIs): the busiest MDS port the lane's uplinks (or its SAN
// port-channel) land on, 15-minute average, and CRC errors there in the
// last hour. UCS Central 2.0 and later keeps no port counters, so without
// this the path card of an FI at 92% never turned amber or red while the FI
// page and Why-is-it-slow (both read the MDS end) said "busy".
func (s *Server) fiMDSEnd(ctx context.Context, fis []FIHealth, try func(string, func(map[string]string) string) map[string]float64) {
	if len(fis) == 0 || s.Snaps == nil {
		return
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return
	}
	defer ref.Release()
	land := fiLanding(ctx, ref.Snap, fis)
	ports := map[[2]string]bool{}
	for _, ks := range land {
		for _, k := range ks {
			ports[k] = true
		}
	}
	if len(ports) == 0 {
		return
	}
	var sws, pts []string
	for k := range ports {
		sws, pts = append(sws, k[0]), append(pts, k[1])
	}
	sel := fmt.Sprintf("{instance=~%s,port=~%s}", metricRE(uniq(sws)), metricRE(uniq(pts)))
	key := func(l map[string]string) string { return l["instance"] + "/" + l["port"] }
	var util, crc map[string]float64
	parallel(
		func() {
			util = try("max by (instance, port) (avg_over_time(sanset_mds_port_utilization_ratio"+sel+"[15m]))", key)
		},
		func() {
			crc = try("max by (instance, port) ("+counterInc("sanset_mds_port_crc_errors_total", sel, "1h")+")", key)
		},
	)
	for i := range fis {
		h := &fis[i]
		for _, k := range land[h.Domain+"/"+h.Side] {
			id := k[0] + "/" + k[1]
			if v, ok := util[id]; ok && (h.MDSUtil == nil || v > *h.MDSUtil) {
				h.MDSUtil = &v
			}
			if v, ok := crc[id]; ok {
				if h.MDSErrors == nil {
					h.MDSErrors = new(float64)
				}
				*h.MDSErrors += v
			}
		}
	}
}

// fiLanding: per "domain/side", the MDS ports the lane's uplinks or
// port-channel land on (the same rule as the diagnosis, diagnose_fi.go).
func fiLanding(ctx context.Context, t *topology.Snapshot, fis []FIHealth) map[string][][2]string {
	out := map[string][][2]string{}
	for _, h := range fis {
		p, err := t.FIDetail(ctx, h.Domain, h.Side)
		if err != nil {
			continue
		}
		mine := map[string]bool{}
		for _, u := range h.Uplinks {
			mine[u] = true
		}
		id := h.Domain + "/" + h.Side
		seen := map[[2]string]bool{}
		add := func(sw, port string) {
			k := [2]string{sw, port}
			if sw == "" || seen[k] {
				return
			}
			seen[k] = true
			out[id] = append(out[id], k)
		}
		for _, u := range p.Uplinks {
			if mine[u.Port] {
				add(u.Switch, u.SwitchPort)
			}
		}
		for _, pc := range p.PortChannels {
			if pc.ID == h.PortChannel {
				add(pc.Switch, pc.SwitchPort)
			}
		}
	}
	return out
}
