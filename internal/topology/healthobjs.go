package topology

import (
	"context"
	"database/sql"
)

// HealthObjects lists what the health score rates from the topology alone:
// every ESXi host ("vc/host") with its cluster, and which host runs each VM
// ("vc/vm" -> "vc/host"), for findings that name a VM. Two plain scans.
type HealthObjects struct {
	Hosts   map[string]string // vc/host -> cluster
	VMHosts map[string]string // vc/vm -> vc/host
}

// HealthObjects reads the host list and the VM-to-host map.
func (s *Snapshot) HealthObjects(ctx context.Context) (*HealthObjects, error) {
	out := &HealthObjects{Hosts: map[string]string{}, VMHosts: map[string]string{}}
	err := s.each(ctx, "SELECT c.name || '/' || h.name, COALESCE(h.cluster, '') FROM hosts h JOIN vcenters c ON c.id = h.vc_id", func(rs *sql.Rows) error {
		var k, cl string
		if err := rs.Scan(&k, &cl); err != nil {
			return err
		}
		out.Hosts[k] = cl
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.each(ctx, "SELECT c.name || '/' || v.name, c.name || '/' || v.host_name FROM vms v JOIN vcenters c ON c.id = v.vc_id WHERE v.host_name <> ''", func(rs *sql.Rows) error {
		var vm, h string
		if err := rs.Scan(&vm, &h); err != nil {
			return err
		}
		out.VMHosts[vm] = h
		return nil
	})
	return out, err
}
