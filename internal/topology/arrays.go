package topology

import (
	"context"
	"database/sql"
	"sort"
	"strings"
)

// Arrays (the array pages, docs/arrays.md): every PowerMax array, PowerFlex
// system and NetApp cluster with what the inventory knows about it. A few
// GROUP BY queries over the storage tables; the API keeps the answer per
// snapshot.

// Array platforms, as the capacity and health answers name them.
const (
	PlatPowerMax  = "powermax"
	PlatPowerFlex = "powerflex"
	PlatONTAP     = "ontap"
)

// ArrayInv is one array, system or cluster.
type ArrayInv struct {
	Platform  string // powermax | powerflex | ontap | vast
	Name      string // PowerMax serial, PowerFlex system or NetApp cluster
	Source    string // the Unisphere or PowerFlex source ("harvest" for NetApp)
	Groups    int    // storage groups, PowerFlex pools or NetApp volumes
	Volumes   int    // devices, volumes or NetApp LUNs
	LUNs      int    // of those, the ones ESXi sees
	Bytes     int64  // provisioned size of the volumes
	Hosts     int    // ESXi hosts that see one of its LUNs
	Clusters  int    // their compute clusters
	NoNAA     int    `json:",omitempty"` // NetApp LUNs Harvest gives no serial: which hosts use them is unknown, not none
	Snapshots int    `json:",omitempty"` // PowerFlex snapshots: restore points, not counted in Volumes or LUNs
	Ports     int    // front-end ports (PowerMax), FC LIFs (NetApp), SDSs (PowerFlex)
}

