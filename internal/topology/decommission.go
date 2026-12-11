package topology

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"
	"strings"
)

// Array decommission check, topology half (docs/decommission.md): for one
// array, PowerFlex system, NetApp cluster or VAST cluster, everything the
// inventory says still touches it: its devices and who uses each (ESXi hosts,
// VMs through datastores and RDMs, OpenShift PVs), masking (PowerMax masking
// views, NetApp igroup maps, PowerFlex SDC mappings, VAST host mappings),
// zones that hold its FC ports and the host HBAs in them, its ports' fabric
// logins and the ESXi paths a vCenter source reports to them. The API adds
// replication, snapshots and each device's I/O from the metrics store and
// says what is left to do.

// DecomInv is what the topology knows about one array.
type DecomInv struct {
	Platform, Name string
	Devices        []DecomDevice
	Hosts          []DecomHost
	VMs            []DecomVM
	PVs            []DecomPV
	Masks          []DecomMask
	Zones          []DecomZone
	Ports          []DecomPort
	ESXPaths       []DecomESXPath // live FC paths a vCenter source reports to its ports
	// MaskingRead: the masking side was read (PowerMax masking views, NetApp
	// LUN maps). PowerFlex and VAST mappings come with their inventory.
	MaskingRead bool
	// ZonesRead: at least one switch was read and every switch gave its zones.
	ZonesRead      bool
	NoSwitches     bool     // no MDS switch in the topology at all
	SwitchesUnread []string // switches whose zones were not read
	OCPUnread      []string // OpenShift clusters SANset could not read
	VCUnread       []string // vCenters whose export is missing
	NoNAA          int      // NetApp LUNs Harvest gives no serial: their hosts are not known
	FC             bool     // the platform has FC ports SANset knows (PowerMax, NetApp)
}

// DecomDevice is one device, LUN or volume of the array.
type DecomDevice struct {
	Ref        string   // PowerMax device id, NetApp svm/volume/lun, PowerFlex or VAST volume name
	NAA        string   `json:",omitempty"`
	Groups     []string `json:",omitempty"` // PowerMax storage groups; NetApp svm/volume; PowerFlex pool; VAST view
	Bytes      int64
	Snapshot   bool     `json:",omitempty"` // PowerFlex snapshot
	Hosts      int      // ESXi hosts that see it
	VMs        int      // VMs with a disk on it (datastore or RDM)
	RDMVMs     int      `json:",omitempty"`
	PVs        int      `json:",omitempty"`
	Datastores []string `json:",omitempty"` // vc/name, at most 3
	Masked     int      // masking views, igroup maps, SDC or host mappings it is presented through
	Cluster    string   `json:",omitempty"` // the first vSphere cluster (vc/cluster) that sees it
	OCP        string   `json:",omitempty"` // OpenShift cluster of its first PV
	Namespace  string   `json:",omitempty"`
	lun        int64
	id         int64 // pflex_volumes / vast_volumes id
}

// DecomHost is one ESXi host that sees devices of the array.
type DecomHost struct {
	VC, Host, Cluster string
	Devices           int // of the array's devices it sees
	VMs               int // of its VMs with a disk on the array
}

// DecomVM is one VM with a disk on the array.
type DecomVM struct {
	VC, Name, Cluster, Host string
	Datastores              []string // its datastores on the array
	RDMs                    int      // its RDMs on the array
	Devices                 int
}

// DecomPV is one OpenShift PV on the array.
type DecomPV struct {
	Cluster, Name, Claim, Namespace, Phase string
	Device                                 string // the device it sits on (Ref)
	Pods                                   int
}

// DecomMask is one way devices are presented to hosts.
type DecomMask struct {
	Kind       string   // masking view | igroup map | SDC mapping | host mapping
	Name       string   // view, svm/igroup, SDC or VAST host
	Group      string   `json:",omitempty"` // storage group (PowerMax)
	Ports      string   `json:",omitempty"` // port group (PowerMax)
	Initiators int      // WWPNs in its initiator group, igroup initiators
	Hosts      []string `json:",omitempty"` // vc/host of those initiators that SANset knows, at most 5
	Devices    int      // devices presented through it
}

