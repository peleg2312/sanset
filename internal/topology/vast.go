package topology

import (
	"fmt"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/vast"
)

// VAST Data clusters (internal/sources/vast, docs/vendor/vast.md): the
// cluster with its capacity and nodes, its views (NFS/SMB/S3/block) with
// quotas, its block volumes (NVMe/TCP namespaces) linked to the ESXi device
// eui.<NGUID>, and the block hosts each volume is mapped to. No schema bump:
// a reader of an older snapshot checks the tables exist (hasTable).
const vastSchema = `
CREATE TABLE vast_clusters (source TEXT NOT NULL, name TEXT NOT NULL, guid TEXT, psnt TEXT, version TEXT, api TEXT, state TEXT,
  physical_bytes INTEGER NOT NULL DEFAULT 0, physical_used_bytes INTEGER NOT NULL DEFAULT 0,
  logical_bytes INTEGER NOT NULL DEFAULT 0, logical_used_bytes INTEGER NOT NULL DEFAULT 0, drr REAL NOT NULL DEFAULT 0,
  cnodes INTEGER NOT NULL DEFAULT 0, dnodes INTEGER NOT NULL DEFAULT 0, nodes_down INTEGER NOT NULL DEFAULT 0,
  mapping TEXT, collected TEXT, PRIMARY KEY (source));
CREATE TABLE vast_nodes (cluster TEXT NOT NULL, kind TEXT NOT NULL, name TEXT NOT NULL, ip TEXT, state TEXT, box TEXT, up INTEGER NOT NULL);
CREATE TABLE vast_views (cluster TEXT NOT NULL, view_id TEXT, path TEXT NOT NULL, name TEXT, tenant TEXT, protocols TEXT,
  used_bytes INTEGER NOT NULL DEFAULT 0, quota_hard_bytes INTEGER, quota_used_bytes INTEGER);
CREATE INDEX vast_views_cluster ON vast_views(cluster);
CREATE TABLE vast_volumes (id INTEGER PRIMARY KEY, source TEXT NOT NULL, cluster TEXT NOT NULL, vol_id TEXT NOT NULL, name TEXT NOT NULL,
  nguid TEXT, uuid TEXT, view TEXT, tenant TEXT, size_bytes INTEGER NOT NULL DEFAULT 0, used_bytes INTEGER NOT NULL DEFAULT 0,
  state TEXT, host_count INTEGER NOT NULL DEFAULT 0, lun_id INTEGER, form TEXT);
CREATE INDEX vast_volumes_lun ON vast_volumes(lun_id);
CREATE INDEX vast_volumes_cluster ON vast_volumes(cluster, name);
CREATE TABLE vast_hosts (cluster TEXT NOT NULL, host_ref TEXT NOT NULL, name TEXT NOT NULL, nqn TEXT, tenant TEXT, os TEXT,
  host_id INTEGER, volumes INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (cluster, host_ref)) WITHOUT ROWID;
CREATE TABLE vast_maps (volume INTEGER NOT NULL, host TEXT NOT NULL, PRIMARY KEY (volume, host)) WITHOUT ROWID;
CREATE TABLE vast_quotas (source TEXT NOT NULL, cluster TEXT NOT NULL, quota_id TEXT, path TEXT NOT NULL, tenant TEXT,
  hard_bytes INTEGER, used_bytes INTEGER NOT NULL DEFAULT 0);
CREATE INDEX vast_quotas_path ON vast_quotas(path);
-- OpenShift PVs of the VAST CSI drivers (ocp.VASTRef) and the VAST object
-- each is on: a block volume (vast_volume) or a directory (path) with its
-- view and quota. source/cluster are the VAST source and cluster found.
CREATE TABLE ocp_vast (pv INTEGER PRIMARY KEY, kind TEXT NOT NULL, want_cluster TEXT, path TEXT, root TEXT, volume TEXT,
  volume_id TEXT, nguid TEXT, quota_id TEXT, view_id TEXT, tenant TEXT, vip_pool TEXT, subsystem TEXT, protocol TEXT,
  source TEXT, cluster TEXT, vast_volume INTEGER, view_path TEXT, quota_path TEXT, why TEXT);
CREATE INDEX ocp_vast_volume ON ocp_vast(vast_volume);
`

