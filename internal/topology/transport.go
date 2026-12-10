package topology

import (
	"context"
	"database/sql"
	"strings"
)

// Transport values of a path row.
const (
	TransportFC      = "fc"
	TransportIP      = "ip"      // PowerFlex SDC, NetApp iSCSI or NVMe/TCP: no HBA, fabric or array ports
	TransportUnknown = "unknown" // not known: no lanes are drawn
)

// WhyUnknownPath is the one line shown for a device whose path type is not known.
const WhyUnknownPath = "path type not known"

// igKey is a NetApp cluster and SVM.
type igKey struct{ cluster, svm string }

// igroupView says, per cluster and SVM, whether Harvest listed igroups at
// all and which WWPNs sit in an FC (fcp or mixed) igroup.
type igroupView struct {
	listed map[igKey]bool
	fc     map[igKey]map[string]bool
}

// igroups reads what the NetApp rows need: Harvest's igroup list (igroup_labels).
// A snapshot without the table (built before it existed) gives none.
func (s *Snapshot) igroups(ctx context.Context, rows []PathRow) igroupView {
	v := igroupView{listed: map[igKey]bool{}, fc: map[igKey]map[string]bool{}}
	var wwpns []string
	seenW, seenK := map[string]bool{}, map[igKey]bool{}
	var keys []igKey
	for _, r := range rows {
		if r.Platform != "netapp" || r.NetApp == nil {
			continue
		}
		k := igKey{r.NetApp.Cluster, r.NetApp.SVM}
		if !seenK[k] {
			seenK[k] = true
			keys = append(keys, k)
		}
		if r.WWPN != "" && !seenW[r.WWPN] {
			seenW[r.WWPN] = true
			wwpns = append(wwpns, r.WWPN)
		}
	}
	if len(keys) == 0 || !s.hasTable(ctx, "ontap_igroups") {
		return v
	}
	for _, k := range keys {
		var n int
		if s.db.QueryRowContext(ctx, "SELECT count(*) FROM ontap_igroups WHERE cluster = ? AND svm = ? LIMIT 1", k.cluster, k.svm).Scan(&n) == nil && n > 0 {
			v.listed[k] = true
		}
	}
	_ = s.eachIn(ctx, "SELECT cluster, svm, initiator FROM ontap_igroups WHERE protocol IN ('fcp','mixed','fc') AND initiator IN (%s)", wwpns, func(rs *sql.Rows) error {
		var k igKey
		var w string
		if err := rs.Scan(&k.cluster, &k.svm, &w); err != nil {
			return err
		}
		if v.fc[k] == nil {
			v.fc[k] = map[string]bool{}
		}
		v.fc[k][w] = true
		return nil
	})
	return v
}

// transportOf says how the host reaches the row's device, and why when it is
// not FC. Both ways, from what the sources say: PowerMax and FC-zoned NetApp
// are FC; PowerFlex is IP; a NetApp LUN whose HBA is in no FC igroup of its
// SVM (Harvest's igroup protocol) is not FC; a device with no record at all
// and an eui. id (PowerFlex, NVMe) is not known; a NetApp LUN whose HBAs are
// zoned only to another vendor's ports is not known either.
func transportOf(r *PathRow, ig igroupView) (string, string) {
	switch r.Platform {
	case "powerflex":
		return TransportIP, ""
	case "powermax":
		return TransportFC, ""
	case "netapp":
		if r.NetApp != nil && r.WWPN != "" {
			k := igKey{r.NetApp.Cluster, r.NetApp.SVM}
			if ig.listed[k] {
				if ig.fc[k][r.WWPN] {
					return TransportFC, ""
				}
				return TransportIP, "iSCSI or NVMe: this HBA is in no FC igroup of " + k.svm
			}
		}
		if len(r.Targets) == 0 && r.otherZoned {
			return TransportUnknown, WhyUnknownPath + ": zoned only to other arrays' ports, no igroup protocol read"
		}
		return TransportFC, ""
	}
	if strings.HasPrefix(r.NAA, "eui.") {
		return TransportUnknown, WhyUnknownPath + ": no PowerFlex or PowerMax record for this device"
	}
	return TransportFC, ""
}

// addTransport sets each row's Transport. A row that is not FC has no HBA,
// no fabric hop and no array ports: the rows of one VM, host and device are
// folded into one without a WWPN (as PowerFlex's), and dropped when another
// HBA of that host does carry the device over FC.
func (s *Snapshot) addTransport(ctx context.Context, rows []PathRow) []PathRow {
	return foldTransport(rows, s.igroups(ctx, rows))
}

func foldTransport(rows []PathRow, ig igroupView) []PathRow {
	type key struct{ vm, vc, host, naa string }
	fc := map[key]bool{}
	for i := range rows {
		r := &rows[i]
		r.Transport, r.TransportWhy = transportOf(r, ig)
		if r.Transport == TransportFC {
			fc[key{r.VM, r.VC, r.Host, r.NAA}] = true
		}
	}
	out := rows[:0]
	seen := map[key]int{}
	for _, r := range rows {
		k := key{r.VM, r.VC, r.Host, r.NAA}
		if r.Transport == TransportFC || r.Platform == "powerflex" && r.WWPN == "" {
			out = append(out, r)
			continue
		}
		if fc[k] {
			continue
		}
		if i, ok := seen[k]; ok {
			out[i].HostSeesLUN = out[i].HostSeesLUN || r.HostSeesLUN
			continue
		}
		seen[k] = len(out)
		r.WWPN, r.Fabric, r.Switch, r.SwitchPort, r.VSAN = "", "", "", "", 0
		r.Targets, r.Unmasked, r.PortGroups, r.FI, r.UCSDomain, r.FISide = nil, nil, nil, "", "", ""
		out = append(out, r)
	}
	return out
}