// DecomZone is one active zone that holds a port of the array.
type DecomZone struct {
	Fabric, Site string
	VSAN         int
	Name         string
	ArrayPorts   []string // the array's ports in it (port names)
	Initiators   []string // other members (WWPNs)
	Hosts        []string // vc/host of those that are ESXi HBAs
	Clusters     []string // their vSphere clusters (vc/cluster)
	LoggedIn     int      // of the other members, logged in to the fabric now
}

// DecomPort is one FC port of the array and its fabric login.
type DecomPort struct {
	Port, WWPN             string
	Switch, SwPort, Fabric string `json:",omitempty"` // "" = not logged in
	Zones                  int    // active zones that hold it
	ZonedLoggedIn          int    // initiators zoned with it that are logged in now
}

// DecomESXPath is one ESXi host with live FC paths to the array's ports
// (from a vCenter source: esx_its).
type DecomESXPath struct {
	VC, Host, Cluster string
	Paths, Active     int
}

const decomExamples = 3

// DecomInventory reads one array. platform: powermax | ontap | powerflex | vast.
func (s *Snapshot) DecomInventory(ctx context.Context, platform, name string) (*DecomInv, error) {
	inv := &DecomInv{Platform: platform, Name: name, Devices: []DecomDevice{}, Hosts: []DecomHost{}, VMs: []DecomVM{}, PVs: []DecomPV{},
		Masks: []DecomMask{}, Zones: []DecomZone{}, Ports: []DecomPort{}, ESXPaths: []DecomESXPath{}}
	byRef := map[string]int{}
	add := func(d DecomDevice) {
		byRef[d.Ref] = len(inv.Devices)
		inv.Devices = append(inv.Devices, d)
	}
	scan := func(q string, fn func(rs *sql.Rows) error, args ...any) error { return s.each(ctx, q, fn, args...) }
	var err error
	var portRows string // SELECT wwpn, port FROM ... for FC platforms
	switch platform {
	case PlatPowerMax:
		err = scan(`SELECT dev_id, COALESCE(naa,''), COALESCE(size_bytes,0), COALESCE(lun_id,0) FROM pmax_volumes WHERE array = ? ORDER BY dev_id`, func(rs *sql.Rows) error {
			var d DecomDevice
			if err := rs.Scan(&d.Ref, &d.NAA, &d.Bytes, &d.lun); err != nil {
				return err
			}
			add(d)
			return nil
		}, name)
		if err == nil {
			err = scan(`SELECT v.dev_id, g.sg FROM pmax_vol_sgs g JOIN pmax_volumes v ON v.id = g.volume WHERE v.array = ? ORDER BY g.sg`, func(rs *sql.Rows) error {
				var dev, sg string
				if err := rs.Scan(&dev, &sg); err != nil {
					return err
				}
				if i, ok := byRef[dev]; ok {
					inv.Devices[i].Groups = append(inv.Devices[i].Groups, sg)
				}
				return nil
			}, name)
		}
		portRows, inv.FC = `SELECT lower(wwpn), port FROM pmax_ports WHERE array = ?`, true
	case PlatONTAP:
		err = scan(`SELECT o.svm || '/' || o.volume || '/' || o.name, COALESCE(l.naa,''), COALESCE(o.size_bytes,0), COALESCE(o.lun_id,0), o.svm || '/' || o.volume,
  CASE WHEN l.kind = '`+KindNoNAA+`' THEN 1 ELSE 0 END
FROM ontap_luns o LEFT JOIN luns l ON l.id = o.lun_id WHERE o.cluster = ? ORDER BY 1`, func(rs *sql.Rows) error {
			var d DecomDevice
			var vol string
			var noNAA int
			if err := rs.Scan(&d.Ref, &d.NAA, &d.Bytes, &d.lun, &vol, &noNAA); err != nil {
				return err
			}
			d.Groups = []string{vol}
			inv.NoNAA += noNAA
			add(d)
			return nil
		}, name)
		portRows, inv.FC = `SELECT lower(wwpn), svm || '/' || name FROM ontap_lifs WHERE cluster = ?`, true
	case PlatPowerFlex:
		err = scan(`SELECT p.name, COALESCE(l.naa,''), COALESCE(p.size_bytes,0), COALESCE(p.lun_id,0), COALESCE(p.pool,''), p.snapshot, p.id
FROM pflex_volumes p LEFT JOIN luns l ON l.id = p.lun_id WHERE p.system = ? ORDER BY p.name`, func(rs *sql.Rows) error {
			var d DecomDevice
			var pool string
			if err := rs.Scan(&d.Ref, &d.NAA, &d.Bytes, &d.lun, &pool, &d.Snapshot, &d.id); err != nil {
				return err
			}
			if pool != "" {
				d.Groups = []string{pool}
			}
			add(d)
			return nil
		}, name)
	case PlatVAST:
		if s.hasTable(ctx, "vast_volumes") {
			err = scan(`SELECT v.name, COALESCE(l.naa,''), v.size_bytes, COALESCE(v.lun_id,0), COALESCE(v.view,''), v.id
FROM vast_volumes v LEFT JOIN luns l ON l.id = v.lun_id WHERE v.cluster = ? ORDER BY v.name`, func(rs *sql.Rows) error {
				var d DecomDevice
				var view string
				if err := rs.Scan(&d.Ref, &d.NAA, &d.Bytes, &d.lun, &view, &d.id); err != nil {
					return err
				}
				if view != "" {
					d.Groups = []string{view}
				}
				add(d)
				return nil
			}, name)
		}
	}
	if err != nil {
		return nil, err
	}
	if err := s.decomUsers(ctx, inv); err != nil {
		return nil, err
	}
	if err := s.decomMasking(ctx, inv, byRef); err != nil {
		return nil, err
	}
	if portRows != "" {
		if err := s.decomFabric(ctx, inv, portRows); err != nil {
			return nil, err
		}
	}
	if s.hasTable(ctx, "ocp_unread") {
		_ = scan("SELECT name FROM ocp_unread ORDER BY name", func(rs *sql.Rows) error {
			var n string
			if err := rs.Scan(&n); err != nil {
				return err
			}
			inv.OCPUnread = append(inv.OCPUnread, n)
			return nil
		})
	}
	inv.VCUnread = s.UnreadVCenters(ctx)
	return inv, nil
}

