package topology

import "context"

// ClusterOf maps ESXi hosts and VMs to their compute cluster, for the slow
// decay report (docs/decay.md): hosts by "vc/host", VMs by "vc/vm" (the
// api's vmKey). Objects with no cluster are left out.
func (s *Snapshot) ClusterOf(ctx context.Context) (hosts, vms map[string]string, err error) {
	hosts, vms = map[string]string{}, map[string]string{}
	rows, err := s.db.QueryContext(ctx, `SELECT c.name, h.name, h.cluster FROM hosts h JOIN vcenters c ON c.id = h.vc_id WHERE h.cluster != ''`)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var vc, h, cl string
		if err := rows.Scan(&vc, &h, &cl); err != nil {
			rows.Close()
			return nil, nil, err
		}
		hosts[vc+"/"+h] = cl
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows, err = s.db.QueryContext(ctx, `SELECT c.name, v.name, v.cluster FROM vms v JOIN vcenters c ON c.id = v.vc_id WHERE v.cluster != ''`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var vc, v, cl string
		if err := rows.Scan(&vc, &v, &cl); err != nil {
			return nil, nil, err
		}
		vms[vc+"/"+v] = cl
	}
	return hosts, vms, rows.Err()
}
