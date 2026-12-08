package topology

// Reads for What if placement inside one vCenter (docs/whatif.md, docs/sites.md):
// which storage the vCenter's hosts already reach, and which datastore
// clusters the compute cluster's hosts mount.

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"
	"strings"
)

// WIPlaceScope is where a new workload for a compute cluster may go: its
// vCenters and their site.
type WIPlaceScope struct {
	VCenters []string
	Site     string // "" = no sites, or the hosts' vCenters are at several
}

// WIScope is the vCenters (and their site) of the given hosts.
func (s *Snapshot) WIScope(ctx context.Context, hosts []int64) (WIPlaceScope, error) {
	var out WIPlaceScope
	if len(hosts) == 0 {
		return out, nil
	}
	b, _ := json.Marshal(hosts)
	sites := map[string]bool{}
	err := s.each(ctx, `SELECT DISTINCT c.name, c.site FROM hosts h JOIN vcenters c ON c.id = h.vc_id
WHERE h.id IN (SELECT value FROM json_each(?)) ORDER BY c.name`, func(rs *sql.Rows) error {
		var vc, site string
		if err := rs.Scan(&vc, &site); err != nil {
			return err
		}
		out.VCenters = append(out.VCenters, vc)
		sites[site] = true
		return nil
	}, string(b))
	if len(sites) == 1 {
		for k := range sites {
			out.Site = k
		}
	}
	return out, err
}

// WIReachRow is one storage system the vCenter's hosts reach.
type WIReachRow struct {
	Platform string // powermax | netapp | powerflex
	System   string // PowerMax array id, ONTAP cluster, PowerFlex system
	Site     string
	// VCHosts: hosts of the vCenter(s) that see a device on it;
	// ClusterHosts: of those, hosts of the compute cluster.
	VCHosts, ClusterHosts int
}

// WIReach lists the storage systems that hosts of the given vCenters see a
// device on, with how many of the cluster's own hosts do.
func (s *Snapshot) WIReach(ctx context.Context, vcs []string, hosts []int64) ([]WIReachRow, error) {
	if len(vcs) == 0 {
		return nil, nil
	}
	vb, _ := json.Marshal(vcs)
	hb, _ := json.Marshal(hosts)
	q := `WITH vh AS (SELECT h.id FROM hosts h JOIN vcenters c ON c.id = h.vc_id WHERE c.name IN (SELECT value FROM json_each(?))),
ch AS (SELECT value AS id FROM json_each(?)),
sys AS (SELECT m.lun_id AS lun_id, 'powermax' AS kind, m.array AS name FROM pmax_volumes m WHERE m.lun_id IS NOT NULL
  UNION SELECT f.lun_id, 'powerflex', f.system FROM pflex_volumes f WHERE f.lun_id IS NOT NULL
  UNION SELECT o.lun_id, 'netapp', o.cluster FROM ontap_luns o WHERE o.lun_id IS NOT NULL),
seen AS (SELECT DISTINCT x.kind, x.name, hl.host_id FROM host_luns hl JOIN sys x ON x.lun_id = hl.lun_id WHERE hl.host_id IN (SELECT id FROM vh))
SELECT kind, name, count(*), sum(host_id IN (SELECT id FROM ch)) FROM seen GROUP BY kind, name`
	var out []WIReachRow
	err := s.each(ctx, q, func(rs *sql.Rows) error {
		var r WIReachRow
		if err := rs.Scan(&r.Platform, &r.System, &r.VCHosts, &r.ClusterHosts); err != nil {
			return err
		}
		out = append(out, r)
		return nil
	}, string(vb), string(hb))
	if err != nil {
		return nil, err
	}
	kinds := map[string]string{"powermax": SiteArray, "netapp": SiteONTAP, "powerflex": SitePFlex}
	maps := map[string]map[string]string{}
	for i := range out {
		k := kinds[out[i].Platform]
		if maps[k] == nil {
			maps[k] = s.SiteMap(ctx, k)
		}
		out[i].Site = maps[k][out[i].System]
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ClusterHosts != out[j].ClusterHosts {
			return out[i].ClusterHosts > out[j].ClusterHosts
		}
		return out[i].System < out[j].System
	})
	return out, nil
}

