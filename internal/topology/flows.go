package topology

import (
	"context"
	"database/sql"
	"strconv"
)

// Endpoint is what sits behind an FCID in one fabric: the logged-in WWPN,
// the switch port it logged in on, and the ESXi host when it is a host HBA.
type Endpoint struct {
	WWPN, Switch, Port string
	VC, Host, Cluster  string // empty when the WWPN is not a known ESXi HBA (an array port, say)
	VMs                int    // VMs on that host
	Array, FEPort      string // PowerMax serial and front-end port (FA-1D:4) when the WWPN is a known array port
}

// EndpointKey is how SAN Analytics names a flow end: VSAN and FCID.
func EndpointKey(vsan int, fcid string) string { return strconv.Itoa(vsan) + "/" + fcid }

// Endpoints maps every login of a fabric by VSAN and FCID (as flogi reports
// them: 0xNNNNNN). FCIDs are unique inside a fabric and VSAN.
func (s *Snapshot) Endpoints(ctx context.Context, fabric string) (map[string]Endpoint, error) {
	return s.EndpointsAt(ctx, fabric, "")
}

// EndpointsAt is Endpoints for the logins of the site of one switch. Each site
// has its own fabric A and B, and two separate fabrics hand out the same FCIDs
// (domain ids repeat), so a flow seen on a switch is resolved among its own
// site's logins only. sw "" (or a switch with no site) takes the whole fabric.
func (s *Snapshot) EndpointsAt(ctx context.Context, fabric, sw string) (map[string]Endpoint, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT l.vsan, lower(l.fcid), l.wwpn, l.switch, l.port, COALESCE(c.name,''), COALESCE(h.name,''), COALESCE(h.cluster,''),
 COALESCE((SELECT count(*) FROM vms v WHERE v.host_id = h.id), 0),
 COALESCE(pp.array,''), COALESCE(pp.port,'')
FROM fabric_logins l
LEFT JOIN hbas b ON b.wwpn = l.wwpn
LEFT JOIN hosts h ON h.id = b.host_id
LEFT JOIN vcenters c ON c.id = h.vc_id
LEFT JOIN pmax_ports pp ON pp.wwpn = l.wwpn AND pp.array = (SELECT min(p2.array) FROM pmax_ports p2 WHERE p2.wwpn = l.wwpn)
WHERE l.fabric = ?1 AND COALESCE(l.fcid,'') != ''
  AND (?2 = '' OR COALESCE((SELECT x.site FROM switches x WHERE x.name = l.switch),'') = COALESCE((SELECT y.site FROM switches y WHERE y.name = ?2),''))`, fabric, sw)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Endpoint{}
	for rows.Next() {
		var vsan sql.NullInt64
		var fcid string
		var e Endpoint
		if err := rows.Scan(&vsan, &fcid, &e.WWPN, &e.Switch, &e.Port, &e.VC, &e.Host, &e.Cluster, &e.VMs, &e.Array, &e.FEPort); err != nil {
			return nil, err
		}
		k := EndpointKey(int(vsan.Int64), fcid)
		if _, dup := out[k]; !dup {
			out[k] = e
		}
	}
	return out, rows.Err()
}
