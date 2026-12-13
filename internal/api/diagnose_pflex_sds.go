package api

import (
	"fmt"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// The PowerFlex disks step, one row per SDS of the VM's pool: its state
// (the live sanset_powerflex_sds_state when the collector sends it, else the
// topology's), its slowest disk and its own rebalance traffic. A failed SDS
// (the root of a rebuild) and the SDS a rebalance moves data to (a new one)
// are named here, not only the pool's totals.

// pfSDSRow is one SDS of a pool, from the topology.
type pfSDSRow struct{ Name, State string }

func (p *platformData) pfSDSQueries(q *queries, t *topology.Snapshot, systems []string, ps string, sk func(map[string]string) string) {
	if t != nil {
		p.pfSDS = map[string][]pfSDSRow{}
		ph, args := sqlIn(systems)
		rows, _ := t.Rows(q.ctx, `SELECT s.system AS system, s.name AS sds, COALESCE(s.state,'') AS state, COALESCE(pl.name,'') AS pool
 FROM pflex_sds s JOIN pflex_sds_pools sp ON sp.source = s.source AND sp.sds_id = s.sds_id
 JOIN pflex_pools pl ON pl.source = sp.source AND pl.pool_id = sp.pool_id WHERE s.system IN (`+ph+`) ORDER BY s.name`, args...)
		for _, r := range rows {
			k := rowStr(r, "system") + "/" + rowStr(r, "pool")
			p.pfSDS[k] = append(p.pfSDS[k], pfSDSRow{rowStr(r, "sds"), rowStr(r, "state")})
		}
	}
	ss := fmt.Sprintf("{system=~%s}", metricRE(systems))
	q.run("max by (system, sds, state) (last_over_time(sanset_powerflex_sds_state"+ss+"[15m]))",
		func(l map[string]string) string { return l["system"] + "/" + l["sds"] + "\x00" + l["state"] }, &p.sdsStateNow)
	q.run("max by (system, pool, sds) (avg_over_time(sanset_powerflex_sds_rebalance_bytes_per_second"+ps+"[15m]))", sk, &p.sdsReb)
}

// pfSDSItems is the pool's SDS rows (bad state first, then slowest disk);
// nil when the topology lists no SDS for the pool (the old per-disk rows stand).
func (p *platformData) pfSDSItems(system, pool, pk string) []DiagItem {
	return pfSDSItemsOf(system, pool, p.pfSDS[pk], liveSDSStates(p.sdsStateNow), p.sdsDisk, p.sdsDiskPk, p.sdsReb)
}

// liveSDSStates folds system/sds\x00state to system/sds -> state, a bad state winning.
func liveSDSStates(m map[string]float64) map[string]string {
	out := map[string]string{}
	for k := range m {
		id, st, _ := strings.Cut(k, "\x00")
		if old, ok := out[id]; !ok || !sdsBad(old) && sdsBad(st) {
			out[id] = st
		}
	}
	return out
}

func sdsBad(st string) bool {
	s := strings.ToLower(st)
	for _, w := range []string{"disconnect", "fail", "error", "down", "offline", "critical", "unreachable", "inactive", "removepending", "removing"} {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

// pfSDSItemsOf builds the rows. Pure, for tests.
func pfSDSItemsOf(system, pool string, sdss []pfSDSRow, live map[string]string, disk, diskPk, reb map[string]float64) []DiagItem {
	if len(sdss) == 0 {
		return nil
	}
	pk := system + "/" + pool
	var rebSum float64
	for _, x := range sdss {
		rebSum += reb[pk+"/"+x.Name]
	}
	type row struct {
		it  DiagItem
		bad bool
		ms  float64
	}
	var rows []row
	for _, x := range sdss {
		st := x.State
		if v, ok := live[system+"/"+x.Name]; ok {
			st = v
		}
		var cs []Check
		sc := Check{Label: "SDS state", Unit: "text", State: "nodata", Note: "not reported"}
		if st != "" {
			sc.State, sc.Note = "ok", st
			if sdsBad(st) {
				sc.State = "bad"
			}
		}
		cs = append(cs, sc)
		r := row{bad: sc.State == "bad"}
		if v, ok := disk[pk+"/"+x.Name]; ok {
			ms := v
			c := limitCheck("Slowest disk, write", "ms", &ms, ptr(diskPk, pk+"/"+x.Name), diskWarn, diskBad)
			if c.State == "bad" {
				c.Note = "every volume in the pool has data on this disk"
			}
			cs = append(cs, c)
			r.ms = ms
		}
		if v, ok := reb[pk+"/"+x.Name]; ok {
			mb := v / (1 << 20)
			c := Check{Label: "Rebalance traffic on this SDS", Unit: "MB/s", Now: &mb, State: "ok", Warn: rebalanceMBs / 2}
			if rebSum > 0 && v >= 0.4*rebSum && mb >= rebalanceMBs/2 {
				c.State, c.Note = "warn", fmt.Sprintf("%.0f%% of the pool's rebalance moves data to or from this SDS", v/rebSum*100)
			}
			cs = append(cs, c)
		}
		r.it = DiagItem{Name: x.Name, Sub: "SDS in pool " + pool, Link: objHref("pflex-sds", "system", system, "sds", x.Name), Checks: cs}
		r.it.Status = worst(cs)
		rows = append(rows, r)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].bad != rows[j].bad {
			return rows[i].bad
		}
		return rows[i].ms > rows[j].ms
	})
	out := make([]DiagItem, 0, len(rows))
	for i, r := range rows {
		if i >= 8 && !r.bad {
			break
		}
		out = append(out, r.it)
	}
	return out
}