// WIDSCluster is one datastore cluster (or a lone datastore's own group) the
// compute cluster could use.
type WIDSCluster struct {
	VC, Name   string
	Datastores int
	// Mounted: datastores every host of the compute cluster sees.
	Mounted   int
	SizeBytes int64
	VMs       int
	// Systems: the storage under its datastores, "platform\x00system".
	Systems []string
	// Lone: no datastore cluster; Name stands for its loose datastores.
	Lone bool `json:",omitempty"`
}

// WIDSClusters lists the datastore clusters of the vCenters that the
// compute cluster's hosts mount at least one datastore of, most mounted first.
func (s *Snapshot) WIDSClusters(ctx context.Context, vcs []string, hosts []int64) ([]WIDSCluster, error) {
	if len(vcs) == 0 || len(hosts) == 0 {
		return nil, nil
	}
	vb, _ := json.Marshal(vcs)
	hb, _ := json.Marshal(hosts)
	q := `WITH ch AS (SELECT value AS id FROM json_each(?)),
ds AS (SELECT d.id, c.name AS vc, COALESCE(NULLIF(d.ds_cluster,''), '') AS dsc, d.naa, COALESCE(d.size_bytes,0) AS size
  FROM datastores d JOIN vcenters c ON c.id = d.vc_id WHERE c.name IN (SELECT value FROM json_each(?)) AND d.naa IS NOT NULL AND d.naa <> ''),
m AS (SELECT ds.id, (SELECT count(*) FROM host_luns hl JOIN luns l ON l.id = hl.lun_id WHERE l.naa = ds.naa AND hl.host_id IN (SELECT id FROM ch)) AS seen FROM ds)
SELECT ds.vc, ds.dsc, ds.naa, ds.size, m.seen,
  (SELECT count(*) FROM vm_datastores v WHERE v.ds_id = ds.id),
  COALESCE((SELECT 'powermax' || char(0) || p.array FROM pmax_volumes p JOIN luns l ON l.id = p.lun_id WHERE l.naa = ds.naa LIMIT 1),
    (SELECT 'powerflex' || char(0) || f.system FROM pflex_volumes f JOIN luns l ON l.id = f.lun_id WHERE l.naa = ds.naa LIMIT 1),
    (SELECT 'netapp' || char(0) || o.cluster FROM ontap_luns o JOIN luns l ON l.id = o.lun_id WHERE l.naa = ds.naa LIMIT 1), '')
FROM ds JOIN m ON m.id = ds.id WHERE m.seen > 0`
	type key struct{ vc, name string }
	agg := map[key]*WIDSCluster{}
	sysSeen := map[key]map[string]bool{}
	var order []key
	err := s.each(ctx, q, func(rs *sql.Rows) error {
		var vc, dsc, naa, sys string
		var size int64
		var seen, vms int
		if err := rs.Scan(&vc, &dsc, &naa, &size, &seen, &vms, &sys); err != nil {
			return err
		}
		lone := dsc == ""
		if lone { // datastores outside a cluster, grouped by the storage under them
			dsc = "Datastores outside a cluster"
			if _, n, ok := strings.Cut(sys, "\x00"); ok {
				dsc += " on " + n
			}
		}
		k := key{vc, dsc}
		c := agg[k]
		if c == nil {
			c = &WIDSCluster{VC: vc, Name: dsc, Lone: lone}
			agg[k], sysSeen[k] = c, map[string]bool{}
			order = append(order, k)
		}
		c.Datastores++
		if seen >= len(hosts) {
			c.Mounted++
		}
		c.SizeBytes += size
		c.VMs += vms
		if sys != "" && !sysSeen[k][sys] {
			sysSeen[k][sys] = true
			c.Systems = append(c.Systems, sys)
		}
		return nil
	}, string(hb), string(vb))
	if err != nil {
		return nil, err
	}
	out := make([]WIDSCluster, 0, len(order))
	for _, k := range order {
		sort.Strings(agg[k].Systems)
		out = append(out, *agg[k])
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.Mounted == a.Datastores) != (b.Mounted == b.Datastores) {
			return a.Mounted == a.Datastores
		}
		if a.Mounted != b.Mounted {
			return a.Mounted > b.Mounted
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	return out, nil
}
