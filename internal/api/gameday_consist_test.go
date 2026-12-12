package api

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/gameday"
)

// knownBadConsistency: scenarios whose simulated numbers still contradict
// each other (docs/gamedays-review-2026-12-11.md, R2/R3). Review package C
// makes their Sims consistent and empties this list; a scenario on it only
// logs its findings, any other fails.
var knownBadConsistency = map[string]bool{}

// gameConsistency reads the game's numbers in its practice view (ps) and,
// for each check, in the normal view (srv): a check fails when the normal
// view passes it and the practice view does not (the demo's own numbers
// are package E's to fix).
func gameConsistency(srv, ps *Server, sc gameday.Scenario, v map[string]string) []string {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	one := func(s *Server, q string) (float64, bool) {
		m, err := s.instant(ctx, q, func(map[string]string) string { return "" })
		if err != nil || len(m) == 0 {
			return 0, false
		}
		x, ok := m[""]
		return x, ok && !math.IsNaN(x)
	}
	var bad []string
	// check: ok(s) reports whether server s's numbers pass, with a note.
	check := func(name string, ok func(s *Server) (bool, string, bool)) {
		pass, note, have := ok(ps)
		if !have || pass {
			return
		}
		if bpass, _, bhave := ok(srv); bhave && !bpass {
			return // the demo's own numbers break it already
		}
		bad = append(bad, name+": "+note)
	}
	near := func(a, b float64) bool { return math.Abs(a-b) <= 0.1*max(a, b)+5 }
	sel := func(kv ...string) string {
		var p []string
		for i := 0; i+1 < len(kv); i += 2 {
			if kv[i+1] == "" {
				return ""
			}
			p = append(p, kv[i]+`="`+kv[i+1]+`"`)
		}
		return "{" + strings.Join(p, ",") + "}"
	}
	last := func(m, s string) string { return "max(last_over_time(" + m + s + "[15m]))" }
	sum := func(m, s string) string { return "sum(last_over_time(" + m + s + "[15m]))" }
	// read + write = total, and the I/O size, on the game LUN
	if l := sel("cluster", v["na_cluster"], "volume", v["na_volume"], "lun", v["na_lun"]); l != "" {
		check("LUN read + write = total", func(s *Server) (bool, string, bool) {
			r, ok1 := one(s, last("lun_read_ops", l))
			w, ok2 := one(s, last("lun_write_ops", l))
			t, ok3 := one(s, last("lun_total_ops", l))
			return near(r+w, t) || r+w > t, fmt.Sprintf("%.0f + %.0f vs %.0f", r, w, t), ok1 && ok2 && ok3
		})
		for _, d := range []string{"read", "write"} {
			check("LUN "+d+" I/O size", func(s *Server) (bool, string, bool) {
				ops, ok1 := one(s, last("lun_"+d+"_ops", l))
				data, ok2 := one(s, last("lun_"+d+"_data", l))
				if ops < 5 {
					return true, "", false
				}
				kb := data / ops / 1024
				return kb >= 0.5 && kb <= 1024, fmt.Sprintf("%.0f B/s over %.0f IOPS = %.2f KB", data, ops, kb), ok1 && ok2
			})
		}
		vl := sel("cluster", v["na_cluster"], "volume", v["na_volume"])
		check("volume total >= its LUNs", func(s *Server) (bool, string, bool) {
			luns, ok1 := one(s, sum("lun_total_ops", vl))
			vol, ok2 := one(s, last("volume_total_ops", vl))
			return vol >= luns*0.9-10, fmt.Sprintf("volume %.0f, LUNs %.0f", vol, luns), ok1 && ok2
		})
	}
	// the game VM: I/O size, worst 20 s >= the average
	vm := sel("vc", v["vc"], "vm", v["vm"])
	for _, d := range []string{"read", "write"} {
		check("VM "+d+" I/O size", func(s *Server) (bool, string, bool) {
			io, ok1 := one(s, last("sanset_vm_"+d+"_iops", vm))
			kb, ok2 := one(s, last("sanset_vm_"+d+"_kbps", vm))
			if io < 5 {
				return true, "", false
			}
			return kb/io >= 0.5 && kb/io <= 1024, fmt.Sprintf("%.0f KB/s over %.0f IOPS", kb, io), ok1 && ok2
		})
		check("VM "+d+" worst 20 s >= average", func(s *Server) (bool, string, bool) {
			avg, ok1 := one(s, last("sanset_vm_"+d+"_latency_ms", vm))
			pk, ok2 := one(s, last("sanset_vm_"+d+"_latency_peak_ms", vm))
			return pk >= avg*0.99, fmt.Sprintf("peak %.1f, average %.1f", pk, avg), ok1 && ok2
		})
	}
	// PowerMax: the group's I/O limit holds, and the group's devices fit in it
	if g := sel("array", v["pmax_array"], "id", v["pmax_sg"]); g != "" {
		check("group IOPS <= its host I/O limit", func(s *Server) (bool, string, bool) {
			lim, ok1 := one(s, last("sanset_powermax_sg_host_io_limit_iops", g))
			io, ok2 := one(s, last("sanset_powermax_storage_group_host_ios", g))
			return lim <= 0 || io <= lim*1.05, fmt.Sprintf("%.0f IOPS, limit %.0f", io, lim), ok1 && ok2
		})
	}
	// PowerFlex: the pool carries at least its volume
	if p := sel("system", v["pf_system"], "pool", v["pf_pool"]); p != "" {
		check("pool write IOPS >= the volume's", func(s *Server) (bool, string, bool) {
			pool, ok1 := one(s, last("sanset_powerflex_pool_write_iops", p))
			vol, ok2 := one(s, last("sanset_powerflex_volume_write_iops", sel("system", v["pf_system"], "volume", v["pf_volume"])))
			return pool >= vol*0.95, fmt.Sprintf("pool %.0f, volume %.0f", pool, vol), ok1 && ok2
		})
	}
	// NetApp node: a CPU over 90% busy has no headroom left
	if n := sel("cluster", v["na_cluster"], "node", v["na_node"]); n != "" {
		check("headroom used >= 90 when the CPU is >= 90% busy", func(s *Server) (bool, string, bool) {
			busy, ok1 := one(s, last("node_cpu_busy", n))
			used, ok2 := one(s, last("headroom_cpu_current_utilization", n))
			return busy < 90 || used >= 90, fmt.Sprintf("busy %.0f%%, headroom used %.0f%%", busy, used), ok1 && ok2
		})
	}
	// ESXi: what the device takes (DAVG) is most of the VM's wait when the
	// cause is past the host
	if v["naa"] != "" && v["host"] != "" && sc.Where != "guest" && sc.Where != "host" {
		check("DAVG near the VM's latency", func(s *Server) (bool, string, bool) {
			w, ok1 := one(s, last("sanset_vm_write_latency_ms", vm))
			d, ok2 := one(s, last("sanset_esx_lun_device_latency_ms", sel("host", v["host"], "naa", v["naa"])))
			if w < 5 {
				return true, "", false
			}
			return d >= w*0.5-1, fmt.Sprintf("DAVG %.1f, VM write %.1f", d, w), ok1 && ok2
		})
	}
	// Parents follow their members (review 2026-12-12): a fold over members
	// (max, sum, I/O-weighted) agrees with the members' own rows.
	byKey := func(s *Server, q, key string) map[string]float64 {
		m, err := s.instant(ctx, q, func(l map[string]string) string { return l[key] })
		if err != nil {
			return nil
		}
		return m
	}
	maxOf := func(m map[string]float64) (float64, bool) {
		x, ok := 0.0, false
		for _, v := range m {
			if !math.IsNaN(v) {
				x, ok = max(x, v), true
			}
		}
		return x, ok
	}
	col := func(q string, args ...any) []string {
		if srv.Snaps == nil {
			return nil
		}
		ref, err := srv.Snaps.Acquire()
		if err != nil {
			return nil
		}
		defer ref.Release()
		rows, err := ref.Snap.Rows(ctx, q, args...)
		if err != nil {
			return nil
		}
		var o []string
		for _, r := range rows {
			for _, x := range r {
				o = append(o, fmt.Sprint(x))
			}
		}
		return o
	}
	re := func(xs []string) string { return strings.Join(xs, "|") }
	// the host's HBAs together carry at least the VM on it
	for _, w := range [][3]string{{v["vc"], v["host"], v["vm"]}, {v["root_vc"], v["root_host"], v["root_vm"]}} {
		hs, vs := sel("vc", w[0], "host", w[1]), sel("vc", w[0], "vm", w[2])
		if hs == "" || vs == "" {
			continue
		}
		check("host's HBAs together >= the VM "+w[2], func(s *Server) (bool, string, bool) {
			var hba, vmIO float64
			ok := true
			for _, d := range []string{"read", "write"} {
				h, ok1 := one(s, "sum(max by (vc, host, hba) (sanset_esx_hba_"+d+"_iops"+hs+"))")
				x, ok2 := one(s, last("sanset_vm_"+d+"_iops", vs))
				hba, vmIO, ok = hba+h, vmIO+x, ok && ok1 && ok2
			}
			return hba >= vmIO*0.9-10, fmt.Sprintf("HBAs %.0f IOPS, VM %.0f", hba, vmIO), ok
		})
	}
	// PowerMax: the group's response time is not above every device's, and
	// a group held at its host I/O limit holds its devices under it too
	if v["pmax_array"] != "" && v["pmax_sg"] != "" {
		devs := col(`SELECT p.dev_id FROM pmax_vol_sgs g JOIN pmax_volumes p ON p.id = g.volume WHERE p.array = ? AND g.sg = ? ORDER BY p.dev_id`, v["pmax_array"], v["pmax_sg"])
		ds := `{array="` + v["pmax_array"] + `",device=~"` + re(devs) + `"}`
		g := sel("array", v["pmax_array"], "id", v["pmax_sg"])
		for _, d := range []string{"read", "write"} {
			check("group "+d+" response time <= its slowest device", func(s *Server) (bool, string, bool) {
				gl, ok1 := one(s, "max(sanset_powermax_storage_group_"+d+"_response_time"+g+")")
				dl, ok2 := maxOf(byKey(s, "max by (device) (sanset_powermax_device_"+d+"_response_time"+ds+")", "device"))
				return gl <= dl*1.05+0.2, fmt.Sprintf("group %.1f ms, slowest device %.1f ms", gl, dl), ok1 && ok2 && len(devs) > 0
			})
		}
		check("capped group: its devices sum to no more than the limit", func(s *Server) (bool, string, bool) {
			lim, ok1 := one(s, last("sanset_powermax_sg_host_io_limit_iops", sel("array", v["pmax_array"], "sg", v["pmax_sg"])))
			sum := 0.0
			m := byKey(s, "max by (device) (sanset_powermax_device_io_rate"+ds+")", "device")
			for _, x := range m {
				sum += x
			}
			return lim <= 0 || sum <= lim*1.05, fmt.Sprintf("devices %.0f IOPS, limit %.0f", sum, lim), ok1 && len(m) > 0
		})
	}
	// PowerFlex: the pool's worst volume is at least each volume; a volume's
	// "Load now" (its LUN page) is what the pool's volume table shows
	if v["pf_system"] != "" && v["pf_pool"] != "" {
		ps := sel("system", v["pf_system"], "pool", v["pf_pool"])
		for _, d := range []string{"read", "write"} {
			check("pool's worst volume "+d+" latency >= each volume", func(s *Server) (bool, string, bool) {
				worst, ok1 := one(s, "max(sanset_powerflex_volume_"+d+"_latency_ms"+ps+")")
				each, ok2 := maxOf(byKey(s, "max by (volume) (sanset_powerflex_volume_"+d+"_latency_ms"+ps+")", "volume"))
				return worst >= each*0.95, fmt.Sprintf("worst %.1f ms, a volume %.1f ms", worst, each), ok1 && ok2
			})
		}
		for _, vol := range []string{v["pf_volume"], v["root_pf_volume"]} {
			vs := sel("system", v["pf_system"], "volume", vol)
			if vs == "" {
				continue
			}
			check("volume "+vol+" Load now = the pool table's IOPS", func(s *Server) (bool, string, bool) {
				load, ok1 := one(s, `sum by (system, volume) (avg_over_time({__name__=~"sanset_powerflex_volume_(read|write)_iops",system=~"`+v["pf_system"]+`",volume=~"`+vol+`"}[15m]))`)
				r, ok2 := one(s, "max(avg_over_time(sanset_powerflex_volume_read_iops"+vs+"[15m]))")
				w, ok3 := one(s, "max(avg_over_time(sanset_powerflex_volume_write_iops"+vs+"[15m]))")
				return near(load, r+w), fmt.Sprintf("Load now %.0f, table %.0f", load, r+w), ok1 && ok2 && ok3
			})
		}
	}
	// NetApp: the aggregate's volumes together, and its worst volume
	if v["na_cluster"] != "" && v["na_aggr"] != "" {
		vols := col(`SELECT DISTINCT name FROM ontap_volumes WHERE cluster = ? AND aggr = ? ORDER BY name`, v["na_cluster"], v["na_aggr"])
		vs := `{cluster="` + v["na_cluster"] + `",volume=~"` + re(vols) + `"}`
		check("aggregate's IOPS = its volumes added up", func(s *Server) (bool, string, bool) {
			tot, ok1 := one(s, "sum(max by (svm, vserver, volume) (volume_total_ops"+vs+"))")
			sum := 0.0
			m := byKey(s, "max by (volume) (volume_total_ops"+vs+")", "volume")
			for _, x := range m {
				sum += x
			}
			return near(tot, sum), fmt.Sprintf("aggregate %.0f, volumes %.0f", tot, sum), ok1 && len(m) > 0 && len(vols) > 0
		})
		check("aggregate's worst volume latency >= each volume", func(s *Server) (bool, string, bool) {
			worst, ok1 := one(s, "max(volume_avg_latency"+vs+")")
			each, ok2 := maxOf(byKey(s, "max by (volume) (volume_avg_latency"+vs+")", "volume"))
			return worst >= each*0.95, fmt.Sprintf("worst %.1f, a volume %.1f", worst, each), ok1 && ok2 && len(vols) > 0
		})
	}
	// Spread: what shares the saturated resource is slower too
	if len(sc.Spread) > 0 {
		ref, err := srv.Snaps.Acquire()
		if err == nil {
			defer ref.Release()
			for _, sp := range sc.Spread {
				got, err := spreadScopeOf(ctx, ref.Snap, sp.Scope, v)
				if err != nil {
					continue
				}
				n, slow := 0, 0
				for _, o := range got.vms {
					if o.Name == v["vm"] && o.VC == v["vc"] || n >= 20 {
						continue
					}
					q := last("sanset_vm_write_latency_ms", sel("vc", o.VC, "vm", o.Name))
					p, ok1 := one(ps, q)
					b, ok2 := one(srv, q)
					if !ok1 || !ok2 {
						continue
					}
					n++
					if p > 1.5*b {
						slow++
					}
				}
				if n > 0 && slow*2 < n {
					bad = append(bad, fmt.Sprintf("spread %s: %d of %d VMs above 1.5x normal", sp.Scope, slow, n))
				}
			}
		}
	}
	return bad
}

// consistent runs gameConsistency for a played game.
func consistent(t *testing.T, srv *Server, sc gameday.Scenario, g GameRun) {
	t.Helper()
	ps := srv.practice.server(srv, g, sc)
	bad := gameConsistency(srv, ps, sc, g.Vars)
	switch {
	case len(bad) > 0 && knownBadConsistency[sc.ID]:
		t.Logf("%s (known bad, package C): %s", sc.ID, strings.Join(bad, "; "))
	case len(bad) > 0:
		t.Errorf("%s: numbers contradict each other: %s", sc.ID, strings.Join(bad, "; "))
	case knownBadConsistency[sc.ID]:
		t.Logf("%s is consistent now: take it off knownBadConsistency", sc.ID)
	}
}
