package topology

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
)

// ReclaimItem is one object that may be removed to free space.
type ReclaimItem struct {
	Kind      string // lun | datastore | powerflex | pv
	Ref       string // what the UI links to: NAA for lun/powerflex/pv/datastore when known
	Name      string
	Where     string // vCenter(s), array, PowerFlex system or OpenShift cluster
	SizeBytes int64  // provisioned; 0 = unknown (kuparashit exports carry no LUN size)
	// AllocBytes is the space the array says the object holds (PowerMax
	// allocated, PowerFlex VTree in use, ONTAP LUN used): what removing it
	// gives back. Nil when the array does not report it.
	AllocBytes *int64
	Detail     string
	Safe       bool   // every check SANset can make passed
	Reason     string // why, or what to do first
	// The PowerMax array and storage groups behind it, for the replication check.
	Array  string   `json:",omitempty"`
	Groups []string `json:",omitempty"`
}

// Risk is one kind of topology risk with a count and a few examples.
type Risk struct {
	Kind     string
	Count    int
	Examples []string
}

// Reclaim is the Reclaim and risks page.
type Reclaim struct {
	Items      []ReclaimItem
	Totals     map[string]ReclaimTotal // by kind
	Risks      []Risk
	FabricRead bool // switch data was part of the build (single-fabric risk is computed)
}

// ReclaimTotal sums one kind of candidate.
type ReclaimTotal struct {
	Count, Safe int
	Bytes       int64 // provisioned
	AllocBytes  int64 // space back, over the AllocKnown candidates that report it
	AllocKnown  int
	// NoGroup: of the Count, the PowerMax devices in no storage group (no host sees them). The LUN list's
	// "Unused" filter holds only the LUNs hosts see, so the tile's count is that plus these.
	NoGroup int `json:",omitempty"`
}

// noGroupDetail is the Detail of a PowerMax device in no storage group (a reclaim candidate with no host).
const noGroupDetail = "in no storage group, no host"

// ReclaimTotals sums candidates by kind. Each object is one item, so no byte
// is counted twice.
func ReclaimTotals(items []ReclaimItem) map[string]ReclaimTotal {
	out := map[string]ReclaimTotal{}
	for _, it := range items {
		t := out[it.Kind]
		t.Count++
		t.Bytes += it.SizeBytes
		if it.AllocBytes != nil {
			t.AllocBytes += *it.AllocBytes
			t.AllocKnown++
		}
		if it.Safe {
			t.Safe++
		}
		if it.Kind == "lun" && it.Detail == noGroupDetail {
			t.NoGroup++
		}
		out[it.Kind] = t
	}
	return out
}

// Reclaim lists reclaim candidates and topology risks. The result depends
// only on the snapshot, so it is computed once per snapshot and cached.
func (s *Snapshot) Reclaim(ctx context.Context) (*Reclaim, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reclaim != nil {
		return s.reclaim, nil
	}
	r, err := s.buildReclaim(ctx)
	if err != nil {
		return nil, err
	}
	s.reclaim = r
	return r, nil
}

// The site does not use PowerFlex replication (Gilad, 2026-12-08), so an
// unmapped volume that no host, datastore, RDM or PV uses is safe; a
// snapshot is a restore point and stays "check first".

