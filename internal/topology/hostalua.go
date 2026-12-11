package topology

import "context"

// HostALUA is how one ESXi host's paths (HBA x array port) to its FC devices
// split by ALUA state, from the topology: NetApp paths through a LIF on the
// LUN's own node are active-optimized, through a LIF on another reporting
// node (Selective LUN Map) active-non-optimized; PowerMax is active/active,
// so every live path is active-optimized. Only live paths count.
type HostALUA struct {
	Devices      int // FC devices counted (PowerFlex goes over IP: none)
	Optimized    int // NetApp, LIF on the LUN's node
	NonOptimized int // NetApp, LIF on another reporting node
	Unknown      int // NetApp, LUN or LIF node not known
	ActiveActive int // PowerMax (and other active/active arrays): all optimized
	Live, Total  int
	Capped       bool // more devices than maxDevices: the first ones only
}

// hostALUAMaxDevices caps the devices one host's count reads.
const hostALUAMaxDevices = 400

// HostALUA counts host vc/host's paths by ALUA state (see HostALUA).
func (s *Snapshot) HostALUA(ctx context.Context, vc, host string) (*HostALUA, error) {
	rs, err := s.db.QueryContext(ctx, `
SELECT l.naa, l.kind, COALESCE(h.cluster,''), COALESCE(h.fi,''), COALESCE(b.wwpn,'')
FROM hosts h JOIN vcenters c ON c.id = h.vc_id JOIN host_luns hl ON hl.host_id = h.id JOIN luns l ON l.id = hl.lun_id
LEFT JOIN hbas b ON b.host_id = h.id
WHERE c.name = ? AND h.name = ? ORDER BY l.naa, b.wwpn`, vc, host)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := &HostALUA{}
	var rows []PathRow
	devs := map[string]bool{}
	for rs.Next() {
		var naa, kind, cl, fi, w string
		if err := rs.Scan(&naa, &kind, &cl, &fi, &w); err != nil {
			return nil, err
		}
		if !devs[naa] && len(devs) >= hostALUAMaxDevices {
			out.Capped = true
			continue
		}
		devs[naa] = true
		if w == "" {
			continue
		}
		rows = append(rows, PathRow{VC: vc, Host: host, Cluster: cl, FI: fi, WWPN: w, NAA: naa, Via: "masked", LUNKind: kind, HostSeesLUN: true})
	}
	if err := rs.Err(); err != nil {
		return nil, err
	}
	rs.Close()
	if len(rows) == 0 {
		return out, nil
	}
	rows, err = s.enrichPaths(ctx, rows)
	if err != nil {
		return nil, err
	}
	for _, c := range CountPaths(rows) {
		out.Devices++
		out.Total += c.Total
		out.Live += c.Live
		switch c.Policy {
		case PolicyALUA:
			out.Optimized += c.Optimized
			out.NonOptimized += c.NonOptimized
			out.Unknown += c.Unknown
		case PolicyActiveActive:
			out.ActiveActive += c.Live
		}
	}
	return out, nil
}
