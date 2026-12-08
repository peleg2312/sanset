package topology

// Reads for the "What if" page (workload simulation and placement): which
// storage groups, volumes and hosts a scenario names, which array ports those
// hosts are zoned to on each fabric, and the ISL ports of each switch. All
// read-only lookups on the snapshot; the numbers come from the metrics store.

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// WIObject is one thing a scenario moves, scales or clones.
// Kind: sg (PowerMax storage group), pfvol (PowerFlex volume), navol (ONTAP volume).
type WIObject struct {
	Kind   string
	System string // array serial, PowerFlex system or ONTAP cluster
	Name   string
	Pool   string // SRP is not in the topology; PowerFlex pool or ONTAP aggregate
	SVM    string `json:",omitempty"`
	// Bytes is the provisioned size; Alloc what it holds in its pool (Bytes when not reported).
	Bytes, Alloc int64
	Devices      int
}

// WILane is one host HBA zoned to one array front-end port.
type WILane struct {
	HostID             int64
	Host, Cluster      string
	Array              string
	Fabric             string
	HostSwitch, Port   string // switch the HBA logs in on; the array port (FA-1D:4)
	TargetSwitch       string // switch the array port logs in on
	HostPort           string // switch port of the HBA
	TargetSwitchFabric string
}

// WIPort is one array front-end port and where it logs in.
type WIPort struct{ Port, Fabric, Switch string }

// WIISL is one ISL port (E or TE mode) of a switch.
type WIISL struct{ Switch, Port, Fabric, Speed string }

const wiMaxIn = 400

