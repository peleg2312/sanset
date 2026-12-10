package topology

// ethernetLanes turns the per-HBA path rows of devices a host reaches over
// Ethernet, not FC, into one row per VM and device with WWPN "" (as ipLanes
// does for PowerFlex), so switch, FI and fabric impact, the single-fabric
// check and the fabric counts do not count them. Two kinds, both judged by
// what the array says, not by the device's name:
//
//   - NetApp: Harvest listed igroups for the LUN's SVM and the HBA is in no
//     FC igroup of it (fcp, mixed, or a protocol not known to be iSCSI or NVMe). iSCSI and NVMe/TCP hosts keep an FC HBA
//     with no igroup membership.
//   - PowerMax: every masking view of the device's storage groups that could
//     serve this HBA (its initiator group holds the HBA, or was not read)
//     uses only Ethernet ports (SE directors, pmax_pg_ip), and at least one
//     view exists for the device.
//
// The same two rules run per row on the VM and device pages (transportOf,
// pmaxEthernet). An HBA that has a FC lane to the device keeps it; the
// Ethernet one is dropped (the device is both: FC wins, as on the page).
func ethernetLanes(w *writer, st *Stats) {
	for _, q := range []string{
		`CREATE TEMP TABLE eth_lane (lun_id INTEGER NOT NULL, wwpn TEXT NOT NULL, PRIMARY KEY (lun_id, wwpn)) WITHOUT ROWID`,
		`INSERT OR IGNORE INTO eth_lane
SELECT DISTINCT p.lun_id, p.wwpn FROM vm_paths p JOIN ontap_luns ol ON ol.lun_id = p.lun_id
WHERE p.wwpn != ''
  AND EXISTS (SELECT 1 FROM ontap_igroups g WHERE g.cluster = ol.cluster AND g.svm = ol.svm)
  AND NOT EXISTS (SELECT 1 FROM ontap_igroups g WHERE g.cluster = ol.cluster AND g.svm = ol.svm
        AND lower(g.protocol) NOT IN ('iscsi','nvme','nvme-tcp','nvme_tcp','nvme/tcp','nvmeof') AND g.initiator = p.wwpn)`,
		`INSERT OR IGNORE INTO eth_lane
SELECT DISTINCT p.lun_id, p.wwpn FROM vm_paths p JOIN pmax_volumes v ON v.lun_id = p.lun_id
WHERE p.wwpn != ''
  AND EXISTS (SELECT 1 FROM pmax_vol_sgs g JOIN pmax_mviews mv ON mv.array = v.array AND mv.sg = g.sg
      JOIN pmax_pg_ip i ON i.array = mv.array AND i.pg = mv.pg WHERE g.volume = v.id)
  AND NOT EXISTS (SELECT 1 FROM pmax_vol_sgs g JOIN pmax_mviews mv ON mv.array = v.array AND mv.sg = g.sg
      WHERE g.volume = v.id
        AND NOT EXISTS (SELECT 1 FROM pmax_pg_ip i WHERE i.array = mv.array AND i.pg = mv.pg)
        AND (NOT EXISTS (SELECT 1 FROM pmax_ig_wwpns n WHERE n.array = mv.array AND n.ig = mv.ig)
             OR EXISTS (SELECT 1 FROM pmax_ig_wwpns n WHERE n.array = mv.array AND n.ig = mv.ig AND n.wwpn = p.wwpn)))`,
		`CREATE TEMP TABLE eth_rows (vm_id INTEGER NOT NULL, lun_id INTEGER NOT NULL, via TEXT NOT NULL, host_id INTEGER NOT NULL, wwpn TEXT NOT NULL,
  host_sees_lun INTEGER NOT NULL, PRIMARY KEY (vm_id, lun_id, wwpn)) WITHOUT ROWID`,
		`INSERT INTO eth_rows SELECT p.vm_id, p.lun_id, p.via, p.host_id, p.wwpn, p.host_sees_lun FROM vm_paths p JOIN eth_lane e ON e.lun_id = p.lun_id AND e.wwpn = p.wwpn`,
		`DELETE FROM vm_paths WHERE EXISTS (SELECT 1 FROM eth_rows r WHERE r.vm_id = vm_paths.vm_id AND r.lun_id = vm_paths.lun_id AND r.wwpn = vm_paths.wwpn)`,
		`INSERT OR IGNORE INTO vm_paths(vm_id,lun_id,via,host_id,wwpn,host_sees_lun)
SELECT r.vm_id, r.lun_id, min(r.via), min(r.host_id), '', max(r.host_sees_lun) FROM eth_rows r
WHERE NOT EXISTS (SELECT 1 FROM vm_paths q WHERE q.vm_id = r.vm_id AND q.lun_id = r.lun_id AND q.wwpn != '')
GROUP BY r.vm_id, r.lun_id`,
		`DROP TABLE eth_rows`,
		`DROP TABLE eth_lane`,
	} {
		w.exec(q)
	}
	if w.err == nil {
		w.err = w.tx.QueryRowContext(w.ctx, "SELECT count(*) FROM vm_paths").Scan(&st.Paths)
	}
}