func decomJSON[T any](v []T) string {
	if len(v) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// decomUsers fills who uses each device: hosts, VMs (datastores, RDMs), PVs.
func (s *Snapshot) decomUsers(ctx context.Context, inv *DecomInv) error {
	byLUN := map[int64]int{}
	var luns []int64
	for i, d := range inv.Devices {
		if d.lun != 0 {
			byLUN[d.lun] = i
			luns = append(luns, d.lun)
		}
	}
	ids := decomJSON(luns)
	in := ` IN (SELECT value FROM json_each(?))`
	// Hosts.
	type hk struct{ vc, host string }
	hosts := map[hk]*DecomHost{}
	var hostOrder []hk
	err := s.each(ctx, `SELECT hl.lun_id, c.name, h.name, COALESCE(h.cluster,'') FROM host_luns hl JOIN hosts h ON h.id = hl.host_id
JOIN vcenters c ON c.id = h.vc_id WHERE hl.lun_id`+in+` ORDER BY c.name, h.name`, func(rs *sql.Rows) error {
		var lun int64
		var vc, host, cl string
		if err := rs.Scan(&lun, &vc, &host, &cl); err != nil {
			return err
		}
		d := &inv.Devices[byLUN[lun]]
		d.Hosts++
		if d.Cluster == "" && cl != "" {
			d.Cluster = vc + "/" + cl
		}
		k := hk{vc, host}
		h := hosts[k]
		if h == nil {
			h = &DecomHost{VC: vc, Host: host, Cluster: cl}
			hosts[k] = h
			hostOrder = append(hostOrder, k)
		}
		h.Devices++
		return nil
	}, ids)
	if err != nil {
		return err
	}
	// VMs: every datastore the VM lists whose device (any extent) is the
	// array's, and its RDMs.
	type vk struct{ vc, name string }
	vms := map[vk]*DecomVM{}
	var vmOrder []vk
	vmDev := map[vk]map[int64]bool{}
	vmDS := `SELECT l.id, c.name, v.name, v.cluster, v.host_name, d.name, 'ds' FROM luns l JOIN ds_devices dd ON dd.naa = l.naa
JOIN datastores d ON d.id = dd.ds_id JOIN vm_datastores vd ON vd.ds_id = d.id JOIN vms v ON v.id = vd.vm_id JOIN vcenters c ON c.id = v.vc_id WHERE l.id` + in
	if !s.hasTable(ctx, "vm_datastores") {
		vmDS = `SELECT l.id, c.name, v.name, v.cluster, v.host_name, d.name, 'ds' FROM luns l JOIN ds_devices dd ON dd.naa = l.naa
JOIN datastores d ON d.id = dd.ds_id JOIN vms v ON v.datastore_id = d.id JOIN vcenters c ON c.id = v.vc_id WHERE l.id` + in
	}
	vmRDM := `SELECT x.lun_id, c.name, v.name, v.cluster, v.host_name, '', 'rdm' FROM vm_rdms x JOIN vms v ON v.id = x.vm_id
JOIN vcenters c ON c.id = v.vc_id WHERE x.lun_id` + in
	dsSeen := map[int64]map[string]bool{}
	for _, q := range []string{vmDS, vmRDM} {
		err := s.each(ctx, q, func(rs *sql.Rows) error {
			var lun int64
			var vc, name, cl, host, ds, via string
			if err := rs.Scan(&lun, &vc, &name, &cl, &host, &ds, &via); err != nil {
				return err
			}
			k := vk{vc, name}
			v := vms[k]
			if v == nil {
				v = &DecomVM{VC: vc, Name: name, Cluster: cl, Host: host}
				vms[k] = v
				vmOrder = append(vmOrder, k)
				vmDev[k] = map[int64]bool{}
			}
			d := &inv.Devices[byLUN[lun]]
			if !vmDev[k][lun] {
				vmDev[k][lun] = true
				d.VMs++
			}
			if via == "rdm" {
				v.RDMs++
				d.RDMVMs++
			} else if !containsStr(v.Datastores, ds) {
				v.Datastores = append(v.Datastores, ds)
			}
			if ds != "" {
				if dsSeen[lun] == nil {
					dsSeen[lun] = map[string]bool{}
				}
				if !dsSeen[lun][vc+"/"+ds] && len(d.Datastores) < decomExamples {
					d.Datastores = append(d.Datastores, vc+"/"+ds)
				}
				dsSeen[lun][vc+"/"+ds] = true
			}
			return nil
		}, ids)
		if err != nil {
			return err
		}
	}
	// Datastores with no VM still sit on the device.
	err = s.each(ctx, `SELECT l.id, c.name || '/' || d.name FROM luns l JOIN ds_devices dd ON dd.naa = l.naa JOIN datastores d ON d.id = dd.ds_id
JOIN vcenters c ON c.id = d.vc_id WHERE l.id`+in+` ORDER BY 2`, func(rs *sql.Rows) error {
		var lun int64
		var ds string
		if err := rs.Scan(&lun, &ds); err != nil {
			return err
		}
		d := &inv.Devices[byLUN[lun]]
		if !containsStr(d.Datastores, ds) && len(d.Datastores) < decomExamples {
			d.Datastores = append(d.Datastores, ds)
		}
		return nil
	}, ids)
	if err != nil {
		return err
	}
	for _, k := range vmOrder {
		v := vms[k]
		v.Devices = len(vmDev[k])
		inv.VMs = append(inv.VMs, *v)
		if h := hosts[hk{v.VC, v.Host}]; h != nil {
			h.VMs++
		}
	}
	for _, k := range hostOrder {
		inv.Hosts = append(inv.Hosts, *hosts[k])
	}
	// OpenShift PVs: by device (FC, Trident SAN LUN), PowerFlex volume, Trident
	// ONTAP volume of this cluster, VAST.
	var pvQ string
	var pvArgs []any
	switch inv.Platform {
	case PlatPowerFlex:
		var vols []int64
		for _, d := range inv.Devices {
			vols = append(vols, d.id)
		}
		pvQ = `p.lun_id` + in + ` OR p.pflex_volume` + in
		pvArgs = []any{ids, decomJSON(vols)}
	case PlatONTAP:
		var vols []string
		seen := map[string]bool{}
		for _, d := range inv.Devices {
			_, v, _ := strings.Cut(d.Groups[0], "/")
			if !seen[v] {
				seen[v] = true
				vols = append(vols, v)
			}
		}
		// Trident volumes without LUNs (ontap-nas) are not devices here: their names come from ontap_volumes.
		_ = s.each(ctx, "SELECT DISTINCT name FROM ontap_volumes WHERE cluster = ?", func(rs *sql.Rows) error {
			var v string
			if err := rs.Scan(&v); err != nil {
				return err
			}
			if !seen[v] {
				seen[v] = true
				vols = append(vols, v)
			}
			return nil
		}, inv.Name)
		pvQ = `p.lun_id` + in + ` OR p.ontap_volume` + in
		pvArgs = []any{ids, decomJSON(vols)}
	case PlatVAST:
		pvQ = `p.lun_id` + in
		pvArgs = []any{ids}
		if s.hasTable(ctx, "ocp_vast") {
			pvQ += ` OR p.id IN (SELECT pv FROM ocp_vast WHERE cluster = ?)`
			pvArgs = append(pvArgs, inv.Name)
		}
	default:
		pvQ = `p.lun_id` + in
		pvArgs = []any{ids}
	}
	byPflex := map[int64]int{}
	for i, d := range inv.Devices {
		if d.id != 0 && inv.Platform == PlatPowerFlex {
			byPflex[d.id] = i
		}
	}
	return s.each(ctx, `SELECT p.cluster, p.name, COALESCE(p.claim,''), COALESCE(p.phase,''), p.pods, COALESCE(p.lun_id,0), COALESCE(p.pflex_volume,0), COALESCE(p.ontap_volume,'')
FROM ocp_pvs p WHERE `+pvQ+` ORDER BY p.cluster, p.claim, p.name`, func(rs *sql.Rows) error {
		var pv DecomPV
		var lun, pfv int64
		var onv string
		if err := rs.Scan(&pv.Cluster, &pv.Name, &pv.Claim, &pv.Phase, &pv.Pods, &lun, &pfv, &onv); err != nil {
			return err
		}
		if ns, _, ok := strings.Cut(pv.Claim, "/"); ok {
			pv.Namespace = ns
		}
		i, ok := byLUN[lun]
		if !ok {
			i, ok = byPflex[pfv]
		}
		if ok {
			d := &inv.Devices[i]
			pv.Device = d.Ref
			d.PVs++
			if d.OCP == "" {
				d.OCP, d.Namespace = pv.Cluster, pv.Namespace
			}
		} else if onv != "" {
			pv.Device = onv
		}
		inv.PVs = append(inv.PVs, pv)
		return nil
	}, pvArgs...)
}

func containsStr(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// hostsOfWWPNs names the ESXi hosts (vc/host) and their clusters that own the WWPNs.
func (s *Snapshot) hostsOfWWPNs(ctx context.Context, wwpns []string) (map[string][2]string, error) {
	out := map[string][2]string{}
	if len(wwpns) == 0 {
		return out, nil
	}
	err := s.each(ctx, `SELECT lower(b.wwpn), c.name || '/' || h.name, CASE WHEN COALESCE(h.cluster,'') != '' THEN c.name || '/' || h.cluster ELSE '' END
FROM hbas b JOIN hosts h ON h.id = b.host_id JOIN vcenters c ON c.id = h.vc_id WHERE lower(b.wwpn) IN (SELECT value FROM json_each(?))`, func(rs *sql.Rows) error {
		var w, h, cl string
		if err := rs.Scan(&w, &h, &cl); err != nil {
			return err
		}
		out[w] = [2]string{h, cl}
		return nil
	}, decomJSON(wwpns))
	return out, err
}

// decomMasking reads how the devices are presented.
func (s *Snapshot) decomMasking(ctx context.Context, inv *DecomInv, byRef map[string]int) error {
	switch inv.Platform {
	case PlatPowerMax:
		if !s.hasTable(ctx, "pmax_masking_read") {
			return nil
		}
		var n int
		_ = s.db.QueryRowContext(ctx, "SELECT count(*) FROM pmax_masking_read WHERE array = ?", inv.Name).Scan(&n)
		inv.MaskingRead = n > 0
		if !inv.MaskingRead {
			return nil
		}
		sgDevs := map[string][]int{}
		for i, d := range inv.Devices {
			for _, g := range d.Groups {
				sgDevs[g] = append(sgDevs[g], i)
			}
		}
		igW := map[string][]string{}
		var all []string
		if err := s.each(ctx, "SELECT ig, lower(wwpn) FROM pmax_ig_wwpns WHERE array = ?", func(rs *sql.Rows) error {
			var ig, w string
			if err := rs.Scan(&ig, &w); err != nil {
				return err
			}
			igW[ig] = append(igW[ig], w)
			all = append(all, w)
			return nil
		}, inv.Name); err != nil {
			return err
		}
		owners, err := s.hostsOfWWPNs(ctx, all)
		if err != nil {
			return err
		}
		return s.each(ctx, "SELECT name, sg, pg, ig FROM pmax_mviews WHERE array = ? ORDER BY name", func(rs *sql.Rows) error {
			var m DecomMask
			var ig string
			if err := rs.Scan(&m.Name, &m.Group, &m.Ports, &ig); err != nil {
				return err
			}
			m.Kind, m.Initiators = "masking view", len(igW[ig])
			m.Hosts = hostNames(igW[ig], owners)
			m.Devices = len(sgDevs[m.Group])
			for _, i := range sgDevs[m.Group] {
				inv.Devices[i].Masked++
			}
			inv.Masks = append(inv.Masks, m)
			return nil
		}, inv.Name)
	case PlatONTAP:
		if !s.hasTable(ctx, "ontap_lun_maps") {
			return nil
		}
		type ig struct{ svm, name string }
		count := map[ig]int{}
		var order []ig
		if err := s.each(ctx, "SELECT svm, volume, lun, igroup FROM ontap_lun_maps WHERE cluster = ? ORDER BY svm, igroup", func(rs *sql.Rows) error {
			var svm, vol, lun, g string
			if err := rs.Scan(&svm, &vol, &lun, &g); err != nil {
				return err
			}
			k := ig{svm, g}
			if _, ok := count[k]; !ok {
				order = append(order, k)
			}
			count[k]++
			if i, ok := byRef[svm+"/"+vol+"/"+lun]; ok {
				inv.Devices[i].Masked++
			}
			return nil
		}, inv.Name); err != nil {
			return err
		}
		// A cluster with LUNs and not one map: the maps were not read (Harvest
		// without the lun map labels), not "nothing is mapped".
		inv.MaskingRead = len(order) > 0 || len(inv.Devices) == 0
		if len(order) == 0 {
			return nil
		}
		inits := map[ig][]string{}
		var all []string
		if s.hasTable(ctx, "ontap_igroups") {
			if err := s.each(ctx, "SELECT svm, igroup, lower(initiator) FROM ontap_igroups WHERE cluster = ?", func(rs *sql.Rows) error {
				var svm, g, w string
				if err := rs.Scan(&svm, &g, &w); err != nil {
					return err
				}
				inits[ig{svm, g}] = append(inits[ig{svm, g}], w)
				all = append(all, w)
				return nil
			}, inv.Name); err != nil {
				return err
			}
		}
		owners, err := s.hostsOfWWPNs(ctx, all)
		if err != nil {
			return err
		}
		for _, k := range order {
			inv.Masks = append(inv.Masks, DecomMask{Kind: "igroup map", Name: k.svm + "/" + k.name, Initiators: len(inits[k]),
				Hosts: hostNames(inits[k], owners), Devices: count[k]})
		}
	case PlatPowerFlex:
		inv.MaskingRead = true
		byID := map[int64]int{}
		for i, d := range inv.Devices {
			byID[d.id] = i
		}
		type sdc struct{ name, os string }
		count := map[sdc]int{}
		var order []sdc
		if err := s.each(ctx, `SELECT m.volume, m.sdc, COALESCE(m.os,'') FROM pflex_maps m JOIN pflex_volumes p ON p.id = m.volume WHERE p.system = ? ORDER BY m.sdc`, func(rs *sql.Rows) error {
			var vol int64
			var k sdc
			if err := rs.Scan(&vol, &k.name, &k.os); err != nil {
				return err
			}
			if _, ok := count[k]; !ok {
				order = append(order, k)
			}
			count[k]++
			if i, ok := byID[vol]; ok {
				inv.Devices[i].Masked++
			}
			return nil
		}, inv.Name); err != nil {
			return err
		}
		for _, k := range order {
			m := DecomMask{Kind: "SDC mapping", Name: k.name, Devices: count[k]}
			if k.os != "" {
				m.Ports = k.os
			}
			inv.Masks = append(inv.Masks, m)
		}
	case PlatVAST:
		inv.MaskingRead = true
		if !s.hasTable(ctx, "vast_maps") {
			return nil
		}
		byID := map[int64]int{}
		for i, d := range inv.Devices {
			byID[d.id] = i
		}
		count := map[string]int{}
		var order []string
		if err := s.each(ctx, `SELECT m.volume, m.host FROM vast_maps m JOIN vast_volumes v ON v.id = m.volume WHERE v.cluster = ? ORDER BY m.host`, func(rs *sql.Rows) error {
			var vol int64
			var h string
			if err := rs.Scan(&vol, &h); err != nil {
				return err
			}
			if _, ok := count[h]; !ok {
				order = append(order, h)
			}
			count[h]++
			if i, ok := byID[vol]; ok {
				inv.Devices[i].Masked++
			}
			return nil
		}, inv.Name); err != nil {
			return err
		}
		for _, h := range order {
			inv.Masks = append(inv.Masks, DecomMask{Kind: "host mapping", Name: h, Devices: count[h]})
		}
	}
	return nil
}

func hostNames(wwpns []string, owners map[string][2]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, w := range wwpns {
		if h := owners[w][0]; h != "" && !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	sort.Strings(out)
	if len(out) > 5 {
		out = out[:5]
	}
	return out
}

// decomFabric reads the zones that hold the array's ports, the ports'
// logins and the ESXi paths to them.
func (s *Snapshot) decomFabric(ctx context.Context, inv *DecomInv, portRows string) error {
	portName := map[string]string{}
	var wwpns []string
	if err := s.each(ctx, portRows, func(rs *sql.Rows) error {
		var w, p string
		if err := rs.Scan(&w, &p); err != nil {
			return err
		}
		if _, ok := portName[w]; !ok {
			wwpns = append(wwpns, w)
		}
		portName[w] = p
		return nil
	}, inv.Name); err != nil {
		return err
	}
	// Switches: were their zones read?
	nSw := 0
	if err := s.each(ctx, "SELECT name, zones_read FROM switches ORDER BY name", func(rs *sql.Rows) error {
		var n string
		var zr int
		if err := rs.Scan(&n, &zr); err != nil {
			return err
		}
		nSw++
		if zr == 0 {
			inv.SwitchesUnread = append(inv.SwitchesUnread, n)
		}
		return nil
	}); err != nil {
		return err
	}
	inv.NoSwitches = nSw == 0
	inv.ZonesRead = nSw > 0 && len(inv.SwitchesUnread) == 0
	ports := map[string]*DecomPort{}
	for _, w := range wwpns {
		ports[w] = &DecomPort{Port: portName[w], WWPN: w}
	}
	logged := map[string]bool{}
	if err := s.each(ctx, `SELECT lower(wwpn), switch, port, fabric FROM fabric_logins WHERE lower(wwpn) IN (SELECT value FROM json_each(?)) ORDER BY switch, port`, func(rs *sql.Rows) error {
		var w, sw, p, f string
		if err := rs.Scan(&w, &sw, &p, &f); err != nil {
			return err
		}
		if x := ports[w]; x != nil && x.Switch == "" {
			x.Switch, x.SwPort, x.Fabric = sw, p, f
		}
		return nil
	}, decomJSON(wwpns)); err != nil {
		return err
	}
	// Zones that hold one of the ports, with every member.
	type zrow struct {
		z       DecomZone
		members []string
	}
	zs := map[int64]*zrow{}
	var order []int64
	if err := s.each(ctx, `SELECT z.id, z.fabric, z.site, COALESCE(z.vsan,0), z.name, lower(m.wwpn) FROM zone_members m JOIN zones z ON z.id = m.zone_id
WHERE m.zone_id IN (SELECT zone_id FROM zone_members WHERE lower(wwpn) IN (SELECT value FROM json_each(?))) ORDER BY z.fabric, z.name, m.wwpn`, func(rs *sql.Rows) error {
		var id int64
		var f, site, name, w string
		var vsan int
		if err := rs.Scan(&id, &f, &site, &vsan, &name, &w); err != nil {
			return err
		}
		z := zs[id]
		if z == nil {
			z = &zrow{z: DecomZone{Fabric: f, Site: site, VSAN: vsan, Name: name}}
			zs[id] = z
			order = append(order, id)
		}
		z.members = append(z.members, w)
		return nil
	}, decomJSON(wwpns)); err != nil {
		return err
	}
	var others []string
	for _, id := range order {
		for _, w := range zs[id].members {
			if _, mine := portName[w]; !mine {
				others = append(others, w)
			}
		}
	}
	if len(others) > 0 {
		if err := s.each(ctx, `SELECT DISTINCT lower(wwpn) FROM fabric_logins WHERE lower(wwpn) IN (SELECT value FROM json_each(?))`, func(rs *sql.Rows) error {
			var w string
			if err := rs.Scan(&w); err != nil {
				return err
			}
			logged[w] = true
			return nil
		}, decomJSON(others)); err != nil {
			return err
		}
	}
	owners, err := s.hostsOfWWPNs(ctx, others)
	if err != nil {
		return err
	}
	for _, id := range order {
		z := zs[id]
		var zoned []string
		hostSeen, clSeen := map[string]bool{}, map[string]bool{}
		for _, w := range z.members {
			if p, mine := portName[w]; mine {
				z.z.ArrayPorts = append(z.z.ArrayPorts, p)
				continue
			}
			z.z.Initiators = append(z.z.Initiators, w)
			zoned = append(zoned, w)
			if logged[w] {
				z.z.LoggedIn++
			}
			if o := owners[w]; o[0] != "" && !hostSeen[o[0]] {
				hostSeen[o[0]] = true
				z.z.Hosts = append(z.z.Hosts, o[0])
				if o[1] != "" && !clSeen[o[1]] {
					clSeen[o[1]] = true
					z.z.Clusters = append(z.z.Clusters, o[1])
				}
			}
		}
		for _, w := range z.members {
			if x := ports[w]; x != nil {
				x.Zones++
				for _, o := range zoned {
					if logged[o] {
						x.ZonedLoggedIn++
					}
				}
			}
		}
		inv.Zones = append(inv.Zones, z.z)
	}
	for _, w := range wwpns {
		inv.Ports = append(inv.Ports, *ports[w])
	}
	sort.SliceStable(inv.Ports, func(i, j int) bool { return inv.Ports[i].Port < inv.Ports[j].Port })
	// ESXi paths a vCenter source reports to the ports.
	if s.hasTable(ctx, "esx_its") {
		if err := s.each(ctx, `SELECT c.name, h.name, COALESCE(h.cluster,''), count(*), sum(CASE WHEN e.active > 0 THEN 1 ELSE 0 END)
FROM esx_its e JOIN hosts h ON h.id = e.host_id JOIN vcenters c ON c.id = h.vc_id
WHERE lower(e.target_wwpn) IN (SELECT value FROM json_each(?)) GROUP BY e.host_id ORDER BY c.name, h.name`, func(rs *sql.Rows) error {
			var p DecomESXPath
			if err := rs.Scan(&p.VC, &p.Host, &p.Cluster, &p.Paths, &p.Active); err != nil {
				return err
			}
			inv.ESXPaths = append(inv.ESXPaths, p)
			return nil
		}, decomJSON(wwpns)); err != nil {
			return err
		}
	}
	return nil
}