func inList(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// WIGroups finds PowerMax storage groups by name (exact, any case). With
// array set, only on that array (a serial or its last digits).
func (s *Snapshot) WIGroups(ctx context.Context, names []string, array string) ([]WIObject, error) {
	if len(names) == 0 {
		return nil, nil
	}
	names = names[:min(len(names), wiMaxIn)]
	args := make([]any, 0, len(names)+1)
	for _, n := range names {
		args = append(args, strings.ToUpper(n))
	}
	q := `SELECT v.array, g.sg, count(*), COALESCE(sum(v.size_bytes),0), COALESCE(sum(COALESCE(v.alloc_bytes, v.size_bytes)),0)
FROM pmax_vol_sgs g JOIN pmax_volumes v ON v.id = g.volume WHERE upper(g.sg) IN (` + inList(len(names)) + `)`
	if array != "" {
		q += " AND v.array LIKE ?"
		args = append(args, "%"+array)
	}
	q += " GROUP BY v.array, g.sg ORDER BY g.sg, v.array"
	var out []WIObject
	err := s.each(ctx, q, func(rs *sql.Rows) error {
		o := WIObject{Kind: "sg"}
		if err := rs.Scan(&o.System, &o.Name, &o.Devices, &o.Bytes, &o.Alloc); err != nil {
			return err
		}
		out = append(out, o)
		return nil
	}, args...)
	return out, err
}

// WIPFVolumes finds PowerFlex volumes (not snapshots) by name, on system
// when given (names repeat across systems), else on every system.
func (s *Snapshot) WIPFVolumes(ctx context.Context, names []string, system string) ([]WIObject, error) {
	if len(names) == 0 {
		return nil, nil
	}
	names = names[:min(len(names), wiMaxIn)]
	args := make([]any, len(names))
	for i, n := range names {
		args[i] = n
	}
	q := `SELECT system, name, COALESCE(pool,''), COALESCE(size_bytes,0), COALESCE(alloc_bytes, size_bytes, 0)
FROM pflex_volumes WHERE snapshot = 0 AND name IN (` + inList(len(names)) + `)`
	if system != "" {
		q += " AND system = ?"
		args = append(args, system)
	}
	var out []WIObject
	err := s.each(ctx, q+" ORDER BY name, system", func(rs *sql.Rows) error {
		o := WIObject{Kind: "pfvol", Devices: 1}
		if err := rs.Scan(&o.System, &o.Name, &o.Pool, &o.Bytes, &o.Alloc); err != nil {
			return err
		}
		out = append(out, o)
		return nil
	}, args...)
	return out, err
}

// WINAVolumes finds ONTAP volumes by name, in cluster and svm when given
// (volume names repeat across clusters and SVMs), else everywhere.
func (s *Snapshot) WINAVolumes(ctx context.Context, names []string, cluster, svm string) ([]WIObject, error) {
	if len(names) == 0 {
		return nil, nil
	}
	names = names[:min(len(names), wiMaxIn)]
	args := make([]any, len(names))
	for i, n := range names {
		args[i] = n
	}
	q := `SELECT cluster, svm, name, COALESCE(aggr,''), COALESCE(size_bytes,0) FROM ontap_volumes
WHERE name IN (` + inList(len(names)) + `)`
	if cluster != "" {
		q += " AND cluster = ?"
		args = append(args, cluster)
	}
	if svm != "" {
		q += " AND svm = ?"
		args = append(args, svm)
	}
	var out []WIObject
	err := s.each(ctx, q+" ORDER BY name, cluster, svm", func(rs *sql.Rows) error {
		o := WIObject{Kind: "navol", Devices: 1}
		if err := rs.Scan(&o.System, &o.SVM, &o.Name, &o.Pool, &o.Bytes); err != nil {
			return err
		}
		o.Alloc = o.Bytes
		out = append(out, o)
		return nil
	}, args...)
	return out, err
}

// WIBacking is what the named VMs (or an OpenShift namespace) sit on:
// storage groups, PowerFlex volumes and ONTAP volumes, by kind and name, as
// "kind\x00system\x00name". The second value lists the VMs or PVs found
// (as asked); the third, for each, the vCenters it was found in (a bare
// name takes every vCenter's VM of that name).
func (s *Snapshot) WIVMBacking(ctx context.Context, vms []string) (map[string]bool, []string, map[string][]string, error) {
	out := map[string]bool{}
	var found []string
	in := map[string][]string{}
	if len(vms) == 0 {
		return out, nil, in, nil
	}
	vms = vms[:min(len(vms), wiMaxIn)]
	// VM names repeat across vCenters: "vcenter/name" names one VM; a bare
	// name (or one whose prefix is no vCenter) takes every VM of that name.
	want := map[string]bool{}
	args := make([]any, 0, 2*len(vms))
	for _, n := range vms {
		want[n] = true
		args = append(args, n)
		if _, name, ok := strings.Cut(n, "/"); ok {
			args = append(args, name)
		}
	}
	seen := map[string]bool{}
	err := s.each(ctx, `SELECT DISTINCT c.name, v.name, l.pm_array, l.pm_group, COALESCE(pv.system,''), COALESCE(pv.name,''), COALESCE(ol.cluster,''), COALESCE(ol.volume,'')
FROM vms v JOIN vcenters c ON c.id = v.vc_id JOIN vm_paths p ON p.vm_id = v.id JOIN luns l ON l.id = p.lun_id
LEFT JOIN pflex_volumes pv ON pv.lun_id = l.id LEFT JOIN ontap_luns ol ON ol.lun_id = l.id
WHERE v.name IN (`+inList(len(args))+`)`, func(rs *sql.Rows) error {
		var vc, vm, pa, pg, ps, pn, oc, ov string
		if err := rs.Scan(&vc, &vm, &pa, &pg, &ps, &pn, &oc, &ov); err != nil {
			return err
		}
		hit := false
		for _, k := range []string{vc + "/" + vm, vm} {
			if want[k] {
				hit = true
				if !seen[k] {
					seen[k] = true
					found = append(found, k)
				}
				if !slices.Contains(in[k], vc) {
					in[k] = append(in[k], vc)
				}
			}
		}
		if hit {
			addBacking(out, pa, pg, ps, pn, oc, ov)
		}
		return nil
	}, args...)
	sort.Strings(found)
	for _, v := range in {
		sort.Strings(v)
	}
	return out, found, in, err
}

func addBacking(out map[string]bool, pa, pg, ps, pn, oc, ov string) {
	switch {
	case pa != "" && pg != "":
		out["sg\x00"+pa+"\x00"+pg] = true
	case pn != "":
		out["pfvol\x00"+ps+"\x00"+pn] = true
	case ov != "":
		out["navol\x00"+oc+"\x00"+ov] = true
	}
}

// WINamespaceBacking is what the PVs of one OpenShift namespace sit on
// (cluster "" = every cluster), as WIVMBacking.
func (s *Snapshot) WINamespaceBacking(ctx context.Context, cluster, ns string) (map[string]bool, []string, error) {
	out := map[string]bool{}
	var found []string
	q := `SELECT p.cluster || '/' || p.name, COALESCE(l.pm_array,''), COALESCE(l.pm_group,''), COALESCE(pv.system,''), COALESCE(pv.name,''),
  COALESCE((SELECT o.cluster FROM ontap_volumes o WHERE o.name = p.ontap_volume LIMIT 1),''), COALESCE(p.ontap_volume,'')
FROM ocp_pvs p LEFT JOIN luns l ON l.id = p.lun_id LEFT JOIN pflex_volumes pv ON pv.id = p.pflex_volume
WHERE p.claim LIKE ? ESCAPE '\'`
	args := []any{likeEscape(ns) + "/%"}
	if cluster != "" {
		q += " AND p.cluster = ?"
		args = append(args, cluster)
	}
	q += " LIMIT 5000"
	err := s.each(ctx, q, func(rs *sql.Rows) error {
		var pv, pa, pg, ps, pn, oc, ov string
		if err := rs.Scan(&pv, &pa, &pg, &ps, &pn, &oc, &ov); err != nil {
			return err
		}
		found = append(found, pv)
		addBacking(out, pa, pg, ps, pn, oc, ov)
		return nil
	}, args...)
	return out, found, err
}

// WIGroupHosts lists the ESXi hosts that see a storage group's devices.
func (s *Snapshot) WIGroupHosts(ctx context.Context, array, sg string) ([]int64, error) {
	var out []int64
	err := s.each(ctx, `SELECT host_id FROM pmax_sg_hosts WHERE array = ? AND sg = ?`, func(rs *sql.Rows) error {
		var id int64
		if err := rs.Scan(&id); err != nil {
			return err
		}
		out = append(out, id)
		return nil
	}, array, sg)
	return out, err
}

// WIClusterHosts lists the hosts of a compute cluster (exact name, any
// case). Cluster names repeat across vCenters: "vcenter/cluster" names one;
// a bare name takes every vCenter's cluster of that name.
func (s *Snapshot) WIClusterHosts(ctx context.Context, cluster string) ([]int64, error) {
	q, args := `SELECT id FROM hosts WHERE upper(cluster) = upper(?)`, []any{cluster}
	if vc, cl, ok := strings.Cut(cluster, "/"); ok {
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM vcenters WHERE name = ?`, vc).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			q, args = `SELECT h.id FROM hosts h JOIN vcenters c ON c.id = h.vc_id WHERE c.name = ? AND upper(h.cluster) = upper(?)`, []any{vc, cl}
		}
	}
	var out []int64
	err := s.each(ctx, q, func(rs *sql.Rows) error {
		var id int64
		if err := rs.Scan(&id); err != nil {
			return err
		}
		out = append(out, id)
		return nil
	}, args...)
	return out, err
}

// WILanes lists every host HBA (of hosts) zoned to a front-end port of array,
// with the switch each end logs in on. array "" = every array.
func (s *Snapshot) WILanes(ctx context.Context, hosts []int64, array string) ([]WILane, error) {
	var out []WILane
	for len(hosts) > 0 {
		n := min(len(hosts), wiMaxIn)
		args := make([]any, 0, n+1)
		for _, h := range hosts[:n] {
			args = append(args, h)
		}
		hosts = hosts[n:]
		q := `SELECT DISTINCT h.host_id, ho.name, COALESCE(ho.cluster,''), z.fabric, COALESCE(hl.switch,''), COALESCE(hl.port,''), pp.array, pp.port, COALESCE(tl.switch,''), COALESCE(tl.fabric,'')
FROM hbas h JOIN hosts ho ON ho.id = h.host_id
JOIN zone_members a ON a.wwpn = h.wwpn JOIN zones z ON z.id = a.zone_id
JOIN zone_members b ON b.zone_id = a.zone_id AND b.wwpn != a.wwpn
JOIN pmax_ports pp ON pp.wwpn = b.wwpn
LEFT JOIN wwpn_hop hl ON hl.wwpn = h.wwpn LEFT JOIN wwpn_hop tl ON tl.wwpn = pp.wwpn
WHERE h.host_id IN (` + inList(n) + `)`
		q2 := q
		if array != "" {
			q2 += " AND pp.array = ?"
			args = append(args, array)
		}
		err := s.each(ctx, q2, func(rs *sql.Rows) error {
			var l WILane
			if err := rs.Scan(&l.HostID, &l.Host, &l.Cluster, &l.Fabric, &l.HostSwitch, &l.HostPort, &l.Array, &l.Port, &l.TargetSwitch, &l.TargetSwitchFabric); err != nil {
				return err
			}
			out = append(out, l)
			return nil
		}, args...)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// WIHostArrays counts, per array, the hosts zoned to it on each fabric
// ("array\x00A" -> hosts). For placement: does a cluster reach an array on both fabrics.
func (s *Snapshot) WIHostArrays(ctx context.Context, hosts []int64) (map[string]int, error) {
	out := map[string]int{}
	seen := map[string]bool{}
	for len(hosts) > 0 {
		n := min(len(hosts), wiMaxIn)
		args := make([]any, 0, n)
		for _, h := range hosts[:n] {
			args = append(args, h)
		}
		hosts = hosts[n:]
		err := s.each(ctx, `SELECT DISTINCT h.host_id, pp.array, z.fabric FROM hbas h
JOIN zone_members a ON a.wwpn = h.wwpn JOIN zones z ON z.id = a.zone_id
JOIN zone_members b ON b.zone_id = a.zone_id AND b.wwpn != a.wwpn
JOIN pmax_ports pp ON pp.wwpn = b.wwpn WHERE h.host_id IN (`+inList(n)+`)`, func(rs *sql.Rows) error {
			var id int64
			var arr, fab string
			if err := rs.Scan(&id, &arr, &fab); err != nil {
				return err
			}
			k := fmt.Sprintf("%s\x00%s\x00%d", arr, fab, id)
			if !seen[k] {
				seen[k] = true
				out[arr+"\x00"+fab]++
			}
			return nil
		}, args...)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// WIArrayPorts lists an array's front-end ports and where each logs in.
func (s *Snapshot) WIArrayPorts(ctx context.Context, array string) ([]WIPort, error) {
	var out []WIPort
	err := s.each(ctx, `SELECT DISTINCT pp.port, COALESCE(l.fabric,''), COALESCE(l.switch,'') FROM pmax_ports pp
LEFT JOIN wwpn_hop l ON l.wwpn = pp.wwpn WHERE pp.array = ? ORDER BY pp.port`, func(rs *sql.Rows) error {
		var p WIPort
		if err := rs.Scan(&p.Port, &p.Fabric, &p.Switch); err != nil {
			return err
		}
		out = append(out, p)
		return nil
	}, array)
	return out, err
}

// WIArrays lists every PowerMax array the snapshot knows.
func (s *Snapshot) WIArrays(ctx context.Context) ([]string, error) {
	var out []string
	err := s.each(ctx, `SELECT array FROM pmax_ports UNION SELECT DISTINCT array FROM pmax_volumes ORDER BY 1`, func(rs *sql.Rows) error {
		var a string
		if err := rs.Scan(&a); err != nil {
			return err
		}
		out = append(out, a)
		return nil
	})
	return out, err
}

// WIISLs lists the ISL ports (E or TE mode) of the named switches. When a
// switch shows port channels, only those count: their member ports carry the
// same traffic and would count it twice.
func (s *Snapshot) WIISLs(ctx context.Context, switches []string) ([]WIISL, error) {
	if len(switches) == 0 {
		return nil, nil
	}
	args := make([]any, len(switches))
	for i, n := range switches {
		args[i] = n
	}
	var all []WIISL
	err := s.each(ctx, `SELECT sp.switch, sp.port, COALESCE(sw.fabric,''), COALESCE(sp.speed,'') FROM switch_ports sp
JOIN switches sw ON sw.name = sp.switch
WHERE upper(COALESCE(sp.mode,'')) IN `+islModes+` AND sp.switch IN (`+inList(len(switches))+`) ORDER BY sp.switch, sp.port`, func(rs *sql.Rows) error {
		var p WIISL
		if err := rs.Scan(&p.Switch, &p.Port, &p.Fabric, &p.Speed); err != nil {
			return err
		}
		all = append(all, p)
		return nil
	}, args...)
	if err != nil {
		return nil, err
	}
	hasPC := map[string]bool{}
	for _, p := range all {
		if isPortChannel(p.Port) {
			hasPC[p.Switch] = true
		}
	}
	var out []WIISL
	for _, p := range all {
		if !hasPC[p.Switch] || isPortChannel(p.Port) {
			out = append(out, p)
		}
	}
	return out, nil
}

func isPortChannel(p string) bool {
	p = strings.ToLower(p)
	return strings.HasPrefix(p, "port-channel") || strings.HasPrefix(p, "pc") || strings.HasPrefix(p, "san-port-channel")
}

// WIOption is one choice for the What if picker.
type WIOption struct {
	Kind, System, Name string
	Extra              string `json:",omitempty"`
}

// WIOptions lists what the picker offers for a typed prefix: storage groups,
// PowerFlex volumes, ONTAP volumes, compute clusters, OpenShift namespaces
// and PowerMax arrays. At most limit per kind.
func (s *Snapshot) WIOptions(ctx context.Context, q string, limit int) ([]WIOption, error) {
	like := "%" + likeEscape(strings.TrimSpace(q)) + "%"
	var out []WIOption
	run := func(kind, query string, args ...any) error {
		return s.each(ctx, query, func(rs *sql.Rows) error {
			o := WIOption{Kind: kind}
			if err := rs.Scan(&o.System, &o.Name, &o.Extra); err != nil {
				return err
			}
			out = append(out, o)
			return nil
		}, args...)
	}
	steps := []struct{ kind, q string }{
		{"sg", `SELECT v.array, g.sg, count(*) || ' devices' FROM pmax_vol_sgs g JOIN pmax_volumes v ON v.id = g.volume
WHERE g.sg LIKE ?1 ESCAPE '\' GROUP BY v.array, g.sg ORDER BY g.sg LIMIT ?2`},
		{"pfvol", `SELECT system, name, COALESCE(pool,'') FROM pflex_volumes WHERE snapshot = 0 AND name LIKE ?1 ESCAPE '\' ORDER BY name LIMIT ?2`},
		// System "cluster/svm" and the vCenter: names repeat across them.
		{"navol", `SELECT cluster || '/' || svm, name, COALESCE(aggr,'') FROM ontap_volumes WHERE name LIKE ?1 ESCAPE '\' ORDER BY name, cluster, svm LIMIT ?2`},
		{"cluster", `SELECT c.name, h.cluster, count(*) || ' hosts' FROM hosts h JOIN vcenters c ON c.id = h.vc_id
WHERE COALESCE(h.cluster,'') != '' AND h.cluster LIKE ?1 ESCAPE '\' GROUP BY c.name, h.cluster ORDER BY h.cluster, c.name LIMIT ?2`},
		{"namespace", `SELECT cluster, substr(claim, 1, instr(claim, '/') - 1) AS ns, count(*) || ' PVs' FROM ocp_pvs
WHERE instr(COALESCE(claim,''), '/') > 0 AND claim LIKE ?1 ESCAPE '\' GROUP BY cluster, ns ORDER BY ns LIMIT ?2`},
		{"array", `SELECT '', array, count(*) || ' ports' FROM pmax_ports WHERE array LIKE ?1 ESCAPE '\' GROUP BY array ORDER BY array LIMIT ?2`},
	}
	for _, st := range steps {
		if err := run(st.kind, st.q, like, limit); err != nil {
			return nil, err
		}
	}
	return out, nil
}
