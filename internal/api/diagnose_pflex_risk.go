package api

// PowerFlex causes from settings and state (docs/diagnosis.md):
//
//	pf-volume-limit         the volume mapping puts an IOPS or MB/s limit on this host and the volume runs at it
//	pf-rebuild-unthrottled  a rebuild or rebalance runs while the pool's I/O priority policy for it is "unlimited"
//	pf-sds-maintenance      an SDS of the volume's pool is in instant maintenance: its peers carry its data alone
//
// Read only from what SANset stores: the mapping limits, pool settings and
// SDS maintenance from the topology (hourly pool, Volume and Sds lists,
// powerflex/risk.go), the volume's IOPS and MB/s from VictoriaMetrics
// (15-minute average, the VM's own volumes only).

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/topology"
)

// pfLimitRatio: the volume at this share of its host's limit is "at the cap"
// (research: 90% in 2 of the last 3 samples; the 15-minute average stands in).
const pfLimitRatio = 0.9

// pfRiskData is the topology and metric reads of the rules above.
type pfRiskData struct {
	limits []topology.PFLimit     // the VM's PowerFlex volumes' limits on its host
	mbps   map[string]float64     // system/volume -> 15-minute read + write bytes per second
	pools  map[string]pfPoolState // system/pool -> settings and maintenance
}

// pfPoolState is one pool's settings and its SDSs in maintenance.
type pfPoolState struct {
	rebuildPol, rebalPol string
	instant, other       []string // SDS names (and states) in instant / other maintenance
	maintRead            bool     // the topology has the SDS maintenance table
}

// pfRiskQueries reads the limits, the volumes' MB/s and the pools' state.
func (p *platformData) pfRiskQueries(q *queries, t *topology.Snapshot, d *topology.VMDetail) {
	if t == nil || d == nil || len(p.pf) == 0 {
		return
	}
	r := &p.pfRisk
	if d.Host != "" {
		lims, _ := t.PFLimitsOnHost(q.ctx, d.VC, d.Host, pfVMNAAs(d))
		for _, l := range lims {
			if limited(l.IOPS) || limited(l.MBps) {
				r.limits = append(r.limits, l)
			}
		}
	}
	var sys, vols, pools []string
	for _, x := range p.pf {
		sys, vols, pools = append(sys, x.system), append(vols, x.volume), append(pools, x.pool)
	}
	if len(r.limits) > 0 {
		sel := fmt.Sprintf(`{__name__=~"sanset_powerflex_volume_(read|write)_bytes_per_second",system=~%s,volume=~%s}`, metricRE(uniq(sys)), metricRE(uniq(vols)))
		q.run("sum by (system, volume) (avg_over_time("+sel+"[15m]))", func(l map[string]string) string { return l["system"] + "/" + l["volume"] }, &r.mbps)
	}
	r.pools = pfPoolStates(q.ctx, t, uniq(sys), pools)
}

// pfVMNAAs: the VM's datastore and RDM devices.
func pfVMNAAs(d *topology.VMDetail) []string {
	naas := append([]string{}, d.RDMs...)
	if d.DatastoreNAA != "" {
		naas = append(naas, d.DatastoreNAA)
	}
	for _, ds := range d.Datastores {
		naas = append(naas, ds.NAAs...)
	}
	slices.Sort(naas)
	return slices.Compact(naas)
}

// pfPoolStates reads the pools' I/O priority policies and the SDSs of each
// pool in a maintenance mode. A snapshot without the tables gives nothing.
func pfPoolStates(ctx context.Context, t *topology.Snapshot, systems, pools []string) map[string]pfPoolState {
	out := map[string]pfPoolState{}
	ph, args := sqlIn(systems)
	pp, pargs := sqlIn(uniq(pools))
	rows, err := t.Rows(ctx, `SELECT p.system AS system, p.name AS pool, m.rebuild_policy AS rp, m.rebalance_policy AS bp
 FROM pflex_pool_more m JOIN pflex_pools p ON p.source = m.source AND p.pool_id = m.pool_id
 WHERE p.system IN (`+ph+`) AND p.name IN (`+pp+`)`, append(args, pargs...)...)
	if err == nil {
		for _, x := range rows {
			k := rowStr(x, "system") + "/" + rowStr(x, "pool")
			s := out[k]
			s.rebuildPol, s.rebalPol = rowStr(x, "rp"), rowStr(x, "bp")
			out[k] = s
		}
	}
	rows, err = t.Rows(ctx, `SELECT DISTINCT d.system AS system, pl.name AS pool, d.name AS sds, m.maintenance AS state, COALESCE(mt.mtype, '') AS mtype
 FROM pflex_sds_more m JOIN pflex_sds d ON d.source = m.source AND d.sds_id = m.sds_id
 JOIN pflex_sds_pools sp ON sp.source = d.source AND sp.sds_id = d.sds_id
 JOIN pflex_pools pl ON pl.source = sp.source AND pl.pool_id = sp.pool_id
 LEFT JOIN pflex_sds_mtype mt ON mt.source = m.source AND mt.sds_id = m.sds_id
 WHERE d.system IN (`+ph+`) AND pl.name IN (`+pp+`) ORDER BY d.name`, append(args, pargs...)...)
	if err != nil {
		return out
	}
	for _, x := range rows {
		k := rowStr(x, "system") + "/" + rowStr(x, "pool")
		s := out[k]
		s.maintRead = true
		st, typ := rowStr(x, "state"), rowStr(x, "mtype")
		switch {
		case powerflex.SDSInstantMaintenance(st, typ):
			s.instant = append(s.instant, rowStr(x, "sds"))
		case powerflex.SDSInMaintenance(st):
			s.other = append(s.other, rowStr(x, "sds")+" ("+strings.TrimSpace(st+" "+typ)+")")
		}
		out[k] = s
	}
	return out
}