func (s *Snapshot) buildReclaim(ctx context.Context) (*Reclaim, error) {
	r := &Reclaim{}
	add := func(it ReclaimItem) { r.Items = append(r.Items, it) }
	// Safe needs every configured OpenShift cluster read: a cluster not read
	// may have a PV on the device.
	cov, err := s.openShift(ctx)
	if err != nil {
		return nil, err
	}
	ocpNote := ""
	if n := cov.Note(); n != "" {
		ocpNote = " Check first: " + n + "."
	}
	groups := func(v string) []string {
		if v == "" {
			return nil
		}
		return strings.Split(v, "\t")
	}

	// Who else a device may serve (the LUN page's otherUsers): storage
	// groups masked to initiators that are no ESXi HBA, arrays whose masking
	// was not read.
	maskRead, foreignSG := map[string]bool{}, map[string]bool{}
	if err := s.each(ctx, "SELECT array FROM pmax_masking_read", func(rs *sql.Rows) error {
		var a string
		err := rs.Scan(&a)
		maskRead[a] = true
		return err
	}); err != nil {
		return nil, err
	}
	if err := s.each(ctx, `SELECT DISTINCT v.array, v.sg FROM pmax_mviews v
WHERE NOT EXISTS (SELECT 1 FROM pmax_ig_wwpns i WHERE i.array = v.array AND i.ig = v.ig)
 OR EXISTS (SELECT 1 FROM pmax_ig_wwpns i WHERE i.array = v.array AND i.ig = v.ig AND NOT EXISTS (SELECT 1 FROM hbas h WHERE h.wwpn = i.wwpn))`, func(rs *sql.Rows) error {
		var a, sg string
		err := rs.Scan(&a, &sg)
		foreignSG[a+"\x00"+sg] = true
		return err
	}); err != nil {
		return nil, err
	}

	// LUNs that hosts see but no datastore, VM or OpenShift PV uses. The same
	// checks as the LUN page's delete check, done in SQL so thousands of LUNs
	// stay fast. Never safe: hosts still see them.
	err = s.each(ctx, `SELECT l.naa, l.host_count, l.size_bytes, COALESCE(x.array, p.system, (SELECT min(n.cluster) FROM ontap_luns n WHERE n.lun_id = l.id), ''), COALESCE(x.dev_id, ''),
 COALESCE(x.alloc_bytes, p.alloc_bytes), COALESCE(p.snapshot, 0),
 COALESCE((SELECT group_concat(sg, char(9)) FROM (SELECT sg FROM pmax_vol_sgs WHERE volume = x.id ORDER BY sg)), ''),
 (SELECT count(*) FROM ocp_pvs o WHERE o.lun_id = l.id),
 (SELECT count(*) FROM pflex_maps m WHERE m.volume = p.id AND COALESCE(m.os,'') NOT LIKE 'esx%'),
 EXISTS (SELECT 1 FROM ontap_luns n WHERE n.lun_id = l.id),
 (SELECT count(DISTINCT array) FROM pmax_volumes WHERE lun_id = l.id)
FROM luns l LEFT JOIN pflex_volumes p ON p.lun_id = l.id
LEFT JOIN pmax_volumes x ON x.id = (SELECT min(id) FROM pmax_volumes WHERE lun_id = l.id)
WHERE l.kind = 'unused' AND l.rdm_no_hosts = 0`, func(rs *sql.Rows) error {
		var it ReclaimItem
		var hosts, pvs, nonESX, arrays int
		var snap, ontap bool
		var dev, sgs string
		var alloc sql.NullInt64
		if err := rs.Scan(&it.Ref, &hosts, &it.SizeBytes, &it.Where, &dev, &alloc, &snap, &sgs, &pvs, &nonESX, &ontap, &arrays); err != nil {
			return err
		}
		if pvs > 0 || nonESX > 0 {
			return nil // in use outside VMware: not a candidate
		}
		it.Kind, it.Name, it.AllocBytes = "lun", it.Ref, nullInt(alloc)
		if dev != "" {
			it.Name, it.Array, it.Groups = dev, it.Where, groups(sgs) // PowerMax device id; Ref keeps the NAA
		}
		it.Detail = fmt.Sprintf("seen by %s, no datastore or RDM", plural(hosts, "host"))
		it.Reason = fmt.Sprintf("Unmask from %s and rescan first.", plural(hosts, "host"))
		if snap {
			it.Reason += " Check first: snapshot (a restore point)."
		}
		var foreign []string
		for _, g := range it.Groups {
			if foreignSG[it.Array+"\x00"+g] {
				foreign = append(foreign, g)
			}
		}
		switch {
		case dev != "" && !maskRead[it.Array]:
			it.Reason += " Check first: the masking views of " + it.Array + " were not read, so other hosts may use it."
		case len(foreign) > 0:
			it.Reason += " Check first: storage group " + strings.Join(foreign, ", ") + " is also masked to hosts that are no ESXi host SANset reads."
		}
		if arrays > 1 {
			it.Reason += " Check first: the same device id is on another array too (SRDF/Metro or a migration)."
		}
		if ontap {
			it.Reason += " Check first: SANset does not read ONTAP igroups, so another host may use it."
		}
		if it.Where == "" && !ontap {
			it.Reason += " Check first: SANset reads no array this device is on."
		}
		it.Reason += ocpNote
		add(it)
		return nil
	})
	if err != nil {
		return nil, err
	}

	// PowerMax devices in no storage group that no host or PV reports. No
	// masking view, so no host reaches them; but SRDF and SnapVX are read per
	// storage group, so a replication or snapshot target is not ruled out.
	err = s.each(ctx, `SELECT l.naa, x.array, x.dev_id, COALESCE(x.size_bytes, 0), x.alloc_bytes
FROM luns l JOIN pmax_volumes x ON x.lun_id = l.id
WHERE l.kind = ? AND NOT EXISTS (SELECT 1 FROM pmax_vol_sgs g WHERE g.volume = x.id)`, func(rs *sql.Rows) error {
		it := ReclaimItem{Kind: "lun"}
		var alloc sql.NullInt64
		if err := rs.Scan(&it.Ref, &it.Where, &it.Name, &it.SizeBytes, &alloc); err != nil {
			return err
		}
		it.Array, it.AllocBytes = it.Where, nullInt(alloc)
		it.Detail = noGroupDetail
		it.Reason = "Check first: SRDF and SnapVX are read per storage group, so a replication or snapshot target is not ruled out."
		add(it)
		return nil
	}, KindNoHost)
	if err != nil {
		return nil, err
	}

	// Datastores no VM lives on, judged per device across every vCenter: a
	// LUN mounted as a datastore in two vCenters is a candidate only when
	// neither has a VM on it, and is listed (and sized) once.
	// kuparashit lists no files, so always a check.
	err = s.each(ctx, `SELECT n.naa,
 (SELECT group_concat(ref, char(9)) FROM (SELECT c.name || '/' || d.name AS ref FROM datastores d JOIN vcenters c ON c.id = d.vc_id
   WHERE d.naa = n.naa ORDER BY c.name, d.name)),
 (SELECT max(size_bytes) FROM datastores d WHERE d.naa = n.naa),
 COALESCE(l.host_count, 0), COALESCE(x.array, p.system, ''), COALESCE(x.alloc_bytes, p.alloc_bytes),
 COALESCE((SELECT group_concat(sg, char(9)) FROM (SELECT sg FROM pmax_vol_sgs WHERE volume = x.id ORDER BY sg)), ''),
 COALESCE(l.rdm_vm_count, 0),
 (SELECT count(*) FROM ocp_pvs o WHERE o.lun_id = l.id),
 (SELECT count(*) FROM pflex_maps m WHERE m.volume = p.id AND COALESCE(m.os,'') NOT LIKE 'esx%'),
 (SELECT min(c.multi_ds) FROM datastores d JOIN vcenters c ON c.id = d.vc_id WHERE d.naa = n.naa),
 (SELECT count(DISTINCT dd.naa) FROM datastores d JOIN ds_devices dd ON dd.ds_id = d.id WHERE d.naa = n.naa)
FROM (SELECT DISTINCT naa FROM datastores WHERE COALESCE(naa, '') != '') n
LEFT JOIN luns l ON l.naa = n.naa
LEFT JOIN pflex_volumes p ON p.lun_id = l.id
LEFT JOIN pmax_volumes x ON x.id = (SELECT min(id) FROM pmax_volumes WHERE lun_id = l.id)
WHERE NOT EXISTS (SELECT 1 FROM datastores d JOIN vm_datastores vd ON vd.ds_id = d.id WHERE d.naa = n.naa)`, func(rs *sql.Rows) error {
		var it ReclaimItem
		var refs, array, sgs string
		var hosts, rdms, pvs, nonESX, multi, devs int
		var alloc sql.NullInt64
		if err := rs.Scan(&it.Ref, &refs, &it.SizeBytes, &hosts, &array, &alloc, &sgs, &rdms, &pvs, &nonESX, &multi, &devs); err != nil {
			return err
		}
		if rdms > 0 || pvs > 0 || nonESX > 0 {
			return nil // an RDM, an OpenShift volume or a non-VMware SDC uses the device
		}
		it.Kind, it.AllocBytes = "datastore", nullInt(alloc)
		if len(groups(sgs)) > 0 {
			it.Array, it.Groups = array, groups(sgs)
		}
		list := strings.Split(refs, "\t")
		var vcs, names []string
		for _, ref := range list {
			vc, name, _ := strings.Cut(ref, "/")
			if len(vcs) == 0 || vcs[len(vcs)-1] != vc {
				vcs = append(vcs, vc)
			}
			names = append(names, name)
		}
		it.Name, it.Where = strings.Join(names, ", "), strings.Join(vcs, ", ")
		// multi: every vCenter with it lists all of a VM's datastores, so
		// no VM disk is there; files still may be.
		none, check := "no VM homed here", "Check for VM disks and files (ISOs, templates, backups): the export names one datastore per VM."
		if multi == 1 {
			none, check = "no VM disk here", "Check for files (ISOs, templates, backups)."
		}
		it.Detail = none + ", mounted on " + plural(hosts, "host")
		it.Reason = check + " Then unmount and unmask."
		if len(list) > 1 {
			it.Detail = fmt.Sprintf("%s in any of %d vCenters, mounted on %s", none, len(vcs), plural(hosts, "host"))
			if len(vcs) == 1 {
				it.Detail = fmt.Sprintf("%d datastores on one device, %s, mounted on %s", len(list), none, plural(hosts, "host"))
			}
			it.Reason = check + " Then unmount in every vCenter (" + strings.Join(vcs, ", ") + "), then unmask."
		}
		if devs > 1 {
			// A VMFS on several extents: the other devices go with it.
			it.Reason += fmt.Sprintf(" It spans %d devices: unmask every one.", devs)
		}
		it.Reason += ocpNote
		add(it)
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Datastores without an NAA cannot be matched across vCenters: one each.
	err = s.each(ctx, `SELECT c.name, d.name, COALESCE(d.size_bytes,0), d.not_san FROM datastores d JOIN vcenters c ON c.id = d.vc_id
WHERE COALESCE(d.naa, '') = '' AND NOT EXISTS (SELECT 1 FROM vm_datastores vd WHERE vd.ds_id = d.id)`, func(rs *sql.Rows) error {
		it := ReclaimItem{Kind: "datastore"}
		var notSAN string
		if err := rs.Scan(&it.Where, &it.Name, &it.SizeBytes, &notSAN); err != nil {
			return err
		}
		it.Detail = "no VM homed here, device unknown (no NAA in the export)"
		it.Reason = "Check for VM disks and files, find the device, unmount, then unmask."
		if notSAN != "" {
			// NFS or vSAN: no SAN device to unmask.
			it.Detail = "no VM homed here, not on a SAN device (" + notSAN + ")"
			it.Reason = "NFS or vSAN: check for VM disks and files, then unmount. Nothing to unmask."
		}
		add(it)
		return nil
	})
	if err != nil {
		return nil, err
	}

	// PowerFlex volumes mapped to no SDC that nothing uses: no host sees them,
	// no datastore or RDM names them, no OpenShift PV points at them. Never
	// safe: an unmapped volume may be a replication target, and snapshots are
	// restore points.
	err = s.each(ctx, `SELECT p.system, p.name, p.vol_id, COALESCE(p.size_bytes,0), p.snapshot, COALESCE(l.naa,''), p.alloc_bytes
FROM pflex_volumes p LEFT JOIN luns l ON l.id = p.lun_id
WHERE p.sdc_count = 0 AND NOT EXISTS (SELECT 1 FROM ocp_pvs o WHERE o.pflex_volume = p.id)
 AND (l.id IS NULL OR (l.host_count = 0 AND l.datastore_count = 0 AND l.rdm_vm_count = 0
  AND NOT EXISTS (SELECT 1 FROM datastores d WHERE d.naa = l.naa)
  AND NOT EXISTS (SELECT 1 FROM vm_rdms r WHERE r.lun_id = l.id)
  AND NOT EXISTS (SELECT 1 FROM ocp_pvs o WHERE o.lun_id = l.id)))`, func(rs *sql.Rows) error {
		var it ReclaimItem
		var volID, naa string
		var snap bool
		var alloc sql.NullInt64
		if err := rs.Scan(&it.Where, &it.Name, &volID, &it.SizeBytes, &snap, &naa, &alloc); err != nil {
			return err
		}
		it.Kind, it.Ref, it.AllocBytes = "powerflex", naa, nullInt(alloc)
		it.Detail = "mapped to no SDC, volume id " + volID
		it.Safe, it.Reason = cov.Read, "Mapped nowhere; no host or PV uses it."
		if snap {
			it.Detail = "snapshot, mapped to no SDC, volume id " + volID
			it.Safe, it.Reason = false, "Check first: snapshot (a restore point)."
		}
		it.Reason += ocpNote
		add(it)
		return nil
	})
	if err != nil {
		return nil, err
	}

	// OpenShift PVs that are not bound to a claim.
	err = s.each(ctx, `SELECT o.cluster, o.name, COALESCE(o.claim,''), COALESCE(o.phase,''), COALESCE(o.size_bytes,0),
 COALESCE(l.naa, pl.naa, ''), COALESCE(x.alloc_bytes, p.alloc_bytes), COALESCE(x.array, ''),
 COALESCE((SELECT group_concat(sg, char(9)) FROM (SELECT sg FROM pmax_vol_sgs WHERE volume = x.id ORDER BY sg)), '')
FROM ocp_pvs o LEFT JOIN luns l ON l.id = o.lun_id
LEFT JOIN pflex_volumes p ON p.id = o.pflex_volume LEFT JOIN luns pl ON pl.id = p.lun_id
LEFT JOIN pmax_volumes x ON x.id = (SELECT min(id) FROM pmax_volumes WHERE lun_id = o.lun_id)
WHERE COALESCE(o.phase,'') != 'Bound' AND o.pods = 0`, func(rs *sql.Rows) error {
		var it ReclaimItem
		var claim, phase, sgs string
		var alloc sql.NullInt64
		if err := rs.Scan(&it.Where, &it.Name, &claim, &phase, &it.SizeBytes, &it.Ref, &alloc, &it.Array, &sgs); err != nil {
			return err
		}
		it.Kind, it.AllocBytes, it.Groups = "pv", nullInt(alloc), groups(sgs)
		it.Detail = phase + " PV, no pods"
		if claim != "" {
			it.Detail += ", last claim " + claim
		}
		it.Reason = "Ask the namespace owner; a Retain PV may hold data on purpose."
		add(it)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := s.guardReclaimPartial(ctx, r.Items); err != nil {
		return nil, err
	}
	SortReclaim(r.Items)
	r.Totals = ReclaimTotals(r.Items)

	risks, fabric, err := s.risks(ctx)
	if err != nil {
		return nil, err
	}
	r.Risks, r.FabricRead = risks, fabric
	return r, nil
}

// SortReclaim puts safe candidates first, then the most space back: the
// allocated size where the array reports it, else the provisioned size.
func SortReclaim(items []ReclaimItem) {
	back := func(it ReclaimItem) int64 {
		if it.AllocBytes != nil {
			return *it.AllocBytes
		}
		return it.SizeBytes
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Safe != items[j].Safe {
			return items[i].Safe
		}
		return back(items[i]) > back(items[j])
	})
}

func nullInt(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	return &v.Int64
}

// riskKinds are the build issues shown as topology risks, in page order.
var riskKinds = []string{"hba_not_logged_in", "zone_member_unresolved", "hba_not_zoned", "rdm_no_hosts", "lun_conflict", "powerflex_unmapped_in_use", "path_host_blind"}

func (s *Snapshot) risks(ctx context.Context) ([]Risk, bool, error) {
	var out []Risk
	var nSw int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM switches").Scan(&nSw); err != nil {
		return nil, false, err
	}
	if nSw > 0 {
		// VMs whose every working lane goes through one fabric.
		r := Risk{Kind: "single_fabric"}
		err := s.each(ctx, `SELECT c.name || '/' || v.name FROM vms v JOIN vcenters c ON c.id = v.vc_id
WHERE v.fabrics = 1 ORDER BY v.name`, func(rs *sql.Rows) error {
			var ref string
			if err := rs.Scan(&ref); err != nil {
				return err
			}
			if r.Count++; len(r.Examples) < 5 {
				r.Examples = append(r.Examples, ref)
			}
			return nil
		})
		if err != nil {
			return nil, false, err
		}
		out = append(out, r)

		// Active zones with a member that is logged in nowhere: dead entries,
		// or a host or array port that is down.
		z := Risk{Kind: "zone_member_offline"}
		err = s.each(ctx, `SELECT CASE z.site WHEN '' THEN '' ELSE z.site || '/' END || z.fabric || '/' || z.name, count(*) FROM zones z JOIN zone_members m ON m.zone_id = z.id
WHERE NOT EXISTS (SELECT 1 FROM fabric_logins l WHERE l.wwpn = m.wwpn)
GROUP BY z.id ORDER BY z.fabric, z.name`, func(rs *sql.Rows) error {
			var name string
			var n int
			if err := rs.Scan(&name, &n); err != nil {
				return err
			}
			if z.Count++; len(z.Examples) < 3 {
				z.Examples = append(z.Examples, fmt.Sprintf("%s (%d offline)", name, n))
			}
			return nil
		})
		if err != nil {
			return nil, false, err
		}
		if z.Count > 0 {
			out = append(out, z)
		}
	}
	for _, k := range riskKinds {
		r := Risk{Kind: k}
		if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM issues WHERE kind = ?", k).Scan(&r.Count); err != nil {
			return nil, false, err
		}
		if r.Count == 0 {
			continue
		}
		ex, err := s.strings(ctx, "SELECT object || CASE WHEN detail != '' THEN ': ' || detail ELSE '' END FROM issues WHERE kind = ? ORDER BY object LIMIT 3", k)
		if err != nil {
			return nil, false, err
		}
		r.Examples = ex
		out = append(out, r)
	}
	return out, nSw > 0, nil
}

// each runs q with args and calls fn for each row.
func (s *Snapshot) each(ctx context.Context, q string, fn func(*sql.Rows) error, args ...any) error {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := fn(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}
