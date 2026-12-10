package api

import (
	"context"
	"fmt"
	mdssrc "github.com/peleg2312/sanset/internal/sources/mds"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// FI causes for Home (rootcause.go): a fabric interconnect whose uplinks are
// down (all, or some with the rest busy), busy, counting errors, or carrying
// a major or critical UCS fault. The same lines as the FI step of
// Why-is-it-slow (diagnose_fi.go), estate-wide in a handful of queries.

// fiBad is why one FI ("domain/side") is a cause, in a few words.
type fiBad map[string]string

// badFIs reads every FI's state (snapshot) and load, errors and faults
// (UCS counters, else the MDS port each uplink lands on).
func (s *Server) badFIs(ctx context.Context, t *topology.Snapshot) (fiBad, error) {
	ups, err := t.FIUplinkPorts(ctx)
	if err != nil || len(ups) == 0 {
		return nil, err
	}
	pk := func(l map[string]string) string { return l["instance"] + "/" + l["fi"] + "/" + l["port"] }
	fk := func(l map[string]string) string { return l["instance"] + "/" + l["fi"] }
	var sws, pts []string
	for _, u := range ups {
		if u.Switch != "" {
			sws, pts = append(sws, u.Switch), append(pts, u.SwitchPort)
		}
	}
	var rx, tx, speed, ers, mdsUtil map[string]float64
	faults := map[string]string{}
	var errs [6]error
	loads := []func(){
		func() {
			rx, errs[0] = s.instant(ctx, "max by (instance, fi, port) (rate(sanset_ucs_fc_port_rx_bytes_total[15m]))", pk)
		},
		func() {
			tx, errs[1] = s.instant(ctx, "max by (instance, fi, port) (rate(sanset_ucs_fc_port_tx_bytes_total[15m]))", pk)
		},
		func() {
			speed, errs[2] = s.instant(ctx, "max by (instance, fi, port) (last_over_time(sanset_ucs_fc_uplink_speed_gbps[1h]))", pk)
		},
		func() { ers, errs[3] = s.instant(ctx, fiErrInc(`instance!=""`, "instance, fi"), fk) },
		func() {
			_, errs[4] = s.instant(ctx, `max by (instance, fi, code, severity) (last_over_time(sanset_ucs_fault{severity=~"major|critical"}[15m]))`, func(l map[string]string) string {
				k := fk(l)
				if _, ok := faults[k]; !ok || l["code"] < faults[k] {
					faults[k] = l["severity"] + " fault " + l["code"]
				}
				return k + "/" + l["code"]
			})
		},
	}
	if len(sws) > 0 {
		sel := fmt.Sprintf("{instance=~%s,port=~%s}", metricRE(uniq(sws)), metricRE(uniq(pts)))
		loads = append(loads, func() {
			mdsUtil, errs[5] = s.instant(ctx, "max by (instance, port) (avg_over_time(sanset_mds_port_utilization_ratio"+sel+"[15m]))", two2("instance", "port"))
		})
	}
	parallel(loads...)
	type st struct {
		n, down int
		util    float64
	}
	fis := map[string]*st{}
	var order []string
	for _, u := range ups {
		k := u.Domain + "/" + u.Side
		f := fis[k]
		if f == nil {
			f = &st{}
			fis[k] = f
			order = append(order, k)
		}
		f.n++
		if !isUpState(u.State) {
			f.down++
			continue
		}
		id := k + "/" + u.Port
		if r, ok := rx[id]; ok && speed[id] > 0 {
			f.util = max(f.util, max(r, tx[id])/mdssrc.FCLineRateBytes(speed[id]))
		}
		if u.Switch != "" {
			f.util = max(f.util, mdsUtil[u.Switch+"/"+u.SwitchPort])
		}
	}
	sort.Strings(order)
	out := fiBad{}
	for _, k := range order {
		f := fis[k]
		switch {
		case f.n > 0 && f.down == f.n:
			out[k] = "every uplink down"
		case f.down > 0 && f.util*100 >= lim().PortWarn:
			out[k] = fmt.Sprintf("%d of %d uplinks down, the rest %.0f%% busy", f.down, f.n, f.util*100)
		case f.util*100 >= lim().PortBad:
			out[k] = fmt.Sprintf("uplinks %.0f%% busy", f.util*100)
		case ers[k] >= fiErrBad:
			out[k] = fmt.Sprintf("%.0f port errors in the last hour", ers[k])
		case faults[k] != "":
			out[k] = faults[k]
		}
	}
	for _, e := range errs {
		if e != nil {
			return out, e
		}
	}
	return out, nil
}

func two2(a, b string) func(map[string]string) string {
	return func(l map[string]string) string { return l[a] + "/" + l[b] }
}

func isUpState(s string) bool {
	s = strings.ToLower(s)
	return s == "up" || s == "link-up"
}
