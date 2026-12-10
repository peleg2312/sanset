package topology

import (
	"context"
	"database/sql"
	"slices"
	"sort"
	"strings"
)

// reportPaths keeps, on each NetApp row whose LUN map was read, only the
// zoned LIFs on the LUN's reporting nodes (Selective LUN Map): ONTAP answers
// for the LUN on no other LIF, so those carry none of its I/O. They move to
// Unmasked, as PowerMax ports outside the port group do. The maps of igroups
// holding the row's HBA count; when none holds it, every map of the LUN does.
// A LIF with no home node known stays. Rows of LUNs with no map read are left
// as they are (every zoned LIF counts).
func (s *Snapshot) reportPaths(ctx context.Context, rows []PathRow) error {
	need := false
	for _, r := range rows {
		if r.Platform == "netapp" && r.NetApp != nil && len(r.Targets) > 0 {
			need = true
			break
		}
	}
	if !need || !s.hasTable(ctx, "ontap_lun_maps") {
		return nil
	}
	type key struct{ cl, svm, vol, lun string }
	type mapRow struct{ igroup, node string }
	maps := map[key][]mapRow{}
	inIG := map[string]map[string]bool{} // wwpn -> cluster/svm/igroup
	for i := range rows {
		r := &rows[i]
		if r.Platform != "netapp" || r.NetApp == nil || len(r.Targets) == 0 {
			continue
		}
		k := key{r.NetApp.Cluster, r.NetApp.SVM, r.NetApp.Volume, r.NetApp.LUN}
		if _, ok := maps[k]; !ok {
			maps[k] = nil
			err := s.each(ctx, "SELECT igroup, node FROM ontap_lun_maps WHERE cluster = ? AND svm = ? AND volume = ? AND lun = ?", func(rs *sql.Rows) error {
				var m mapRow
				if err := rs.Scan(&m.igroup, &m.node); err != nil {
					return err
				}
				maps[k] = append(maps[k], m)
				return nil
			}, k.cl, k.svm, k.vol, k.lun)
			if err != nil {
				return err
			}
		}
		ms := maps[k]
		if len(ms) == 0 {
			continue
		}
		if _, ok := inIG[r.WWPN]; !ok && r.WWPN != "" && s.hasTable(ctx, "ontap_igroups") {
			inIG[r.WWPN] = map[string]bool{}
			err := s.each(ctx, "SELECT cluster, svm, igroup FROM ontap_igroups WHERE initiator = ?", func(rs *sql.Rows) error {
				var c, v, g string
				if err := rs.Scan(&c, &v, &g); err != nil {
					return err
				}
				inIG[r.WWPN][c+"/"+v+"/"+g] = true
				return nil
			}, strings.ToLower(r.WWPN))
			if err != nil {
				return err
			}
		}
		var nodes, all []string
		for _, m := range ms {
			all = append(all, m.node)
			if inIG[r.WWPN][k.cl+"/"+k.svm+"/"+m.igroup] {
				nodes = append(nodes, m.node)
			}
		}
		if len(nodes) == 0 {
			nodes = all
		}
		sort.Strings(nodes)
		nodes = slices.Compact(nodes)
		var in, out []Target
		for _, t := range r.Targets {
			// The LIF reports the LUN from the node it is on now (home when that is all Harvest says).
			if t.CurrentNode() == "" || slices.ContainsFunc(nodes, func(n string) bool { return strings.EqualFold(n, t.CurrentNode()) }) {
				in = append(in, t)
			} else {
				out = append(out, t)
			}
		}
		r.Targets, r.Unmasked, r.ReportingNodes = in, append(r.Unmasked, out...), nodes
	}
	return nil
}
