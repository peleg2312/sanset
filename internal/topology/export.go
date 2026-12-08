package topology

import (
	"context"
	"database/sql"
)

// Estate export (docs/report.md, "Estate export"): each sheet's rows read
// straight from the snapshot and handed to emit one at a time, so 36k VMs or
// 88k LUNs never sit in memory together. Values are string, int64, float64
// or nil (NULL).

// ExportSheet names the topology-backed sheets.
type ExportSheet string

const (
	ExportVMs      ExportSheet = "vms"
	ExportHosts    ExportSheet = "hosts"
	ExportLUNs     ExportSheet = "luns"
	ExportGroups   ExportSheet = "groups"
	ExportSwitches ExportSheet = "ports"
)

var exportQueries = map[ExportSheet]string{
	// One row per VM: home datastore, the devices behind it, where they live, the fabric hops of its host's HBAs.
	ExportVMs: `SELECT c.name, v.name, v.cluster, v.host_name, v.ds_name,
 (SELECT group_concat(naa, ' ') FROM (SELECT DISTINCT l.naa FROM vm_paths p JOIN luns l ON l.id = p.lun_id WHERE p.vm_id = v.id ORDER BY l.naa)),
 (SELECT group_concat(a, ' ') FROM (
    SELECT pv.array AS a FROM vm_paths p JOIN pmax_volumes pv ON pv.lun_id = p.lun_id WHERE p.vm_id = v.id
    UNION SELECT fv.system FROM vm_paths p JOIN pflex_volumes fv ON fv.lun_id = p.lun_id WHERE p.vm_id = v.id
    UNION SELECT ol.cluster FROM vm_paths p JOIN ontap_luns ol ON ol.lun_id = p.lun_id WHERE p.vm_id = v.id ORDER BY 1)),
 (SELECT group_concat(sg, ' ') FROM (SELECT DISTINCT s.sg FROM vm_paths p JOIN pmax_volumes pv ON pv.lun_id = p.lun_id
    JOIN pmax_vol_sgs s ON s.volume = pv.id WHERE p.vm_id = v.id ORDER BY s.sg)),
 (SELECT group_concat(hp, ' ') FROM (SELECT DISTINCT h.fabric || ':' || h.switch || '/' || h.port AS hp FROM vm_paths p
    JOIN wwpn_hop h ON h.wwpn = p.wwpn WHERE p.vm_id = v.id ORDER BY 1)),
 v.fabrics
FROM vms v JOIN vcenters c ON c.id = v.vc_id ORDER BY c.name, v.name`,
	ExportHosts: `SELECT c.name, h.name, COALESCE(h.cluster, ''), COALESCE(h.fi, ''),
 (SELECT group_concat(wwpn, ' ') FROM hbas WHERE host_id = h.id),
 (SELECT group_concat(x, ' ') FROM (SELECT DISTINCT hp.fabric || ':' || hp.switch || '/' || hp.port AS x FROM hbas b
    JOIN wwpn_hop hp ON hp.wwpn = b.wwpn WHERE b.host_id = h.id ORDER BY 1)),
 (SELECT count(*) FROM vms WHERE host_id = h.id),
 (SELECT count(*) FROM host_luns WHERE host_id = h.id)
FROM hosts h JOIN vcenters c ON c.id = h.vc_id ORDER BY c.name, h.name`,
	ExportLUNs: `SELECT l.naa, l.kind,
 CASE WHEN pv.id IS NOT NULL THEN 'PowerMax' WHEN fv.id IS NOT NULL THEN 'PowerFlex' WHEN ol.id IS NOT NULL THEN 'NetApp' ELSE '' END,
 COALESCE(pv.array, fv.system, ol.cluster, ''),
 COALESCE(pv.dev_id, fv.name, ol.svm || ':' || ol.volume || '/' || ol.name, ''),
 COALESCE(pv.size_bytes, fv.size_bytes, ol.size_bytes),
 COALESCE(pv.alloc_bytes, fv.alloc_bytes),
 COALESCE((SELECT group_concat(sg, ' ') FROM pmax_vol_sgs WHERE volume = pv.id), fv.pool, ''),
 l.host_count, l.datastore_count, l.rdm_vm_count,
 COALESCE((SELECT group_concat(d.name, ' ') FROM datastores d WHERE d.naa = l.naa), '')
FROM luns l LEFT JOIN pmax_volumes pv ON pv.lun_id = l.id LEFT JOIN pflex_volumes fv ON fv.lun_id = l.id
LEFT JOIN ontap_luns ol ON ol.lun_id = l.id ORDER BY l.naa`,
	// PowerMax storage groups, PowerFlex volumes and NetApp volumes: what capacity is carved into.
	ExportGroups: `SELECT 'PowerMax', pv.array, s.sg, '', count(*), sum(pv.size_bytes), sum(pv.alloc_bytes),
 count(DISTINCT pv.lun_id)
FROM pmax_vol_sgs s JOIN pmax_volumes pv ON pv.id = s.volume GROUP BY pv.array, s.sg
UNION ALL SELECT 'PowerFlex', system, name, COALESCE(pool, ''), 1, size_bytes, alloc_bytes, sdc_count FROM pflex_volumes
UNION ALL SELECT 'NetApp', v.cluster, v.svm || ':' || v.name, COALESCE(v.aggr, ''),
 (SELECT count(*) FROM ontap_luns ol WHERE ol.cluster = v.cluster AND ol.svm = v.svm AND ol.volume = v.name), v.size_bytes, NULL, NULL
FROM ontap_volumes v
ORDER BY 1, 2, 3`,
	ExportSwitches: `SELECT sp.switch, sw.fabric, sp.port, COALESCE(sp.state, ''), COALESCE(sp.mode, ''), COALESCE(sp.speed, ''), sp.vsan, sp.logins,
 COALESCE((SELECT group_concat(fl.wwpn, ' ') FROM fabric_logins fl WHERE fl.switch = sp.switch AND fl.port = sp.port), ''),
 COALESCE((SELECT group_concat(n, ' ') FROM (SELECT DISTINCT h.name AS n FROM fabric_logins fl JOIN hbas b ON b.wwpn = fl.wwpn
    JOIN hosts h ON h.id = b.host_id WHERE fl.switch = sp.switch AND fl.port = sp.port ORDER BY 1)), '')
FROM switch_ports sp JOIN switches sw ON sw.name = sp.switch ORDER BY sp.switch, sp.port`,
}

// ExportRows runs one sheet's query and calls emit for each row. The slice
// passed to emit is reused: copy what you keep.
func (s *Snapshot) ExportRows(ctx context.Context, sheet ExportSheet, emit func(row []any) error) error {
	q, ok := exportQueries[sheet]
	if !ok {
		return sql.ErrNoRows
	}
	rows, err := s.db.DB.QueryContext(ctx, q)
	if err != nil {
		return err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	out := make([]any, len(cols))
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		for i, v := range vals {
			switch x := v.(type) {
			case []byte:
				out[i] = string(x)
			default:
				out[i] = x
			}
		}
		if err := emit(out); err != nil {
			return err
		}
	}
	return rows.Err()
}