// PlatVAST is the platform name of a VAST cluster on the array pages.
const PlatVAST = "vast"

// VASTKey is the LUN list id of a VAST volume with no NGUID or UUID:
// "vast.<cluster>:<volume id>".
func VASTKey(cluster, volID string) string { return "vast." + cluster + ":" + volID }

// buildVAST stores the clusters and links each block volume to the device a
// host lists for it (eui.<NGUID>, also byte-swapped, or bare hex). A volume
// no host lists gets a LUN row of its own: "no host" when VAST maps it to no
// host (nothing can use it), "not known" when it is mapped to hosts SANset
// does not see (Linux, OpenShift nodes): never offered as safe to remove.
func buildVAST(w *writer, st *Stats, in []*vast.Inventory, lunID map[string]int64) {
	if len(in) == 0 {
		return
	}
	sort.Slice(in, func(i, j int) bool { return in[i].Name < in[j].Name })
	next := int64(0)
	linked, total := 0, 0
	seenCluster := map[string]string{}
	guidCluster := map[string]string{} // cluster GUID -> shown name: one cluster reached by two sources
	seenVol := map[string]map[string]bool{}
	for _, inv := range in {
		cl := inv.Cluster
		same := false
		if c0, ok := guidCluster[inv.GUID]; ok && inv.GUID != "" {
			// The same cluster through a second source: it only fills what the first lacks.
			cl, same = c0, true
			w.issue("duplicate_object", "", inv.Name, fmt.Sprintf("VAST cluster %s (GUID %s) is also read by source %s: counted once", inv.Cluster, inv.GUID, seenCluster[c0]))
		} else if prev, dup := seenCluster[cl]; dup {
			// Two sources name their clusters alike (two sites): keep both apart.
			cl = cl + " (" + inv.Name + ")"
			w.issue("duplicate_object", "", inv.Name, fmt.Sprintf("VAST cluster name %s is also used by source %s: shown as %s", inv.Cluster, prev, cl))
		}
		if !same {
			seenCluster[cl] = inv.Name
			if inv.GUID != "" {
				guidCluster[inv.GUID] = cl
			}
		}
		if !same {
			down := 0
			for _, n := range inv.CNodes {
				if !vast.NodeUp(n.State) {
					down++
				}
				w.exec("INSERT INTO vast_nodes(cluster,kind,name,ip,state,box,up) VALUES(?,?,?,?,?,?,?)", cl, "cnode", firstOf(n.Name, n.ID), n.IP, n.State, n.Box, boolInt(vast.NodeUp(n.State)))
			}
			for _, n := range inv.DNodes {
				if !vast.NodeUp(n.State) {
					down++
				}
				w.exec("INSERT INTO vast_nodes(cluster,kind,name,ip,state,box,up) VALUES(?,?,?,?,?,?,?)", cl, "dnode", firstOf(n.Name, n.ID), n.IP, n.State, n.Box, boolInt(vast.NodeUp(n.State)))
			}
			c := inv.Capacity
			w.exec(`INSERT OR REPLACE INTO vast_clusters(source,name,guid,psnt,version,api,state,physical_bytes,physical_used_bytes,logical_bytes,logical_used_bytes,drr,cnodes,dnodes,nodes_down,mapping,collected)
	VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, inv.Name, cl, inv.GUID, inv.PSNT, inv.Version, inv.API, inv.State, c.PhysicalBytes, c.PhysicalUsedBytes,
				c.LogicalBytes, c.LogicalUsedBytes, c.DRR, len(inv.CNodes), len(inv.DNodes), down, inv.Mapping, inv.Collected.UTC().Format("2006-01-02T15:04:05Z"))
			quota := map[string]vast.Quota{}
			for _, q := range inv.Quotas {
				quota[strings.TrimRight(q.Path, "/")] = q
			}
			for _, v := range inv.Views {
				q, ok := quota[strings.TrimRight(v.Path, "/")]
				var hard, used any
				if ok {
					hard, used = zeroNull(q.HardBytes), q.UsedBytes
				}
				w.exec("INSERT INTO vast_views(cluster,view_id,path,name,tenant,protocols,used_bytes,quota_hard_bytes,quota_used_bytes) VALUES(?,?,?,?,?,?,?,?,?)",
					cl, v.ID, firstOf(v.Path, v.Name), v.Name, v.Tenant, strings.Join(v.Protocols, ","), v.UsedBytes, hard, used)
			}
			for _, q := range inv.Quotas {
				w.exec("INSERT INTO vast_quotas(source,cluster,quota_id,path,tenant,hard_bytes,used_bytes) VALUES(?,?,?,?,?,?,?)",
					inv.Name, cl, nullable(q.ID), strings.TrimRight(q.Path, "/"), q.Tenant, zeroNull(q.HardBytes), q.UsedBytes)
			}
		}
		hostName := map[string]string{}
		for _, h := range inv.Hosts {
			hostName[h.ID] = firstOf(h.Name, h.ID)
			w.exec("INSERT OR IGNORE INTO vast_hosts(cluster,host_ref,name,nqn,tenant,os,volumes) VALUES(?,?,?,?,?,?,?)", cl, h.ID, firstOf(h.Name, h.ID), h.NQN, h.Tenant, h.OS, h.Volumes)
		}
		seen := seenVol[cl]
		if seen == nil {
			seen = map[string]bool{}
			seenVol[cl] = seen
		}
		for _, v := range inv.Volumes {
			if seen[v.ID] {
				if !same {
					w.issue("duplicate_object", "", inv.Name+"/"+v.ID, "VAST volume listed twice in the inventory: one kept")
				}
				continue
			}
			seen[v.ID] = true
			next++
			total++
			var lun any
			form := ""
			ids := v.DeviceIDs()
			for i, id := range ids {
				if l, ok := lunID[id]; ok {
					lun, form = l, formName(i)
					break
				}
				if l, ok := lunID["naa."+strings.TrimPrefix(id, "eui.")]; ok && len(id) == 36 {
					lun, form = l, formName(i)+", bare id"
					break
				}
			}
			mapped := len(v.Hosts) > 0 || v.HostCount > 0
			if lun != nil {
				linked++
			} else {
				key := VASTKey(cl, v.ID)
				kind := KindNoNAA
				if len(ids) > 0 {
					key = ids[0]
				}
				if !mapped && inv.Mapping != "" {
					kind = KindNoHost
				}
				if l, dup := lunID[key]; dup {
					lun = l
				} else {
					id := int64(len(lunID) + 1)
					lunID[key] = id
					w.exec("INSERT INTO luns(id,naa,kind,rdm_no_hosts,host_count,datastore_count,rdm_vm_count) VALUES(?,?,?,0,0,0,0)", id, key, kind)
					st.LUNs++
					lun = id
				}
			}
			w.exec(`INSERT INTO vast_volumes(id,source,cluster,vol_id,name,nguid,uuid,view,tenant,size_bytes,used_bytes,state,host_count,lun_id,form)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, next, inv.Name, cl, v.ID, v.Name, v.NGUID, v.UUID, v.View, v.Tenant, v.SizeBytes, v.UsedBytes, v.State,
				max(len(v.Hosts), v.HostCount), lun, nullable(form))
			for _, h := range v.Hosts {
				w.exec("INSERT OR IGNORE INTO vast_maps(volume,host) VALUES(?,?)", next, firstOf(hostName[h], h))
			}
		}
	}
	// A block host is an ESXi host when its name (or the host name in its
	// NQN, nqn.2014-08.com.vmware:nvme:<host>) is the host's name, short or full.
	w.exec(`UPDATE vast_hosts SET host_id = (SELECT h.id FROM hosts h WHERE lower(h.name) = lower(vast_hosts.name)
  OR lower(h.name) LIKE lower(vast_hosts.name) || '.%' OR lower(vast_hosts.name) LIKE lower(h.name) || '.%'
  OR (instr(lower(vast_hosts.nqn), 'nvme:') > 0 AND (lower(h.name) = lower(substr(vast_hosts.nqn, instr(lower(vast_hosts.nqn), 'nvme:') + 5))
      OR lower(h.name) LIKE lower(substr(vast_hosts.nqn, instr(lower(vast_hosts.nqn), 'nvme:') + 5)) || '.%'))
  ORDER BY h.id LIMIT 1)`)
	st.VASTVolumes, st.VASTLinked = total, linked
	msg := fmt.Sprintf("%d VAST volumes, %d linked to a host's eui.* device", total, linked)
	if total > linked {
		msg += fmt.Sprintf("; %d not listed by any ESXi host (mapped to other hosts, or to none)", total-linked)
	}
	w.issue("vast_volumes", "", "", msg)
}

