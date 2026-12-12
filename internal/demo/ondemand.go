package demo

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sync"
	"time"
)

// OnDemand fakes the collector's on-demand reads (internal/collector/ondemand.go)
// for the demo estate: one flow's per-LUN rows from the switch, and one
// PowerMax device's last hour from Unisphere. Same JSON as the collector.
type OnDemand struct {
	M *Metrics // for the estate and its clock

	once  sync.Once
	devSG map[string]string // array/device -> storage group
	group map[string]GroupInfo
}

func (o *OnDemand) init() {
	o.devSG, o.group = map[string]string{}, map[string]GroupInfo{}
	for _, inv := range o.M.E.Inputs.PowerMax {
		for _, a := range inv.Arrays {
			for _, v := range a.Volumes {
				if len(v.SGs) > 0 {
					o.devSG[a.Array+"/"+v.ID] = v.SGs[0]
				}
			}
		}
	}
	for _, g := range o.M.E.Groups {
		o.group[g.Array+"/"+g.Name] = g
	}
}

func (o *OnDemand) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	o.once.Do(o.init)
	q := r.URL.Query()
	now := o.M.now()
	switch r.URL.Path {
	case "/ondemand/mds/itl":
		type row struct {
			Target, LUN           string
			ReadIOs, WriteIOs     float64
			ReadAvgMs, WriteAvgMs float64
			DALMs                 *float64
			ReadMaxMs, WriteMaxMs float64
		}
		rows := []row{}
		for _, f := range o.M.E.Flows {
			if f.Switch != q.Get("source") || f.Port != q.Get("port") || f.Init != q.Get("initiator") || fmt.Sprint(f.VSAN) != q.Get("vsan") {
				continue
			}
			arr, fabric := o.M.flowLatency(f, now)
			ect, dal := arr+fabric, 0.85*arr
			n := 8 + int(24*frac(f.Key+"luns"))
			for i := 0; i < n; i++ {
				k := f.Key + fmt.Sprint(i)
				// Counters since the switch started counting: most LUNs quiet, a few busy.
				busy := math.Pow(frac(k), 3)
				x := 0.7 + 0.6*frac(k+"l")
				dalx := dal * x
				rows = append(rows, row{Target: f.Tgt, LUN: fmt.Sprintf("0x%04x", i+1),
					ReadIOs: math.Round(2e7 * busy), WriteIOs: math.Round(1.2e7 * busy),
					ReadAvgMs: 0.8 * ect * x, WriteAvgMs: 1.3 * ect * x, DALMs: &dalx,
					ReadMaxMs: 6 * ect * x, WriteMaxMs: 9 * ect * x})
			}
		}
		answer(w, rows)
	case "/ondemand/powermax/device":
		sg, ok := o.devSG[q.Get("array")+"/"+q.Get("device")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			answer(w, map[string]string{"Error": "Unisphere does not report device " + q.Get("device")})
			return
		}
		g := o.group[q.Get("array")+"/"+sg]
		k := q.Get("array") + q.Get("device")
		type point struct {
			Time   time.Time
			Values map[string]float64
		}
		var pts []point
		end := math.Floor(now/300) * 300
		for t := end - 55*60; t <= end; t += 300 {
			wr := o.M.groupLatency(g, t) * (0.8 + 0.4*frac(k))
			rd := 0.6 * wr * wobble(k+"r", t)
			iops := (50 + 900*frac(k+"io")) * wobble(k+"io", t)
			pts = append(pts, point{Time: time.Unix(int64(t), 0).UTC(), Values: map[string]float64{
				"ResponseTime": 0.5*rd + 0.5*wr, "ReadResponseTime": rd, "WriteResponseTime": wr, "IoRate": iops, "HostMBs": iops * 0.032}})
		}
		answer(w, map[string]any{"Array": q.Get("array"), "Device": q.Get("device"), "Points": pts})
	case "/ondemand/vcenter/vm": // one VM's last 5 minutes at 20 s (vcdirect.go)
		o.serveLiveVM(w, r, now)
	case "/ondemand/vcenter/paths": // per-path I/O of one host (ondemand_paths.go)
		o.servePaths(w, r, now)
	case "/status/self": // the collector's own health (selfhealth.go)
		answer(w, selfStatus(now))
	case "/fingerprints.json", "/fingerprints/object": // workload fingerprints (fingerprints.go)
		o.serveFingerprints(w, r)
	default:
		http.NotFound(w, r)
	}
}

func answer(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}
