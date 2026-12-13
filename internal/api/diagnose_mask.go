package api

import (
	"context"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// LUN masking: the array presents a device only to the HBAs in the
// initiator groups it is mapped to (NetApp igroups on the LUN's maps,
// PowerMax initiator groups of its storage groups' masking views). An HBA
// that is zoned and logged in but left out of those groups loses every
// path to the device at once. maskingCheck says so, only when another of
// the host's HBAs IS presented (the groups are read and complete for this
// device), so missing or partial group data never blames masking.

// presentedTo: per HBA WWPN (lowercase hex) of the device's rows, whether
// the array presents the device to it, and the groups that do present it.
// known is false when the snapshot has no masking data for the device.
func presentedTo(ctx context.Context, t *topology.Snapshot, vc, host string, rows []topology.PathRow) (pres map[string]bool, groups []string, known bool) {
	var na *topology.NALUN
	var array string
	var sgs []string
	wwpns := map[string]bool{}
	for _, r := range rows {
		if w := hexWWPN(r.WWPN); w != "" {
			wwpns[w] = true
		}
		if r.NetApp != nil && na == nil && !r.NetApp.NVMe {
			na = r.NetApp
		}
		if r.Array != "" && len(r.StorageGroups) > 0 && array == "" {
			array, sgs = r.Array, r.StorageGroups
		}
	}
	// The host's other HBAs zoned to the same array: an HBA the array
	// stopped presenting the device to has no path row for it any more.
	zoned := func(q string, args ...any) {
		r, err := t.Rows(ctx, `SELECT DISTINCT h.wwpn AS w FROM hbas h JOIN hosts ho ON ho.id = h.host_id JOIN vcenters v ON v.id = ho.vc_id
 JOIN zone_members a ON a.wwpn = h.wwpn JOIN zone_members b ON b.zone_id = a.zone_id `+q, append([]any{vc, host}, args...)...)
		if err != nil {
			return
		}
		for _, x := range r {
			if w := hexWWPN(rowStr(x, "w")); w != "" {
				wwpns[w] = true
			}
		}
	}
	switch {
	case na != nil && t.HasTable(ctx, "ontap_lifs"):
		zoned(`JOIN ontap_lifs l ON l.wwpn = b.wwpn WHERE v.name = ? AND ho.name = ? AND l.cluster = ? AND l.svm = ?`, na.Cluster, na.SVM)
	case array != "" && t.HasTable(ctx, "pmax_ports"):
		zoned(`JOIN pmax_ports p ON p.wwpn = b.wwpn WHERE v.name = ? AND ho.name = ? AND p.array = ?`, array)
	}
	if len(wwpns) < 2 {
		return nil, nil, false
	}
	members := map[string]bool{}
	switch {
	case na != nil && t.HasTable(ctx, "ontap_lun_maps") && t.HasTable(ctx, "ontap_igroups"):
		r, err := t.Rows(ctx, `SELECT DISTINCT m.igroup AS g, replace(lower(i.initiator), ':', '') AS w FROM ontap_lun_maps m
 LEFT JOIN ontap_igroups i ON i.cluster = m.cluster AND i.svm = m.svm AND i.igroup = m.igroup
 WHERE m.cluster = ? AND m.svm = ? AND m.volume = ? AND (m.lun = ? OR '/vol/' || m.volume || '/' || m.lun = ?)`,
			na.Cluster, na.SVM, na.Volume, na.LUN, na.LUN)
		if err != nil || len(r) == 0 {
			return nil, nil, false
		}
		groups = collectMembers(r, members)
	case array != "" && t.HasTable(ctx, "pmax_mviews") && t.HasTable(ctx, "pmax_ig_wwpns"):
		q := `SELECT DISTINCT v.ig AS g, replace(lower(i.wwpn), ':', '') AS w FROM pmax_mviews v
 LEFT JOIN pmax_ig_wwpns i ON i.array = v.array AND i.ig = v.ig WHERE v.array = ? AND v.sg IN (?` + strings.Repeat(",?", len(sgs)-1) + `)`
		args := []any{array}
		for _, g := range sgs {
			args = append(args, g)
		}
		r, err := t.Rows(ctx, q, args...)
		if err != nil || len(r) == 0 {
			return nil, nil, false
		}
		groups = collectMembers(r, members)
	default:
		return nil, nil, false
	}
	pres = map[string]bool{}
	for w := range wwpns {
		pres[w] = members[w]
	}
	return pres, groups, true
}

func collectMembers(r []map[string]any, members map[string]bool) []string {
	seen := map[string]bool{}
	var groups []string
	for _, x := range r {
		if g := rowStr(x, "g"); g != "" && !seen[g] {
			seen[g] = true
			groups = append(groups, g)
		}
		if w := rowStr(x, "w"); w != "" {
			members[w] = true
		}
	}
	sort.Strings(groups)
	return groups
}

func hexWWPN(w string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(w)), ":", "")
}

// maskingCheck is the "Masking" check for one device of the VM: bad when
// the array leaves out one of the host's HBAs that are zoned to it while
// presenting the device to another of them. nil when it cannot tell.
func maskingCheck(ctx context.Context, t *topology.Snapshot, vc, host string, paths []topology.PathRow, naa string) *Check {
	var rows []topology.PathRow
	for _, r := range paths {
		if strings.EqualFold(r.NAA, naa) && r.WWPN != "" && len(r.Targets) > 0 {
			rows = append(rows, r)
		}
	}
	pres, groups, known := presentedTo(ctx, t, vc, host, rows)
	if !known {
		return nil
	}
	var out, in []string
	for w, ok := range pres {
		if ok {
			in = append(in, w)
		} else {
			out = append(out, w)
		}
	}
	if len(in) == 0 {
		return nil // nothing presented at all: the groups are not read for it, not masking
	}
	gs := strings.Join(groups, ", ")
	if len(out) == 0 {
		return &Check{Label: "Masking", State: "ok", Note: "presented to every HBA of the host (" + gs + ")"}
	}
	sort.Strings(out)
	for i, w := range out {
		out[i] = colonWWPN(w)
	}
	return &Check{Label: "Masking", State: "bad", Note: "not presented to HBA " + strings.Join(out, ", ") +
		": it is zoned to the array but not in the initiator group (" + gs + ") that holds the host's other HBA"}
}

// colonWWPN writes a 16-digit hex WWPN in colon form.
func colonWWPN(w string) string {
	if len(w) != 16 {
		return w
	}
	var b strings.Builder
	for i := 0; i < 16; i += 2 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(w[i : i+2])
	}
	return b.String()
}
