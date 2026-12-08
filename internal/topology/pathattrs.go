package topology

import (
	"context"
	"database/sql"

	"github.com/peleg2312/sanset/internal/analysis"
)

// Path attribute kinds, in path order: what a VM's I/O goes through. Each
// VM gets every value of each kind its paths touch (a VM on two arrays has
// both). The BubbleUp ("what do the slow VMs share") and the peer outliers
// read them.
const (
	AttrVCenter   = "vcenter"       // vCenter
	AttrCluster   = "cluster"       // vc/cluster
	AttrHost      = "host"          // vc/host
	AttrHBADriver = "hba-driver"    // HBA driver as the esx export gives it ("nfnic 5.0.0.43")
	AttrHBAFW     = "hba-firmware"  // HBA firmware, with the model when known ("5.2(3c) (Cisco VIC 1440)")
	AttrDatastore = "datastore"     // vc/datastore
	AttrFI        = "fi"            // UCS domain/side, or the export's FI name
	AttrSwitch    = "switch"        // MDS switch the host's HBAs log in to
	AttrISL       = "isl"           // switch whose ISLs carry the host's traffic (no FSPF: every ISL of it)
	AttrArray     = "array"         // PowerMax array
	AttrDirector  = "director"      // "array FA-1D" (only on the VM's own arrays)
	AttrFEPort    = "fe-port"       // "array FA-1D:4"
	AttrSG        = "sg"            // array/storage group
	AttrPFSystem  = "pf-system"     // PowerFlex system
	AttrPFPool    = "pf-pool"       // system/pool
	AttrONTAP     = "ontap-cluster" // ONTAP cluster
	AttrONTAPNode = "ontap-node"    // cluster/node
	AttrONTAPAggr = "ontap-aggr"    // cluster/aggregate
)

// AttrKinds lists the kinds in path order, for display.
var AttrKinds = []string{AttrVCenter, AttrCluster, AttrHost, AttrHBADriver, AttrHBAFW, AttrDatastore, AttrFI, AttrSwitch, AttrISL,
	AttrArray, AttrDirector, AttrFEPort, AttrSG, AttrPFSystem, AttrPFPool, AttrONTAP, AttrONTAPNode, AttrONTAPAggr}

// HBAFirmwareName is the BubbleUp value of an HBA firmware: the version, with
// its model when known (the same version string means little across models).
func HBAFirmwareName(fw, model string) string {
	if fw == "" || model == "" {
		return fw
	}
	return fw + " (" + model + ")"
}

// PathAttrs is every VM's path attributes (VM keys are vc/name), built once
// per snapshot from the precomputed path table and cached: about a second
// at full scale, then every BubbleUp is a count over 36k small lists.
func (s *Snapshot) PathAttrs(ctx context.Context) (*analysis.AttrIndex, error) {
	s.attrMu.Lock()
	defer s.attrMu.Unlock()
	if s.attrs != nil {
		return s.attrs, nil
	}
	ix, err := s.buildPathAttrs(ctx)
	if err != nil {
		return nil, err
	}
	s.attrs = ix
	return ix, nil
}

