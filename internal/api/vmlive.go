package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/peleg2312/sanset/internal/gameday"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/vcenter"
)

// VMLive is one VM's last 5 minutes at 20-second resolution, read live
// from its vCenter (a vcenter source) by the active collector. With
// ?check=1 only Covered is set: whether a vcenter source has the VM (no
// call to vCenter), so the VM page shows the panel only where it works.
type VMLive struct {
	Covered bool
	Source  string
	*vcenter.LiveVM
}

func (s *Server) vmLive(w http.ResponseWriter, r *http.Request) {
	q := url.Values{"vc": {r.PathValue("vc")}, "vm": {r.PathValue("name")}}
	if r.URL.Query().Get("window") == "1h" { // the VM chart's 1 h view at 20 s
		q.Set("window", "1h")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	// Covered first (no call to vCenter): a VM no vcenter source has is a
	// 404, not a failed read.
	var cov VMLive
	cq := url.Values{"vc": q["vc"], "vm": q["vm"], "check": {"1"}}
	if err := s.collectorGet(ctx, "/ondemand/vcenter/vm", cq, &cov); err != nil {
		cov = VMLive{} // no collector or an older one: no panel
	}
	if r.URL.Query().Get("check") != "" {
		writeJSON(w, cov)
		return
	}
	if !cov.Covered {
		writeErr(w, http.StatusNotFound, errors.New("no vcenter source reads this VM"))
		return
	}
	var lv vcenter.LiveVM
	if err := s.collectorGet(ctx, "/ondemand/vcenter/vm", q, &lv); err != nil {
		writeLiveErr(w, err)
		return
	}
	if s.gameOv != nil {
		overlayLive(s.gameOv, &lv) // a simulated game's practice view (the collector answers the real numbers)
	}
	writeJSON(w, VMLive{Covered: true, Source: lv.Source, LiveVM: &lv})
}

// overlayLive lays a simulated game's VM numbers over the 20 s samples the
// collector read from vCenter: each disk's latency, IOPS and KB/s and the
// VM's CPU, as the game's rules for the VM's 5-minute series set them.
func overlayLive(ov *gameday.Overlay, lv *vcenter.LiveVM) {
	lay := func(metric string, ts []time.Time, get func(i int) *float64) {
		if len(ts) == 0 {
			return
		}
		pts := make([][2]float64, 0, len(ts))
		idx := make([]int, 0, len(ts))
		for i, t := range ts {
			if v := get(i); v != nil {
				pts = append(pts, [2]float64{float64(t.Unix()), *v})
				idx = append(idx, i)
			}
		}
		if len(pts) == 0 {
			return
		}
		q := fmt.Sprintf("%s{vc=%q,vm=%q}", metric, lv.VC, lv.VM)
		l := map[string]string{"vc": lv.VC, "vm": lv.VM}
		out := ov.Apply(q, []metrics.Series{{Labels: l, Points: pts}}, ts[0], ts[len(ts)-1], 20*time.Second)
		if len(out) != 1 || len(out[0].Points) != len(pts) {
			return
		}
		for j, i := range idx {
			if v := get(i); v != nil {
				*v = out[0].Points[j][1]
			}
		}
	}
	for d := range lv.Disks {
		ps := lv.Disks[d].Points
		ts := make([]time.Time, len(ps))
		for i := range ps {
			ts[i] = ps[i].T
		}
		lay("sanset_vm_read_latency_ms", ts, func(i int) *float64 { return ps[i].ReadMs })
		lay("sanset_vm_write_latency_ms", ts, func(i int) *float64 { return ps[i].WriteMs })
		lay("sanset_vm_read_iops", ts, func(i int) *float64 { return ps[i].ReadIOPS })
		lay("sanset_vm_write_iops", ts, func(i int) *float64 { return ps[i].WriteIOPS })
		lay("sanset_vm_read_kbps", ts, func(i int) *float64 { return ps[i].ReadKBps })
		lay("sanset_vm_write_kbps", ts, func(i int) *float64 { return ps[i].WriteKBps })
	}
	ts := make([]time.Time, len(lv.Points))
	for i := range lv.Points {
		ts[i] = lv.Points[i].T
	}
	lay("sanset_vm_cpu_ready_pct", ts, func(i int) *float64 { return lv.Points[i].CPUReadyPct })
	lay("sanset_vm_cpu_usage_pct", ts, func(i int) *float64 { return lv.Points[i].CPUPct })
}