// pfLimitCheck judges one mapping's limit against the volume's numbers.
// Exact (one SDC): bad at 90% of the limit. Several SDCs: the volume's
// number is every host's sum, so bad only past 90% of limit x SDCs, warn
// ("maybe") past 90% of one limit.
func pfLimitCheck(l topology.PFLimit, iops, mbps *float64) (Check, bool) {
	c := Check{Label: "Share of its host limit", Unit: "%", State: "nodata", Warn: 100 * pfLimitRatio, Bad: 100 * pfLimitRatio}
	share, what := -1.0, ""
	use := func(v *float64, lim *int64, unit string) {
		if v == nil || !limited(lim) {
			return
		}
		if s := 100 * *v / float64(*lim); s > share {
			share, what = s, fmt.Sprintf("%s of %s %s", commas(math.Round(*v)), commas(float64(*lim)), unit)
		}
	}
	use(iops, l.IOPS, "IOPS")
	use(mbps, l.MBps, "MB/s")
	if share < 0 {
		return c, false
	}
	n := max(l.SDCs, 1)
	c.Now, c.State, c.Note = &share, "ok", what+" on this host"
	switch {
	case n == 1 && share >= 100*pfLimitRatio:
		c.State = "bad"
		c.Note = what + ": at the limit its mapping sets on this host"
	case n > 1 && share >= 100*pfLimitRatio*float64(n):
		c.State = "bad"
		c.Note = fmt.Sprintf("%s over its %d hosts: past the limit even shared evenly", what, n)
	case n > 1 && share >= 100*pfLimitRatio:
		c.State = "warn"
		c.Note = fmt.Sprintf("%s, the volume's total over its %d hosts: this host's own share is not stored, so maybe", what, n)
	}
	return c, true
}

// pfRiskHops are the steps "PowerFlex I/O limit on this host" and
// "PowerFlex pool settings and maintenance"; nil when there is nothing to show.
func (p *platformData) pfRiskHops() []DiagHop {
	r := &p.pfRisk
	var out []DiagHop
	var lim []DiagItem
	for _, l := range r.limits {
		k := l.System + "/" + l.Volume
		var mb *float64
		if v, ok := r.mbps[k]; ok {
			v /= 1 << 20
			mb = &v
		}
		c, ok := pfLimitCheck(l, ptr(p.pfIO, k), mb)
		if !ok {
			continue
		}
		lim = append(lim, DiagItem{Name: l.Volume, Sub: "limit " + pfLimitText(l.IOPS, l.MBps) + " for host " + p.host + ", PowerFlex " + l.System,
			Link: objHref("pflex-volume", "system", l.System, "volume", l.Volume), Checks: []Check{c}, Status: c.State})
	}
	if len(lim) > 0 {
		out = append(out, DiagHop{Key: "pf-limit", Layer: "PowerFlex I/O limit on this host", Items: lim})
	}
	var items []DiagItem
	seen := map[string]bool{}
	for _, x := range p.pf {
		k := x.system + "/" + x.pool
		s, ok := r.pools[k]
		if !ok || seen[k] {
			continue
		}
		seen[k] = true
		var cs []Check
		if s.maintRead {
			n := float64(len(s.instant))
			c := Check{Label: "SDS in instant maintenance", Unit: "count", Now: &n, State: "ok", Note: "none"}
			if n > 0 {
				c.State, c.Note = "bad", strings.Join(s.instant, ", ")+": the data it holds in the pool has one copy, its peers serve it alone"
			} else if len(s.other) > 0 {
				c.Note = "protected or ending: " + strings.Join(s.other, ", ")
			}
			cs = append(cs, c)
		}
		pol := func(label, v string) {
			if v == "" {
				return
			}
			c := Check{Label: label, Unit: "text", State: "ok", Note: v}
			if powerflex.PolicyUnlimited(v) {
				c.State, c.Note = "warn", v+": no limit on this traffic against the VMs' I/O"
			}
			cs = append(cs, c)
		}
		pol("Rebuild I/O priority", s.rebuildPol)
		pol("Rebalance I/O priority", s.rebalPol)
		if len(cs) == 0 {
			continue
		}
		items = append(items, DiagItem{Name: x.pool, Sub: "pool on " + x.system, Link: objHref("pflex-pool", "system", x.system, "pool", x.pool), Checks: cs, Status: worst(cs)})
	}
	if len(items) > 0 {
		out = append(out, DiagHop{Key: "pf-state", Layer: "PowerFlex pool settings and maintenance", Items: items})
	}
	return out
}

