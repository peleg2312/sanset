package demo

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ESXi hosts from Aria (aria hosts.go) in the demo: every host's path
// counts and policy, and for the host a page asks about, its two FC HBAs'
// latency and IOPS and its LUNs' DAVG/KAVG. One host in 97 has fewer active
// paths than paths; the first of them also has a slow vmhba3.

var reHostSel = regexp.MustCompile(`host="([^"]+)"`)
var reHostSetSel = regexp.MustCompile(`host=~"([^"]+)"`)

// esxSeries answers the sanset_esx_* metrics; ok false for other names.
func (m *Metrics) esxSeries(name, q string) ([]gen, bool) {
	if !strings.HasPrefix(name, "sanset_esx_") {
		return nil, false
	}
	only := ""
	if x := reHostSel.FindStringSubmatch(q); x != nil {
		only = x[1]
	}
	// host=~"a|b" (the port-load card asks for the hosts behind one MDS port at once)
	var onlySet map[string]bool
	if x := reHostSetSel.FindStringSubmatch(q); x != nil && only == "" {
		onlySet = map[string]bool{}
		for _, h := range strings.Split(x[1], "|") {
			onlySet[strings.ReplaceAll(h, `\`, "")] = true
		}
		only = "\x00set"
	}
	var out []gen
	idx := 0
	slowDone := false
	for _, ex := range m.E.Exports {
		names := make([]string, 0, len(ex.ESX))
		for n := range ex.ESX {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, hn := range names {
			h := ex.ESX[hn]
			i := idx
			idx++
			inactive := i%97 == 5
			slow := inactive && !slowDone
			slowDone = slowDone || slow
			if onlySet != nil {
				if !onlySet[hn] {
					continue
				}
			} else if only != "" && hn != only {
				continue
			}
			l := map[string]string{"vc": ex.VC, "host": hn, "instance": m.sourceOf(ex.VC)}
			paths := float64(4 * max(len(h.LUNs), 1))
			c := func(v float64) func(float64) float64 { return func(float64) float64 { return v } }
			switch {
			case name == "sanset_esx_paths":
				out = append(out, gen{labels: l, f: c(paths)})
			case name == "sanset_esx_paths_active":
				a := paths
				if inactive {
					a = paths - float64(max(len(h.LUNs), 1))
				}
				out = append(out, gen{labels: l, f: c(a)})
			case name == "sanset_esx_multipath_policy":
				out = append(out, gen{labels: with(l, "policy", "VMW_PSP_RR"), f: c(1)})
			case strings.HasPrefix(name, "sanset_esx_hba_") && only != "":
				for k, w := range h.PWWNs {
					hba := "vmhba" + strconv.Itoa(2+k)
					key := hn + hba + name
					f := 0.5 + 0.4*frac(key)
					switch {
					case strings.HasSuffix(name, "_iops"):
						f = 400 + 900*frac(key)
					case strings.HasSuffix(name, "_kbps"): // 30-200 MB/s
						f = 30*1024 + 170*1024*frac(key)
					case name == "sanset_esx_hba_queue_ms":
						f = 0.02 + 0.05*frac(key)
					}
					if slow && k == 1 && !strings.HasSuffix(name, "_iops") && !strings.HasSuffix(name, "_kbps") {
						f *= 25
					}
					f = m.E.hostFabHBA(ex.VC, hn, k, name, f) // cases_hostfab.go
					f0 := f
					out = append(out, gen{labels: with(with(l, "hba", hba), "wwpn", w), f: func(t float64) float64 { return f0 * wobble(key, t) }})
				}
			case strings.HasPrefix(name, "sanset_esx_lun_") && only != "":
				luns := append([]string(nil), h.LUNs...)
				sort.Strings(luns)
				luns = m.E.hostFabLUNs(ex.VC, hn, luns) // cases_hostfab.go
				for _, n := range luns[:min(16, len(luns))] {
					key := hn + n + name
					f := 0.8 + 2*frac(key)
					if strings.Contains(name, "kernel") || strings.Contains(name, "queue") {
						f = 0.02 + 0.08*frac(key)
					}
					f = m.E.hostFabLUN(ex.VC, hn, n, name, f) // queue depth, cases_hostfab.go
					f0 := f
					if name == "sanset_esx_lun_queue_depth" { // a setting: it holds still
						out = append(out, gen{labels: with(l, "naa", n), f: func(float64) float64 { return f0 }})
						continue
					}
					out = append(out, gen{labels: with(l, "naa", n), f: func(t float64) float64 { return f0 * wobble(key, t) }})
				}
			}
		}
	}
	return out, true
}

func with(l map[string]string, k, v string) map[string]string {
	out := make(map[string]string, len(l)+1)
	for a, b := range l {
		out[a] = b
	}
	out[k] = v
	return out
}