func formName(i int) string {
	return [...]string{"nguid", "nguid byte-swapped", "uuid", "uuid byte-swapped"}[min(i, 3)]
}

func firstOf(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

func zeroNull(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}

// vastLanes turns the path rows of VAST block devices into one row per VM
// and device with WWPN "": hosts reach VAST over NVMe/TCP, not through a
// fabric, so the FC pass's per-HBA rows (and its "host does not see" lines
// judged by HBA) do not apply. Runs after buildVAST, before markFabrics.
func vastLanes(w *writer) {
	for _, q := range []string{
		`CREATE TEMP TABLE vast_luns (id INTEGER PRIMARY KEY)`,
		`INSERT OR IGNORE INTO vast_luns SELECT DISTINCT lun_id FROM vast_volumes WHERE lun_id IS NOT NULL
  AND lun_id NOT IN (SELECT lun_id FROM pmax_volumes WHERE lun_id IS NOT NULL)
  AND lun_id NOT IN (SELECT lun_id FROM pflex_volumes WHERE lun_id IS NOT NULL)`,
		`DELETE FROM vm_paths WHERE lun_id IN (SELECT id FROM vast_luns)`,
		`INSERT OR IGNORE INTO vm_paths(vm_id,lun_id,via,host_id,wwpn,host_sees_lun)
SELECT v.id, l.id, 'datastore', v.host_id, '', EXISTS (SELECT 1 FROM host_luns hl WHERE hl.lun_id = l.id AND hl.host_id = v.host_id)
FROM vm_datastores vd JOIN vms v ON v.id = vd.vm_id JOIN ds_devices dd ON dd.ds_id = vd.ds_id JOIN luns l ON l.naa = dd.naa
WHERE v.host_id IS NOT NULL AND l.id IN (SELECT id FROM vast_luns)`,
		`INSERT OR IGNORE INTO vm_paths(vm_id,lun_id,via,host_id,wwpn,host_sees_lun)
SELECT v.id, r.lun_id, 'rdm', v.host_id, '', EXISTS (SELECT 1 FROM host_luns hl WHERE hl.lun_id = r.lun_id AND hl.host_id = v.host_id)
FROM vm_rdms r JOIN vms v ON v.id = r.vm_id
WHERE v.host_id IS NOT NULL AND r.lun_id IN (SELECT id FROM vast_luns)`,
		`DELETE FROM issues WHERE kind = 'path_host_blind' AND EXISTS (SELECT 1 FROM vast_luns f JOIN luns l ON l.id = f.id
  WHERE instr(issues.detail, ' ' || l.naa || ' (') > 0)`,
		`INSERT INTO issues(kind,vc,object,detail) SELECT DISTINCT 'path_host_blind', c.name, v.name, 'host ' || h.name || ' does not see ' || l.naa || ' (' || p.via || ')'
FROM vm_paths p JOIN vms v ON v.id = p.vm_id JOIN vcenters c ON c.id = v.vc_id JOIN hosts h ON h.id = p.host_id JOIN luns l ON l.id = p.lun_id
WHERE p.wwpn = '' AND p.host_sees_lun = 0 AND p.lun_id IN (SELECT id FROM vast_luns)`,
		`DROP TABLE vast_luns`,
	} {
		w.exec(q)
	}
	if w.err == nil {
		w.err = w.tx.QueryRowContext(w.ctx, "SELECT count(*) FROM issues").Scan(&w.issues)
	}
}