func (s *Snapshot) buildPathAttrs(ctx context.Context) (*analysis.AttrIndex, error) {
	b := analysis.NewAttrBuilder()
	type vmRow struct {
		id     int32
		hostID int64
	}
	vms := map[int64]vmRow{}
	hostVMs := map[int64][]int32{}
	err := s.each(ctx, `SELECT v.id, c.name, v.name, v.cluster, COALESCE(v.host_id, 0), v.host_name
FROM vms v JOIN vcenters c ON c.id = v.vc_id ORDER BY c.name, v.name`, func(rs *sql.Rows) error {
		var id, hid int64
		var vc, name, cl, host string
		if err := rs.Scan(&id, &vc, &name, &cl, &hid, &host); err != nil {
			return err
		}
		it := b.Item(vc + "/" + name)
		vms[id] = vmRow{it, hid}
		b.Add(it, AttrVCenter, vc)
		if cl != "" {
			b.Add(it, AttrCluster, vc+"/"+cl)
		}
		if host != "" {
			b.Add(it, AttrHost, vc+"/"+host)
		}
		if hid != 0 {
			hostVMs[hid] = append(hostVMs[hid], it)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Host side: FI, switches, ISLs, zoned PowerMax ports.
	hostAttrs := map[int64][][2]string{}
	addHost := func(hid int64, kind, val string) {
		if val != "" {
			hostAttrs[hid] = append(hostAttrs[hid], [2]string{kind, val})
		}
	}
	err = s.each(ctx, `SELECT id, COALESCE(fi, '') FROM hosts WHERE COALESCE(fi, '') != ''`, func(rs *sql.Rows) error {
		var hid int64
		var fi string
		if err := rs.Scan(&hid, &fi); err != nil {
			return err
		}
		addHost(hid, AttrFI, fi)
		return nil
	})
	if err != nil {
		return nil, err
	}
	// HBA driver and firmware (kuparashit esx export, hba_info), when given.
	err = s.each(ctx, `SELECT DISTINCT host_id, driver, firmware, model FROM hba_info WHERE driver <> '' OR firmware <> ''`, func(rs *sql.Rows) error {
		var hid int64
		var drv, fw, model string
		if err := rs.Scan(&hid, &drv, &fw, &model); err != nil {
			return err
		}
		addHost(hid, AttrHBADriver, drv)
		addHost(hid, AttrHBAFW, HBAFirmwareName(fw, model))
		return nil
	})
	if err != nil {
		return nil, err
	}
	ucsHosts := map[int64]bool{}
	err = s.each(ctx, `SELECT DISTINCT h.host_id, u.domain, u.fi FROM hbas h JOIN ucs_vhbas u ON u.wwpn = h.wwpn`, func(rs *sql.Rows) error {
		var hid int64
		var dom, fi string
		if err := rs.Scan(&hid, &dom, &fi); err != nil {
			return err
		}
		if !ucsHosts[hid] { // UCS names the FI better than the export: drop the export's
			ucsHosts[hid] = true
			kept := hostAttrs[hid][:0]
			for _, a := range hostAttrs[hid] {
				if a[0] != AttrFI {
					kept = append(kept, a)
				}
			}
			hostAttrs[hid] = kept
		}
		addHost(hid, AttrFI, dom+" FI-"+fi)
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.each(ctx, `SELECT DISTINCT h.host_id, l.switch FROM hbas h JOIN fabric_logins l ON l.wwpn = h.wwpn`, func(rs *sql.Rows) error {
		var hid int64
		var sw string
		if err := rs.Scan(&hid, &sw); err != nil {
			return err
		}
		addHost(hid, AttrSwitch, sw)
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.each(ctx, `SELECT DISTINCT h.host_id, l.switch FROM hbas h
JOIN fabric_logins l ON l.wwpn = h.wwpn
JOIN zone_members a ON a.wwpn = h.wwpn JOIN zone_members z ON z.zone_id = a.zone_id AND z.wwpn != a.wwpn
JOIN fabric_logins t ON t.wwpn = z.wwpn AND t.fabric = l.fabric AND t.switch != l.switch
WHERE NOT EXISTS (SELECT 1 FROM hbas x WHERE x.wwpn = z.wwpn)`, func(rs *sql.Rows) error {
		var hid int64
		var sw string
		if err := rs.Scan(&hid, &sw); err != nil {
			return err
		}
		addHost(hid, AttrISL, sw)
		return nil
	})
	if err != nil {
		return nil, err
	}
	type ap struct{ array, port string }
	hostPorts := map[int64][]ap{}
	err = s.each(ctx, `SELECT DISTINCT h.host_id, pp.array, pp.port FROM hbas h
JOIN zone_members a ON a.wwpn = h.wwpn JOIN zone_members b ON b.zone_id = a.zone_id AND b.wwpn != a.wwpn
JOIN pmax_ports pp ON pp.wwpn = b.wwpn`, func(rs *sql.Rows) error {
		var hid int64
		var x ap
		if err := rs.Scan(&hid, &x.array, &x.port); err != nil {
			return err
		}
		hostPorts[hid] = append(hostPorts[hid], x)
		return nil
	})
	if err != nil {
		return nil, err
	}
	for hid, list := range hostAttrs {
		for _, it := range hostVMs[hid] {
			for _, a := range list {
				b.Add(it, a[0], a[1])
			}
		}
	}
	// Device side, per LUN.
	lunAttrs := map[int64][][2]string{}
	addLUN := func(lid int64, kind, val string) {
		if val != "" {
			lunAttrs[lid] = append(lunAttrs[lid], [2]string{kind, val})
		}
	}
	err = s.each(ctx, `SELECT v.lun_id, v.array, COALESCE(g.sg, '') FROM pmax_volumes v
LEFT JOIN pmax_vol_sgs g ON g.volume = v.id WHERE v.lun_id IS NOT NULL`, func(rs *sql.Rows) error {
		var lid int64
		var arr, sg string
		if err := rs.Scan(&lid, &arr, &sg); err != nil {
			return err
		}
		addLUN(lid, AttrArray, arr)
		if sg != "" {
			addLUN(lid, AttrSG, arr+"/"+sg)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.each(ctx, `SELECT lun_id, system, COALESCE(pool, '') FROM pflex_volumes WHERE lun_id IS NOT NULL`, func(rs *sql.Rows) error {
		var lid int64
		var sys, pool string
		if err := rs.Scan(&lid, &sys, &pool); err != nil {
			return err
		}
		addLUN(lid, AttrPFSystem, sys)
		if pool != "" {
			addLUN(lid, AttrPFPool, sys+"/"+pool)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.each(ctx, `SELECT l.lun_id, l.cluster, COALESCE(l.node, ov.node, ''), COALESCE(ov.aggr, '') FROM ontap_luns l
LEFT JOIN ontap_volumes ov ON ov.cluster = l.cluster AND ov.svm = l.svm AND ov.name = l.volume WHERE l.lun_id IS NOT NULL`, func(rs *sql.Rows) error {
		var lid int64
		var cl, node, aggr string
		if err := rs.Scan(&lid, &cl, &node, &aggr); err != nil {
			return err
		}
		addLUN(lid, AttrONTAP, cl)
		if node != "" {
			addLUN(lid, AttrONTAPNode, cl+"/"+node)
		}
		for _, a := range SplitAggrs(aggr) { // a FlexGroup sits on several
			addLUN(lid, AttrONTAPAggr, cl+"/"+a)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// VM -> its LUNs (datastores and RDMs) from the path table.
	vmArrays := map[int32]map[string]bool{}
	err = s.each(ctx, `SELECT DISTINCT vm_id, lun_id FROM vm_paths`, func(rs *sql.Rows) error {
		var vid, lid int64
		if err := rs.Scan(&vid, &lid); err != nil {
			return err
		}
		v, ok := vms[vid]
		if !ok {
			return nil
		}
		for _, a := range lunAttrs[lid] {
			b.Add(v.id, a[0], a[1])
			if a[0] == AttrArray {
				if vmArrays[v.id] == nil {
					vmArrays[v.id] = map[string]bool{}
				}
				vmArrays[v.id][a[1]] = true
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Front-end ports and directors: the host's zoned ports on the VM's own arrays.
	for _, v := range vms {
		arrs := vmArrays[v.id]
		if len(arrs) == 0 {
			continue
		}
		for _, p := range hostPorts[v.hostID] {
			if arrs[p.array] {
				b.Add(v.id, AttrDirector, p.array+" "+Director(p.port))
				b.Add(v.id, AttrFEPort, p.array+" "+p.port)
			}
		}
	}
	err = s.each(ctx, `SELECT vd.vm_id, c.name, d.name FROM vm_datastores vd JOIN datastores d ON d.id = vd.ds_id
JOIN vcenters c ON c.id = d.vc_id`, func(rs *sql.Rows) error {
		var vid int64
		var vc, ds string
		if err := rs.Scan(&vid, &vc, &ds); err != nil {
			return err
		}
		if v, ok := vms[vid]; ok {
			b.Add(v.id, AttrDatastore, vc+"/"+ds)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return b.Build(), nil
}

// HostLogin is one ESXi HBA logged in to a switch port.
type HostLogin struct {
	VC, Host, WWPN, Fabric, Switch, Port string
}

// HostLogins lists every ESXi HBA login, by host: the peer group "HBAs of
// one host" for the outlier check.
func (s *Snapshot) HostLogins(ctx context.Context) ([]HostLogin, error) {
	var out []HostLogin
	err := s.each(ctx, `SELECT c.name, h.name, hb.wwpn, l.fabric, l.switch, l.port FROM hbas hb
JOIN hosts h ON h.id = hb.host_id JOIN vcenters c ON c.id = h.vc_id
JOIN fabric_logins l ON l.wwpn = hb.wwpn ORDER BY c.name, h.name, l.fabric, hb.wwpn`, func(rs *sql.Rows) error {
		var x HostLogin
		if err := rs.Scan(&x.VC, &x.Host, &x.WWPN, &x.Fabric, &x.Switch, &x.Port); err != nil {
			return err
		}
		out = append(out, x)
		return nil
	})
	return out, err
}
