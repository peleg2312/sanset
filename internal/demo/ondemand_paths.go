package demo

import (
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/vcenter"
)

// The demo's per-path I/O (the collector's /ondemand/vcenter/paths): the
// demo has no vCenter, so every host counts as read by one, and the paths
// are the ones the api's topology hint names (naa,hba,target,alua,state).
// Round robin spreads each device's I/O over its optimized live paths.
// Planted: on DemoSlowPathHost the first path of the host's second HBA is
// slow on every device (a bad optic); on DemoIdlePathHost one optimized path carries no
// I/O.
const (
	DemoSlowPathHost = "esx-r02-03"
	DemoIdlePathHost = "esx-r02-05"
)

func (o *OnDemand) servePaths(w http.ResponseWriter, r *http.Request, now float64) {
	q := r.URL.Query()
	host := q.Get("host")
	src := o.M.directOf(q.Get("vc")) // the demo's vcenter source on its vCenter (vcdirect.go)
	if src == "" {
		src = "vcenter-demo"
	}
	if q.Get("check") != "" {
		answer(w, map[string]any{"Covered": host != "", "Source": src})
		return
	}
	out := vcenter.LivePaths{VC: q.Get("vc"), Host: host, Source: src}
	type hp struct{ naa, hba, tgt, alua, state string }
	byDev := map[string][]hp{}
	var devs []string
	for _, h := range strings.Split(q.Get("hint"), ";") {
		f := strings.Split(h, ",")
		if len(f) < 3 || f[0] == "" {
			continue
		}
		for len(f) < 5 {
			f = append(f, "")
		}
		x := hp{f[0], f[1], f[2], f[3], f[4]}
		if _, ok := byDev[x.naa]; !ok {
			devs = append(devs, x.naa)
		}
		byDev[x.naa] = append(byDev[x.naa], x)
	}
	if n := strings.ToLower(q.Get("naa")); n != "" {
		devs = []string{n}
	}
	end := time.Unix(int64(math.Floor(now/20)*20), 0).UTC()
	for _, naa := range devs {
		ps := byDev[naa]
		sort.SliceStable(ps, func(i, j int) bool { return ps[i].hba < ps[j].hba })
		hbas := map[string]int{}
		for _, p := range ps {
			if _, ok := hbas[p.hba]; !ok {
				hbas[p.hba] = len(hbas)
			}
		}
		devIOPS := 40 + 900*frac(host+naa)
		state := func(p hp) string {
			if p.state != "" {
				return p.state
			}
			if host == faultHost && hbas[p.hba] == 1 {
				return "dead" // the logged-out fabric B HBA
			}
			return "active"
		}
		carriers := 0
		for _, p := range ps {
			if state(p) == "active" && p.alua != "non-optimized" {
				carriers++
			}
		}
		slowDone, idleDone := false, false
		var lps []vcenter.LivePath
		var tot float64
		for _, p := range ps {
			st := state(p)
			working := st == "active" && p.alua != "non-optimized"
			lp := vcenter.LivePath{Name: fmt.Sprintf("fc.%s-fc.%s-%s", strings.ReplaceAll(p.hba, ":", ""), strings.ReplaceAll(p.tgt, ":", ""), naa),
				NAA: naa, HBA: fmt.Sprintf("vmhba%d", hbas[p.hba]+2), HBAWWPN: p.hba, TargetWWPN: p.tgt, State: st, Working: working,
				Policy: "VMW_PSP_RR", SATP: "VMW_SATP_ALUA", HasSamples: st == "active"}
			share := 0.0
			if working && carriers > 0 {
				share = 1 / float64(carriers)
			}
			idle := host == DemoIdlePathHost && working && !idleDone && carriers > 1
			if idle {
				idleDone, share = true, 0
			}
			slow := host == DemoSlowPathHost && working && !slowDone && hbas[p.hba] == 1
			if slow {
				slowDone = true
			}
			if !lp.HasSamples {
				lps = append(lps, lp)
				continue
			}
			var rI, wI, rL, wL, peak float64
			n := 0
			for t := end.Add(-vcenter.LiveWindow + 20*time.Second); !t.After(end); t = t.Add(20 * time.Second) {
				k := naa + p.tgt + p.hba
				ts := float64(t.Unix())
				io := devIOPS * share * wobble(k, ts)
				if idle {
					io = 0
				}
				ri, wi := 0.6*io, 0.4*io
				lat := 0.5 + 0.8*frac(k+fmt.Sprint(t.Unix()))
				if slow {
					lat = 14 + 8*frac(k+fmt.Sprint(t.Unix()))
				}
				rl, wl := lat*0.9, lat*1.2
				lp.Points = append(lp.Points, vcenter.LivePathPoint{T: t, ReadIOPS: f2(ri), WriteIOPS: f2(wi), ReadMs: f2(rl), WriteMs: f2(wl)})
				rI += ri
				wI += wi
				rL += rl
				wL += wl
				peak = math.Max(peak, math.Max(rl, wl))
				n++
			}
			if n > 0 {
				lp.ReadIOPS, lp.WriteIOPS = f2(rI/float64(n)), f2(wI/float64(n))
				lp.ReadMs, lp.WriteMs, lp.PeakMs = f2(rL/float64(n)), f2(wL/float64(n)), f2(peak)
				tot += rI/float64(n) + wI/float64(n)
			}
			lps = append(lps, lp)
		}
		for i := range lps {
			if lps[i].HasSamples && tot > 0 {
				lps[i].Share = f2((*lps[i].ReadIOPS + *lps[i].WriteIOPS) / tot)
			}
		}
		if len(out.Paths)+len(lps) > vcenter.LivePathCap && len(out.Paths) > 0 {
			out.Capped = true
			break
		}
		out.Paths = append(out.Paths, lps...)
	}
	answer(w, out)
}

func f2(v float64) *float64 {
	r := math.Round(v*100) / 100
	return &r
}