// pfVolOff: a volume of the VM whose write or read latency is off its normal.
func pfVolOff(find findFn) (*DiagItem, *Check) {
	if it, c := find("pf-volume", "Write latency", "bad", "warn"); it != nil {
		return it, c
	}
	return find("pf-volume", "Read latency", "bad", "warn")
}

// pfRiskVerdict runs the three rules; reports whether one fired.
func pfRiskVerdict(d *Diagnosis, find findFn, set setFn) bool {
	if !d.VM.Slow {
		return false
	}
	v, vc := pfVolOff(find)
	if v == nil {
		return false
	}
	fired := false
	if it, c := find("pf-limit", "Share of its host limit", "bad"); it != nil {
		host := ""
		if i := strings.Index(it.Sub, " for host "); i >= 0 {
			host = strings.TrimPrefix(it.Sub[i:], " for host ")
			host = host[:max(strings.Index(host, ", PowerFlex"), 0)]
		}
		what, _, _ := strings.Cut(c.Note, ":")
		set("pf-limit", "pf-volume-limit", fmt.Sprintf("PowerFlex volume %s is capped for this host and runs at its cap", it.Name),
			fmt.Sprintf("The volume's mapping to host %s sets a limit of %s; the volume runs at %s (%s). The I/O past the cap waits in the host's PowerFlex client (SDC) while PowerFlex itself is fine, so the volume answers in %s%s.",
				host, strings.TrimPrefix(it.Sub[:max(strings.Index(it.Sub, " for host "), 0)], "limit "), limitShareText(c.Now), what, msText(vc.Now), againstNorm(vc.Normal)),
			"Raise or remove the limit on this volume's mapping to the host (PowerFlex Manager, volume > mapped hosts; 0 = unlimited).",
			"Or spread the load over more volumes.")
		fired = true
	}
	for _, key := range []struct{ traffic, label, word string }{{"Rebuild traffic", "Rebuild I/O priority", "rebuild"}, {"Rebalance traffic", "Rebalance I/O priority", "rebalance"}} {
		p, rt := find("pf-pool", key.traffic, "bad")
		if p == nil {
			continue
		}
		if st, _ := pfItemCheck(d, "pf-state", p.Name, key.label, "warn"); st == nil {
			continue
		}
		set("pf-state", "pf-rebuild-unthrottled", fmt.Sprintf("PowerFlex pool %s %ss with no limit on its I/O", p.Name, key.word),
			fmt.Sprintf("The pool %ss at %s and its %s I/O priority policy is 'unlimited' (a setting Dell uses for upgrades, KB 000186547): the %s takes the disks and the SDS network from the VMs, so volume %s answers in %s%s.",
				key.word, valText(rt.Now, "MB/s"), key.word, key.word, v.Name, msText(vc.Now), againstNorm(vc.Normal)),
			"Set the pool's rebuild policy to limit concurrent I/O (1 per device) and rebalance to favour application I/O (Dell's defaults, KB 000059280).",
			"Find why it "+key.word+"s (a failed disk or SDS, one added) in PowerFlex Manager.")
		fired = true
		break
	}
	if it, c := find("pf-state", "SDS in instant maintenance", "bad"); it != nil {
		names, _, _ := strings.Cut(c.Note, ":")
		set("pf-state", "pf-sds-maintenance", fmt.Sprintf("An SDS of PowerFlex pool %s is in instant maintenance", it.Name),
			fmt.Sprintf("SDS %s is in instant maintenance, so the data it holds in the pool has one copy: the other SDSs serve it alone and copy its changes back when it returns. Volume %s answers in %s%s.",
				names, v.Name, msText(vc.Now), againstNorm(vc.Normal)),
			"Finish the work and take the SDS out of maintenance; keep instant maintenance short (about 30 minutes), use protected maintenance for longer work.",
			"Take no other SDS of its protection domain down meanwhile.")
		fired = true
	}
	return fired
}

// pfItemCheck: the check label on the hop item named name, in one of states.
func pfItemCheck(d *Diagnosis, key, name, label string, states ...string) (*DiagItem, *Check) {
	for hi := range d.Hops {
		h := &d.Hops[hi]
		if h.Key != key {
			continue
		}
		for ii := range h.Items {
			it := &h.Items[ii]
			if it.Name != name {
				continue
			}
			if c := findCheck(it, label); c != nil && slices.Contains(states, c.State) {
				return it, c
			}
		}
	}
	return nil, nil
}

func limitShareText(v *float64) string {
	if v == nil {
		return "?"
	}
	return fmt.Sprintf("%.0f%% of it", *v)
}
