package topology

import (
	"context"
	"strings"
)

// PlanNames are the names a change plan can mention, keyed by lower case.
type PlanNames struct {
	Hosts    map[string][]string // host name -> vc/name refs (a name can repeat across vCenters)
	Clusters map[string][]string // cluster -> vc/host refs
	Switches map[string]string   // switch -> its name as stored
	Fabric   map[string]string   // switch as stored -> fabric
	Fabrics  map[string]string   // fabric -> as stored
	Domains  map[string]string   // UCS domain -> as stored
	// ArrayPorts: PowerMax front-end port id, upper case ("FA-2D:4") -> arrays that have it.
	ArrayPorts map[string][]string
	Arrays     map[string]bool // PowerMax array serials
	Targets    map[string]bool // WWPNs zoned with a host that are not host HBAs (array ports, NetApp LIFs)
	// HostProblems are hosts that already have an HBA logged out or unzoned.
	HostProblems map[string][]string // vc/name -> details
}

// PlanNames loads every host, cluster, switch, fabric and UCS domain name.
func (s *Snapshot) PlanNames(ctx context.Context) (*PlanNames, error) {
	n := &PlanNames{Hosts: map[string][]string{}, Clusters: map[string][]string{}, Switches: map[string]string{},
		Fabric: map[string]string{}, Fabrics: map[string]string{}, Domains: map[string]string{}, HostProblems: map[string][]string{},
		ArrayPorts: map[string][]string{}, Arrays: map[string]bool{}, Targets: map[string]bool{}}
	rows, err := s.db.QueryContext(ctx, `SELECT c.name, h.name, COALESCE(h.cluster,'') FROM hosts h JOIN vcenters c ON c.id = h.vc_id ORDER BY c.name, h.name`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var vc, name, cl string
		if err := rows.Scan(&vc, &name, &cl); err != nil {
			rows.Close()
			return nil, err
		}
		ref := vc + "/" + name
		ln := strings.ToLower(name)
		n.Hosts[ln] = append(n.Hosts[ln], ref)
		if short, _, ok := strings.Cut(ln, "."); ok && short != "" {
			n.Hosts[short] = append(n.Hosts[short], ref) // plans say esx0001, not esx0001.corp.local
		}
		if cl != "" {
			n.Clusters[strings.ToLower(cl)] = append(n.Clusters[strings.ToLower(cl)], ref)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	pairs := func(q string, f func(a, b string)) error {
		rows, err := s.db.QueryContext(ctx, q)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var a, b string
			if err := rows.Scan(&a, &b); err != nil {
				return err
			}
			f(a, b)
		}
		return rows.Err()
	}
	if err := pairs(`SELECT name, fabric FROM switches`, func(sw, fab string) {
		n.Switches[strings.ToLower(sw)] = sw
		n.Fabric[sw] = fab
		n.Fabrics[strings.ToLower(fab)] = fab
	}); err != nil {
		return nil, err
	}
	if err := pairs(`SELECT DISTINCT domain, '' FROM ucs_vhbas`, func(d, _ string) { n.Domains[strings.ToLower(d)] = d }); err != nil {
		return nil, err
	}
	if err := pairs(`SELECT array, port FROM pmax_ports ORDER BY array, port`, func(a, p string) {
		n.Arrays[a] = true
		up := strings.ToUpper(p)
		n.ArrayPorts[up] = append(n.ArrayPorts[up], a)
	}); err != nil {
		return nil, err
	}
	if err := pairs(`SELECT DISTINCT wwpn, '' FROM zone_members WHERE wwpn NOT IN (SELECT wwpn FROM hbas)`, func(w, _ string) { n.Targets[strings.ToLower(w)] = true }); err != nil {
		return nil, err
	}
	if err := pairs(`SELECT COALESCE(vc,'') || '/' || object, detail FROM issues WHERE kind IN ('hba_not_logged_in','hba_not_zoned')`, func(ref, d string) {
		n.HostProblems[ref] = append(n.HostProblems[ref], d)
	}); err != nil {
		return nil, err
	}
	return n, nil
}
