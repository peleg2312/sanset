package api

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// FI SAN port-channel members down, from the MDS side: the switch reports
// each port's state every 5 minutes (sanset_mds_port_up), UCS Central only in
// its hourly inventory. A member that went down shows here within a cycle,
// with the time it was last seen up.

// fiMDSDown fills MDSDown for each FI from the MDS ends of its uplinks; when
// UCS has not reported any uplink down yet, those members count as Down too.
func (s *Server) fiMDSDown(ctx context.Context, hs []*FIHealth) {
	var sws, ports []string
	for _, h := range hs {
		for _, e := range h.mdsEnds {
			if sw, pt, ok := strings.Cut(e, " "); ok {
				sws, ports = append(sws, sw), append(ports, pt)
			}
		}
	}
	if len(sws) == 0 || s.Metrics == nil {
		return
	}
	sel := fmt.Sprintf("{instance=~%s,port=~%s}", metricRE(uniq(sws)), metricRE(uniq(ports)))
	key := func(l map[string]string) string { return l["instance"] + " " + l["port"] }
	up, err := s.instant(ctx, "min by (instance, port) (last_over_time(sanset_mds_port_up"+sel+"[15m]))", key)
	if err != nil {
		return
	}
	var down []string
	for k, v := range up {
		if v < 1 {
			down = append(down, k)
		}
	}
	if len(down) == 0 {
		return
	}
	since := s.portDownSince(ctx, down)
	for _, h := range hs {
		h.MDSDown = mdsDownText(h.mdsEnds, up, since)
		if len(h.Down) == 0 && len(h.MDSDown) > 0 {
			h.Down = append(h.Down, h.MDSDown...)
		}
	}
}

// portDownSince is, for each "switch port" down now, the first sample of the
// last 24 hours after it was last up (5-minute steps); missing when it was
// down the whole day.
func (s *Server) portDownSince(ctx context.Context, down []string) map[string]time.Time {
	var sws, ports []string
	for _, d := range down {
		sw, pt, _ := strings.Cut(d, " ")
		sws, ports = append(sws, sw), append(ports, pt)
	}
	end := evalAt(ctx)
	ser, err := s.Metrics.QueryRange(ctx, fmt.Sprintf("min by (instance, port) (sanset_mds_port_up{instance=~%s,port=~%s})", metricRE(uniq(sws)), metricRE(uniq(ports))),
		end.Add(-24*time.Hour), end, 5*time.Minute)
	if err != nil {
		return nil
	}
	out := map[string]time.Time{}
	for _, x := range ser {
		if t, ok := downSince(x.Points); ok {
			out[x.Labels["instance"]+" "+x.Labels["port"]] = t
		}
	}
	return out
}

// downSince is the first point after the last one at 1 (up), when the
// series ends down.
func downSince(pts [][2]float64) (time.Time, bool) {
	if len(pts) == 0 || pts[len(pts)-1][1] >= 1 {
		return time.Time{}, false
	}
	for i := len(pts) - 1; i >= 0; i-- {
		if pts[i][1] >= 1 {
			if i+1 < len(pts) {
				return time.Unix(int64(pts[i+1][0]), 0), true
			}
			return time.Time{}, false
		}
	}
	return time.Time{}, false
}

// mdsDownText is "mds-a-02 fc1/28 down since 20:33" for each MDS end down.
func mdsDownText(ends []string, up map[string]float64, since map[string]time.Time) []string {
	var out []string
	for _, e := range ends {
		if v, ok := up[e]; !ok || v >= 1 {
			continue
		}
		t := e + " down (MDS)"
		if at, ok := since[e]; ok {
			t = e + " down since " + at.Local().Format("15:04") + " (MDS)"
		}
		out = append(out, t)
	}
	return out
}
