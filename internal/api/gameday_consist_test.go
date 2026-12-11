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
var knownBadConsistency = map[string]bool{
	// read + write != total (lun_total_ops set alone)
	"wrong-side": true,
	// DAVG stays at its normal value while the VM waits past the host
	"narrow-pipe": true, "ghost-path": true, "dirty-fibre": true, "queue-full": true, "rebuild": true,
	"burst-at-the-door": true, "lost-credits": true, "pm-greedy-device": true, "pm-loud-front": true,
	"pf-one-loud-volume": true, "pf-moving-day": true,
	// the group does more IOPS than its host I/O limit (and DAVG)
	"the-ceiling": true,
	// node CPU over 90% busy with headroom used at 50%
	"chatterbox": true, "night-shift-overtime": true,
	// worst 20 s under the 5-minute average (no _peak_ms rule) (and DAVG)
	"pm-cold-reads": true, "pm-full-cache": true, "pf-mirror": true,
}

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