// ArrayInventory lists every array, worst-first ordering is the API's job.
func (s *Snapshot) ArrayInventory(ctx context.Context) ([]ArrayInv, error) {
	by := map[[2]string]*ArrayInv{}
	at := func(plat, name string) *ArrayInv {
		k := [2]string{plat, name}
		if a := by[k]; a != nil {
			return a
		}
		a := &ArrayInv{Platform: plat, Name: name}
		by[k] = a
		return a
	}
	// Each query yields (name, a, b, c, d) numbers; set stores them.
	type q struct {
		plat, sql string
		set       func(a *ArrayInv, src string, n [4]int64)
	}
	qs := []q{
		{PlatPowerMax, `SELECT array, min(source), count(*), count(lun_id), COALESCE(sum(size_bytes),0), 0 FROM pmax_volumes GROUP BY array`,
			func(a *ArrayInv, src string, n [4]int64) {
				a.Source, a.Volumes, a.LUNs, a.Bytes = src, int(n[0]), int(n[1]), n[2]
			}},
		{PlatPowerMax, `SELECT v.array, '', count(DISTINCT g.sg), 0, 0, 0 FROM pmax_vol_sgs g JOIN pmax_volumes v ON v.id = g.volume GROUP BY v.array`,
			func(a *ArrayInv, _ string, n [4]int64) { a.Groups = int(n[0]) }},
		{PlatPowerMax, `SELECT x.array, '', count(*), count(DISTINCT CASE WHEN COALESCE(h.cluster,'') != '' THEN h.vc_id || '/' || h.cluster END), 0, 0 FROM (SELECT DISTINCT array, host_id FROM pmax_sg_hosts) x
JOIN hosts h ON h.id = x.host_id GROUP BY x.array`,
			func(a *ArrayInv, _ string, n [4]int64) { a.Hosts, a.Clusters = int(n[0]), int(n[1]) }},
		{PlatPowerMax, `SELECT array, '', count(*), 0, 0, 0 FROM pmax_ports GROUP BY array`,
			func(a *ArrayInv, _ string, n [4]int64) { a.Ports = int(n[0]) }},

		{PlatPowerFlex, `SELECT system, min(source), count(*), count(lun_id), COALESCE(sum(size_bytes),0), count(DISTINCT pool) FROM pflex_volumes WHERE snapshot = 0 GROUP BY system`,
			func(a *ArrayInv, src string, n [4]int64) {
				a.Source, a.Volumes, a.LUNs, a.Bytes, a.Groups = src, int(n[0]), int(n[1]), n[2], int(n[3])
			}},
		{PlatPowerFlex, `SELECT system, '', count(*), 0, 0, 0 FROM pflex_volumes WHERE snapshot = 1 GROUP BY system`,
			func(a *ArrayInv, _ string, n [4]int64) { a.Snapshots = int(n[0]) }},
		{PlatPowerFlex, `SELECT v.system, '', count(DISTINCT hl.host_id), count(DISTINCT CASE WHEN COALESCE(h.cluster,'') != '' THEN h.vc_id || '/' || h.cluster END), 0, 0 FROM pflex_volumes v
JOIN host_luns hl ON hl.lun_id = v.lun_id JOIN hosts h ON h.id = hl.host_id WHERE v.snapshot = 0 GROUP BY v.system`,
			func(a *ArrayInv, _ string, n [4]int64) { a.Hosts, a.Clusters = int(n[0]), int(n[1]) }},
		// PowerFlex hosts are its SDCs (ESXi hosts, OpenShift nodes, any
		// other host): the count is the SDCs, not the ESXi hosts alone.
		{PlatPowerFlex, `SELECT system, '', count(*), 0, 0, 0 FROM pflex_sdcs GROUP BY system`,
			// The SDC count wins over the ESXi hosts that see its LUNs (one
			// count on the arrays list and the array's "Hosts (SDCs)" tile).
			func(a *ArrayInv, _ string, n [4]int64) {
				if n[0] > 0 {
					a.Hosts = int(n[0])
				}
			}},
		{PlatPowerFlex, `SELECT system, '', count(*), 0, 0, 0 FROM pflex_sds GROUP BY system`,
			func(a *ArrayInv, _ string, n [4]int64) { a.Ports = int(n[0]) }},

		{PlatONTAP, `SELECT cluster, 'harvest', count(*), COALESCE(sum(size_bytes),0), 0, 0 FROM ontap_volumes GROUP BY cluster`,
			func(a *ArrayInv, src string, n [4]int64) { a.Source, a.Groups, a.Bytes = src, int(n[0]), n[1] }},
		{PlatONTAP, `SELECT cluster, 'harvest', count(*), count(lun_id), 0, 0 FROM ontap_luns GROUP BY cluster`,
			func(a *ArrayInv, src string, n [4]int64) { a.Source, a.Volumes, a.LUNs = src, int(n[0]), int(n[1]) }},
		{PlatONTAP, `SELECT l.cluster, '', count(DISTINCT hl.host_id), count(DISTINCT CASE WHEN COALESCE(h.cluster,'') != '' THEN h.vc_id || '/' || h.cluster END), 0, 0 FROM ontap_luns l
JOIN host_luns hl ON hl.lun_id = l.lun_id JOIN hosts h ON h.id = hl.host_id GROUP BY l.cluster`,
			func(a *ArrayInv, _ string, n [4]int64) { a.Hosts, a.Clusters = int(n[0]), int(n[1]) }},
		{PlatONTAP, `SELECT o.cluster, '', count(*), 0, 0, 0 FROM ontap_luns o JOIN luns l ON l.id = o.lun_id WHERE l.kind = '` + KindNoNAA + `' GROUP BY o.cluster`,
			func(a *ArrayInv, _ string, n [4]int64) { a.NoNAA = int(n[0]) }},
		{PlatONTAP, `SELECT cluster, '', count(*), 0, 0, 0 FROM ontap_lifs GROUP BY cluster`,
			func(a *ArrayInv, _ string, n [4]int64) { a.Ports = int(n[0]) }},
	}
	if s.hasTable(ctx, "vast_volumes") {
		qs = append(qs,
			// VAST: block volumes and views are its units; CNodes and DNodes its "ports".
			q{PlatVAST, `SELECT name, source, 0, 0, 0, 0 FROM vast_clusters`,
				func(a *ArrayInv, src string, _ [4]int64) { a.Source = src }},
			q{PlatVAST, `SELECT cluster, min(source), count(*), count(CASE WHEN lun_id IN (SELECT lun_id FROM host_luns) THEN 1 END), COALESCE(sum(size_bytes),0), 0 FROM vast_volumes GROUP BY cluster`,
				func(a *ArrayInv, src string, n [4]int64) {
					a.Source, a.Volumes, a.LUNs, a.Bytes = src, int(n[0]), int(n[1]), n[2]
				}},
			q{PlatVAST, `SELECT cluster, '', count(*), 0, 0, 0 FROM vast_views GROUP BY cluster`,
				func(a *ArrayInv, _ string, n [4]int64) { a.Groups = int(n[0]) }},
			q{PlatVAST, `SELECT v.cluster, '', count(DISTINCT hl.host_id), count(DISTINCT CASE WHEN COALESCE(h.cluster,'') != '' THEN h.vc_id || '/' || h.cluster END), 0, 0 FROM vast_volumes v
JOIN host_luns hl ON hl.lun_id = v.lun_id JOIN hosts h ON h.id = hl.host_id GROUP BY v.cluster`,
				func(a *ArrayInv, _ string, n [4]int64) { a.Hosts, a.Clusters = int(n[0]), int(n[1]) }},
			// Block hosts count too (OpenShift nodes, Linux): VAST's own list.
			q{PlatVAST, `SELECT cluster, '', count(*), 0, 0, 0 FROM vast_hosts GROUP BY cluster`,
				func(a *ArrayInv, _ string, n [4]int64) { a.Hosts = max(a.Hosts, int(n[0])) }},
			q{PlatVAST, `SELECT cluster, '', count(*), 0, 0, 0 FROM vast_nodes GROUP BY cluster`,
				func(a *ArrayInv, _ string, n [4]int64) { a.Ports = int(n[0]) }},
		)
	}
	for _, x := range qs {
		err := s.each(ctx, x.sql, func(rs *sql.Rows) error {
			var name, src string
			var n [4]int64
			if err := rs.Scan(&name, &src, &n[0], &n[1], &n[2], &n[3]); err != nil {
				return err
			}
			if name != "" {
				x.set(at(x.plat, name), src, n)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	out := make([]ArrayInv, 0, len(by))
	for _, a := range by {
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Platform != out[j].Platform {
			return out[i].Platform < out[j].Platform
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// ArrayUnit is one storage group (PowerMax), volume (PowerFlex) or NetApp
// volume ("svm/volume") of an array, with its size and who sees it.
type ArrayUnit struct {
	ID      string // the id its latency series carry: group, volume name, svm/volume
	Pool    string `json:",omitempty"` // PowerFlex pool, NetApp aggregate
	Volumes int    // devices in the group; NetApp LUNs in the volume; 1 for a PowerFlex volume
	Bytes   int64
	Hosts   int // ESXi hosts that see it
	// Claims: VAST, the OpenShift claims (cluster: namespace/claim) on the
	// volume or view, up to 3, and how many in all.
	Claims  []string `json:",omitempty"`
	NClaims int      `json:",omitempty"`
}

// ArrayFEPort is one front-end port and where it logs in to the fabric.
type ArrayFEPort struct {
	Port     string // "FA-1D:4"; NetApp "svm/lif"; PowerFlex SDS name
	Director string `json:",omitempty"` // PowerMax "FA-1D"; NetApp home node
	WWPN     string `json:",omitempty"`
	State    string `json:",omitempty"` // NetApp LIF and PowerFlex SDS state
	Switch   string `json:",omitempty"` // MDS switch it logs in to ("" = no login seen)
	SwPort   string `json:",omitempty"`
	Fabric   string `json:",omitempty"`
}

// ArrayHost is one ESXi host that sees the array's LUNs.
type ArrayHost struct {
	VC, Host, Cluster string
	LUNs              int
}

// ArrayDetail is the inventory side of one array's page.
type ArrayDetail struct {
	ArrayInv
	Units []ArrayUnit
	Ports []ArrayFEPort
	Hosts []ArrayHost // most LUNs first
}

// ArrayPage reads one array; nil when no platform knows the name.
func (s *Snapshot) ArrayPage(ctx context.Context, inv ArrayInv) (*ArrayDetail, error) {
	d := &ArrayDetail{ArrayInv: inv, Units: []ArrayUnit{}, Ports: []ArrayFEPort{}, Hosts: []ArrayHost{}}
	n := inv.Name
	var units, unitHosts, ports, hosts string
	switch inv.Platform {
	case PlatPowerMax:
		units = `SELECT g.sg, '', count(*), COALESCE(sum(v.size_bytes),0) FROM pmax_vol_sgs g JOIN pmax_volumes v ON v.id = g.volume WHERE v.array = ?1 GROUP BY g.sg`
		unitHosts = `SELECT sg, count(*) FROM pmax_sg_hosts WHERE array = ?1 GROUP BY sg`
		ports = `SELECT pp.port, pp.wwpn, '', COALESCE(l.switch,''), COALESCE(l.port,''), COALESCE(l.fabric,'') FROM pmax_ports pp
LEFT JOIN fabric_logins l ON l.wwpn = pp.wwpn WHERE pp.array = ?1 ORDER BY pp.port, l.switch`
		hosts = `SELECT hl.host_id, count(*) FROM pmax_volumes v JOIN host_luns hl ON hl.lun_id = v.lun_id WHERE v.array = ?1 GROUP BY hl.host_id`
	case PlatPowerFlex:
		units = `SELECT name, COALESCE(pool,''), 1, COALESCE(size_bytes,0) FROM pflex_volumes WHERE system = ?1 AND snapshot = 0`
		// A volume's hosts are the SDCs it is mapped to (map-to-all: every SDC).
		unitHosts = `SELECT v.name, CASE WHEN EXISTS (SELECT 1 FROM pflex_maps m WHERE m.volume = v.id AND m.sdc = 'all SDCs (map to all)')
  THEN (SELECT count(*) FROM pflex_sdcs x WHERE x.system = v.system) ELSE v.sdc_count END FROM pflex_volumes v WHERE v.system = ?1 AND v.snapshot = 0`
		ports = `SELECT x.name, '', COALESCE(x.state,''), '', '', COALESCE(p.name,'') FROM pflex_sds x LEFT JOIN pflex_pds p ON p.source = x.source AND p.pd_id = x.pd_id
WHERE x.system = ?1 ORDER BY x.name`
		hosts = `SELECT hl.host_id, count(*) FROM pflex_volumes v JOIN host_luns hl ON hl.lun_id = v.lun_id WHERE v.system = ?1 AND v.snapshot = 0 GROUP BY hl.host_id`
	case PlatONTAP:
		units = `SELECT v.svm || '/' || v.name, COALESCE(v.aggr,''), (SELECT count(*) FROM ontap_luns l WHERE l.cluster = v.cluster AND l.svm = v.svm AND l.volume = v.name),
  COALESCE(v.size_bytes,0) FROM ontap_volumes v WHERE v.cluster = ?1`
		unitHosts = `SELECT l.svm || '/' || l.volume, count(DISTINCT hl.host_id) FROM ontap_luns l JOIN host_luns hl ON hl.lun_id = l.lun_id WHERE l.cluster = ?1 GROUP BY l.svm, l.volume`
		ports = `SELECT x.svm || '/' || x.name, x.wwpn, COALESCE(x.state,''), COALESCE(l.switch,''), COALESCE(l.port,''), COALESCE(l.fabric,'') FROM ontap_lifs x
LEFT JOIN fabric_logins l ON l.wwpn = x.wwpn WHERE x.cluster = ?1 ORDER BY 1, l.switch`
		hosts = `SELECT hl.host_id, count(*) FROM ontap_luns l JOIN host_luns hl ON hl.lun_id = l.lun_id WHERE l.cluster = ?1 GROUP BY hl.host_id`
	case PlatVAST:
		// Units: block volumes (pool = their subsystem view), then the views
		// (pool = their protocols, size = what is written in them).
		units = `SELECT name, COALESCE(view,''), 1, size_bytes FROM vast_volumes WHERE cluster = ?1
UNION ALL SELECT path, COALESCE(protocols,''), 0, COALESCE(quota_used_bytes, used_bytes) FROM vast_views WHERE cluster = ?1`
		unitHosts = `SELECT name, host_count FROM vast_volumes WHERE cluster = ?1`
		ports = `SELECT name, COALESCE(ip,''), COALESCE(state,''), '', '', kind || CASE WHEN COALESCE(box,'') != '' THEN ' ' || box ELSE '' END FROM vast_nodes WHERE cluster = ?1 ORDER BY kind, name`
		hosts = `SELECT hl.host_id, count(*) FROM vast_volumes v JOIN host_luns hl ON hl.lun_id = v.lun_id WHERE v.cluster = ?1 GROUP BY hl.host_id`
	default:
		return nil, nil
	}
	at := map[string]int{}
	err := s.each(ctx, units, func(rs *sql.Rows) error {
		var u ArrayUnit
		if err := rs.Scan(&u.ID, &u.Pool, &u.Volumes, &u.Bytes); err != nil {
			return err
		}
		at[u.ID] = len(d.Units)
		d.Units = append(d.Units, u)
		return nil
	}, n)
	if err != nil {
		return nil, err
	}
	if inv.Platform == PlatVAST && s.hasTable(ctx, "ocp_vast") {
		err = s.each(ctx, `SELECT COALESCE(x.name, o.view_path), p.cluster || ': ' || COALESCE(p.claim, p.name) FROM ocp_vast o JOIN ocp_pvs p ON p.id = o.pv
LEFT JOIN vast_volumes x ON x.id = o.vast_volume WHERE o.cluster = ?1 AND COALESCE(x.name, o.view_path) IS NOT NULL ORDER BY 2`, func(rs *sql.Rows) error {
			var id, claim string
			if err := rs.Scan(&id, &claim); err != nil {
				return err
			}
			if i, ok := at[id]; ok {
				d.Units[i].NClaims++
				if len(d.Units[i].Claims) < 3 {
					d.Units[i].Claims = append(d.Units[i].Claims, claim)
				}
			}
			return nil
		}, n)
		if err != nil {
			return nil, err
		}
	}
	err = s.each(ctx, unitHosts, func(rs *sql.Rows) error {
		var id string
		var h int
		if err := rs.Scan(&id, &h); err != nil {
			return err
		}
		if i, ok := at[id]; ok {
			d.Units[i].Hosts = h
		}
		return nil
	}, n)
	if err != nil {
		return nil, err
	}
	err = s.each(ctx, ports, func(rs *sql.Rows) error {
		var p ArrayFEPort
		var third string
		if err := rs.Scan(&p.Port, &p.WWPN, &third, &p.Switch, &p.SwPort, &p.Fabric); err != nil {
			return err
		}
		switch inv.Platform {
		case PlatPowerMax:
			p.Director = director(p.Port)
		case PlatPowerFlex:
			// No fabric: the SDS's state and its protection domain (in Fabric's place).
			p.State, p.Director, p.Fabric = third, p.Fabric, ""
		case PlatVAST:
			// A CNode or DNode: its management IP (in WWPN's place), state, kind and box.
			p.State, p.Director, p.Fabric, p.WWPN = third, p.Fabric, "", ""
		default:
			p.State = third
		}
		d.Ports = append(d.Ports, p)
		return nil
	}, n)
	if err != nil {
		return nil, err
	}
	if inv.Platform == PlatONTAP {
		// The LIF's home node, for the Front end tab's director column.
		// (the node it is on now, else its home: Target.CurrentNode).
		home := map[string]string{}
		at := "COALESCE(home_node,'')"
		if s.hasColumn(ctx, "ontap_lifs", "node") {
			at = "COALESCE(NULLIF(TRIM(node),''), home_node, '')"
		}
		_ = s.each(ctx, `SELECT svm || '/' || name, `+at+` FROM ontap_lifs WHERE cluster = ?1`, func(rs *sql.Rows) error {
			var k, v string
			if err := rs.Scan(&k, &v); err != nil {
				return err
			}
			home[k] = v
			return nil
		}, n)
		for i := range d.Ports {
			d.Ports[i].Director = home[d.Ports[i].Port]
		}
	}
	// Hosts: LUN counts per host id, then their names.
	per := map[int64]int{}
	err = s.each(ctx, hosts, func(rs *sql.Rows) error {
		var id int64
		var c int
		if err := rs.Scan(&id, &c); err != nil {
			return err
		}
		per[id] = c
		return nil
	}, n)
	if err != nil || len(per) == 0 {
		return d, err
	}
	err = s.each(ctx, `SELECT h.id, c.name, h.name, COALESCE(h.cluster,'') FROM hosts h JOIN vcenters c ON c.id = h.vc_id`, func(rs *sql.Rows) error {
		var id int64
		var h ArrayHost
		if err := rs.Scan(&id, &h.VC, &h.Host, &h.Cluster); err != nil {
			return err
		}
		if c, ok := per[id]; ok {
			h.LUNs = c
			d.Hosts = append(d.Hosts, h)
		}
		return nil
	})
	sort.Slice(d.Hosts, func(i, j int) bool {
		a, b := d.Hosts[i], d.Hosts[j]
		if a.LUNs != b.LUNs {
			return a.LUNs > b.LUNs
		}
		return a.VC+"/"+a.Host < b.VC+"/"+b.Host
	})
	return d, err
}

// director is the director part of a PowerMax port id: "FA-1D:4" -> "FA-1D".
func director(port string) string {
	for i := 0; i < len(port); i++ {
		if port[i] == ':' {
			return port[:i]
		}
	}
	return port
}

// ArraySDC is one SDC (PowerFlex host driver) of a PowerFlex system, with the
// ESXi host SANset matched it to (VC and Host empty: no host matched).
type ArraySDC struct {
	ID, Name, IPs, GUID, State, Version, OS string
	VC, Host, Cluster, How                  string
	// OCPCluster/OCPNode: the OpenShift node the SDC runs on (no ESXi host).
	OCPCluster, OCPNode string
	Volumes             int
}

// ArraySDCs lists a PowerFlex system's SDCs: unmatched first, then by name.
// An older snapshot without the table gives none.
func (s *Snapshot) ArraySDCs(ctx context.Context, system string) ([]ArraySDC, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT x.sdc_id, x.name, COALESCE(x.ips,''), COALESCE(x.guid,''), COALESCE(x.state,''), COALESCE(x.version,''),
COALESCE(x.os,''), COALESCE(v.name,''), COALESCE(h.name,''), COALESCE(h.cluster,''), COALESCE(x.how,''), x.volumes, COALESCE(x.ocp_cluster,''), COALESCE(x.ocp_node,'')
FROM pflex_sdcs x LEFT JOIN hosts h ON h.id = x.host_id LEFT JOIN vcenters v ON v.id = h.vc_id
WHERE x.system = ? COLLATE NOCASE ORDER BY (h.name IS NOT NULL OR x.ocp_node IS NOT NULL), x.name`, system)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	var out []ArraySDC
	for rows.Next() {
		var a ArraySDC
		if err := rows.Scan(&a.ID, &a.Name, &a.IPs, &a.GUID, &a.State, &a.Version, &a.OS, &a.VC, &a.Host, &a.Cluster, &a.How, &a.Volumes, &a.OCPCluster, &a.OCPNode); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
