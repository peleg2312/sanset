package topology

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
)

// Switch is one polled MDS switch with its counts.
type Switch struct {
	Name, Fabric, Collected string
	ZonesRead               bool
	Ports, PortsUp, Logins  int
	HostHBAs                int // logins that are known ESXi HBAs
	AnalyticsPorts          []string
	AnalyticsNote           string // why there is no flow data, when AnalyticsPorts is empty
}

// Switches lists every polled switch, fabric A first. Read once per snapshot.
func (s *Snapshot) Switches(ctx context.Context) ([]Switch, error) {
	s.swMu.Lock()
	defer s.swMu.Unlock()
	if s.switches == nil {
		sw, err := s.readSwitches(ctx)
		if err != nil {
			return nil, err
		}
		s.switches = append([]Switch{}, sw...) // not nil: no switches is an answer too
	}
	return append([]Switch(nil), s.switches...), nil
}

func (s *Snapshot) readSwitches(ctx context.Context) ([]Switch, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT w.name, w.fabric, w.collected, w.zones_read, w.analytics_ports, w.analytics_note,
 (SELECT count(*) FROM switch_ports p WHERE p.switch = w.name),
 (SELECT count(*) FROM switch_ports p WHERE p.switch = w.name AND lower(p.state) IN ('up','trunking')),
 (SELECT count(*) FROM fabric_logins l WHERE l.switch = w.name),
 (SELECT count(*) FROM fabric_logins l WHERE l.switch = w.name AND EXISTS (SELECT 1 FROM hbas h WHERE h.wwpn = l.wwpn))
FROM switches w ORDER BY w.fabric, w.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Switch
	for rows.Next() {
		var w Switch
		var ap string
		if err := rows.Scan(&w.Name, &w.Fabric, &w.Collected, &w.ZonesRead, &ap, &w.AnalyticsNote, &w.Ports, &w.PortsUp, &w.Logins, &w.HostHBAs); err != nil {
			return nil, err
		}
		w.AnalyticsPorts = strings.Fields(ap)
		out = append(out, w)
	}
	return out, rows.Err()
}

// SwitchPort is one port and who is logged in on it.
type SwitchPort struct {
	Port, State, Mode, Speed string
	VSAN                     int
	Logins                   []PortLogin
}

// PortLogin is one WWPN on a port: a known ESXi HBA (Host set) or another device.
type PortLogin struct {
	WWPN, VC, Host string
	Zones          int
}

// SwitchDetail is the switch page.
type SwitchDetail struct {
	Switch
	PortList []SwitchPort
}

// SwitchPage returns one switch with its ports and logins.
func (s *Snapshot) SwitchPage(ctx context.Context, name string) (*SwitchDetail, error) {
	all, err := s.Switches(ctx)
	if err != nil {
		return nil, err
	}
	var d SwitchDetail
	found := false
	for _, w := range all {
		if w.Name == name {
			d.Switch, found = w, true
		}
	}
	if !found {
		return nil, sql.ErrNoRows
	}
	rows, err := s.db.QueryContext(ctx, `SELECT port, COALESCE(state,''), COALESCE(mode,''), COALESCE(speed,''), COALESCE(vsan,0) FROM switch_ports WHERE switch = ?`, name)
	if err != nil {
		return nil, err
	}
	idx := map[string]int{}
	for rows.Next() {
		var p SwitchPort
		if err := rows.Scan(&p.Port, &p.State, &p.Mode, &p.Speed, &p.VSAN); err != nil {
			rows.Close()
			return nil, err
		}
		idx[p.Port] = len(d.PortList)
		d.PortList = append(d.PortList, p)
	}
	rows.Close()
	rows, err = s.db.QueryContext(ctx, `
SELECT l.port, l.wwpn, COALESCE(c.name,''), COALESCE(h.name,''), (SELECT count(*) FROM zone_members m WHERE m.wwpn = l.wwpn)
FROM fabric_logins l
LEFT JOIN hbas b ON b.wwpn = l.wwpn LEFT JOIN hosts h ON h.id = b.host_id LEFT JOIN vcenters c ON c.id = h.vc_id
WHERE l.switch = ? ORDER BY l.port, l.wwpn`, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var port string
		var l PortLogin
		if err := rows.Scan(&port, &l.WWPN, &l.VC, &l.Host, &l.Zones); err != nil {
			return nil, err
		}
		i, ok := idx[port]
		if !ok { // login on a port the counters did not list
			idx[port] = len(d.PortList)
			i = idx[port]
			d.PortList = append(d.PortList, SwitchPort{Port: port})
		}
		d.PortList[i].Logins = append(d.PortList[i].Logins, l)
	}
	sort.SliceStable(d.PortList, func(i, j int) bool { return portLess(d.PortList[i].Port, d.PortList[j].Port) })
	return &d, rows.Err()
}

// portLess sorts fc1/2 before fc1/10 and fc ports before port-channels.
func portLess(a, b string) bool {
	na, nb := portKey(a), portKey(b)
	for i := 0; i < len(na) && i < len(nb); i++ {
		if na[i] != nb[i] {
			return na[i] < nb[i]
		}
	}
	return len(na) < len(nb)
}

func portKey(p string) []string {
	var out []string
	cur, digit := "", false
	flush := func() {
		if cur == "" {
			return
		}
		if digit {
			cur = fmt.Sprintf("%08s", cur)
		}
		out = append(out, cur)
		cur = ""
	}
	for _, r := range p {
		d := r >= '0' && r <= '9'
		if d != digit {
			flush()
			digit = d
		}
		cur += string(r)
	}
	flush()
	return out
}

// Impact answers "what breaks if I take this down": for every VM with a
// path through the element, whether it loses a device (no lane left) or only
// redundancy (some lanes left).
type Impact struct {
	Target                     string
	Lanes                      int // VM-device-HBA lanes through the element
	LoseAccess, LoseRedundancy []ImpactVM
	Unknown                    int // lanes on HBAs not logged in to a polled switch, when only one fabric is polled (cannot judge)
}

// ImpactVM is one affected VM.
type ImpactVM struct {
	VC, Name, Host, Cluster string
	Devices                 int // devices that lose every lane (LoseAccess) or some lanes
}

// Impact computes the impact of taking down a switch ("switch", name), a
// UCS fabric interconnect ("fi", "domain/A"),
// one switch port ("port", "switch/port"), a whole fabric ("fabric", "A")
// or an ESXi host ("host", "vc/name").
func (s *Snapshot) Impact(ctx context.Context, kind, value string) (*Impact, error) {
	return s.ImpactMany(ctx, []Element{{kind, value}})
}

// Element is one thing taken down: Kind as for Impact, Value its name.
type Element struct{ Kind, Value string }

func elementCond(e Element) (string, []any, error) {
	kind, value := e.Kind, e.Value
	switch kind {
	case "switch":
		return "hop.switch = ?", []any{value}, nil
	case "port":
		sw, port, ok := strings.Cut(value, "/")
		if !ok {
			return "", nil, fmt.Errorf("port must be switch/port")
		}
		return "(hop.switch = ? AND hop.port = ?)", []any{sw, port}, nil
	case "fabric":
		return "hop.fabric = ?", []any{value}, nil
	case "fi":
		dom, side, ok := strings.Cut(value, "/")
		if !ok {
			return "", nil, fmt.Errorf("fi must be domain/A or domain/B")
		}
		return "p.wwpn IN (SELECT wwpn FROM ucs_vhbas WHERE domain = ? AND fi = ?)", []any{dom, side}, nil
	case "host":
		vc, name, ok := strings.Cut(value, "/")
		if !ok {
			return "", nil, fmt.Errorf("host must be vc/name")
		}
		return "p.host_id = (SELECT h.id FROM hosts h JOIN vcenters c ON c.id = h.vc_id WHERE c.name = ? AND h.name = ?)", []any{vc, name}, nil
	}
	return "", nil, fmt.Errorf("unknown element %q", kind)
}

// ImpactMany is Impact for several elements down at the same time (one
// change window): a VM loses access when every lane of a device runs
// through one of them, even if each alone leaves a path.
func (s *Snapshot) ImpactMany(ctx context.Context, elems []Element) (*Impact, error) {
	if len(elems) == 0 {
		return nil, fmt.Errorf("no element")
	}
	var conds, targets []string
	var args []any
	kinds := map[string]bool{}
	for _, e := range elems {
		c, a, err := elementCond(e)
		if err != nil {
			return nil, err
		}
		conds, args = append(conds, c), append(args, a...)
		targets = append(targets, e.Kind+" "+e.Value)
		kinds[e.Kind] = true
	}
	cond := strings.Join(conds, " OR ")
	// A lane on an HBA logged in to no switch carries no I/O. When both fabrics are polled,
	// such a lane is dead, not unknown: it must not count as the path that survives
	// (the same rule as the single-fabric check in the builder).
	var fabrics int
	if err := s.db.QueryRowContext(ctx, "SELECT count(DISTINCT fabric) FROM switches").Scan(&fabrics); err != nil {
		return nil, err
	}
	live := ""
	if fabrics >= 2 {
		live = " AND hop.wwpn IS NOT NULL"
	}
	// Per VM and device: working lanes in total, lanes through the element.
	q := `
WITH lanes AS (
  SELECT p.vm_id, p.lun_id, (CASE WHEN ` + cond + ` THEN 1 ELSE 0 END) AS hit
  FROM vm_paths p LEFT JOIN wwpn_hop hop ON hop.wwpn = p.wwpn
  WHERE p.host_sees_lun = 1` + live + `),
dev AS (
  SELECT vm_id, lun_id, count(*) AS total, sum(hit) AS hit FROM lanes GROUP BY vm_id, lun_id HAVING sum(hit) > 0)
SELECT c.name, v.name, v.host_name, v.cluster, sum(dev.hit = dev.total), count(*), sum(dev.hit)
FROM dev JOIN vms v ON v.id = dev.vm_id JOIN vcenters c ON c.id = v.vc_id
GROUP BY dev.vm_id ORDER BY c.name, v.name`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	im := &Impact{Target: strings.Join(targets, ", ")}
	for rows.Next() {
		var v ImpactVM
		var lost, hitDevs, lanes int
		if err := rows.Scan(&v.VC, &v.Name, &v.Host, &v.Cluster, &lost, &hitDevs, &lanes); err != nil {
			return nil, err
		}
		im.Lanes += lanes
		if lost > 0 {
			v.Devices = lost
			im.LoseAccess = append(im.LoseAccess, v)
		} else {
			v.Devices = hitDevs
			im.LoseRedundancy = append(im.LoseRedundancy, v)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if kinds["fi"] {
		err = s.db.QueryRowContext(ctx, `SELECT count(*) FROM vm_paths p WHERE NOT EXISTS (SELECT 1 FROM ucs_vhbas u WHERE u.wwpn = p.wwpn)`).Scan(&im.Unknown)
	} else if (kinds["switch"] || kinds["port"] || kinds["fabric"]) && fabrics < 2 {
		err = s.db.QueryRowContext(ctx, `SELECT count(*) FROM vm_paths p WHERE NOT EXISTS (SELECT 1 FROM wwpn_hop h WHERE h.wwpn = p.wwpn)`).Scan(&im.Unknown)
	}
	return im, err
}

// FI is one side of a UCS domain.
type FI struct {
	Domain, Side              string
	VHBAs, Uplinks, UplinksUp int
	ESXiHBAs                  int // vHBAs that are known ESXi HBAs
}

// FIs lists every fabric interconnect UCS reported.
func (s *Snapshot) FIs(ctx context.Context) ([]FI, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT d.domain, d.fi,
 (SELECT count(*) FROM ucs_vhbas v WHERE v.domain = d.domain AND v.fi = d.fi),
 (SELECT count(*) FROM ucs_uplinks u WHERE u.domain = d.domain AND u.fi = d.fi),
 (SELECT count(*) FROM ucs_uplinks u WHERE u.domain = d.domain AND u.fi = d.fi AND lower(u.state) = 'up'),
 (SELECT count(*) FROM ucs_vhbas v WHERE v.domain = d.domain AND v.fi = d.fi AND EXISTS (SELECT 1 FROM hbas h WHERE h.wwpn = v.wwpn))
FROM (SELECT domain, fi FROM ucs_vhbas UNION SELECT domain, fi FROM ucs_uplinks) d ORDER BY d.domain, d.fi`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FI
	for rows.Next() {
		var f FI
		if err := rows.Scan(&f.Domain, &f.Side, &f.VHBAs, &f.Uplinks, &f.UplinksUp, &f.ESXiHBAs); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// FabricPort is one switch port with what logs in on it, for the fabric page.
type FabricPort struct {
	Switch, Fabric, Port, State string
	Logins                      int
	WWPN                        string // first login on the port
	Host                        string // vc/host when that login is a known ESXi HBA
	Zoned                       bool   // that login is in an active zone
	Mode                        string // F, E, TE, NP, ... as the switch reports it
	Array                       string // PowerMax serial when that login is an array front-end port
	ArrayPort                   string // its port id ("FA-1D:4")
}

// FabricPorts lists every polled switch port.
func (s *Snapshot) FabricPorts(ctx context.Context) ([]FabricPort, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT p.switch, w.fabric, p.port, COALESCE(p.state,''), p.logins,
  COALESCE(l.wwpn,''),
  COALESCE((SELECT c.name || '/' || h.name FROM hbas b JOIN hosts h ON h.id = b.host_id JOIN vcenters c ON c.id = h.vc_id WHERE b.wwpn = l.wwpn LIMIT 1),''),
  EXISTS (SELECT 1 FROM zone_members z WHERE z.wwpn = l.wwpn),
  COALESCE(p.mode,''),
  COALESCE((SELECT pp.array FROM pmax_ports pp WHERE pp.wwpn = l.wwpn LIMIT 1),''),
  COALESCE((SELECT pp.port FROM pmax_ports pp WHERE pp.wwpn = l.wwpn LIMIT 1),'')
FROM switch_ports p JOIN switches w ON w.name = p.switch
LEFT JOIN fabric_logins l ON l.switch = p.switch AND l.port = p.port AND l.wwpn = (SELECT min(wwpn) FROM fabric_logins x WHERE x.switch = p.switch AND x.port = p.port)
ORDER BY w.fabric, p.switch, p.port`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FabricPort
	for rows.Next() {
		var p FabricPort
		if err := rows.Scan(&p.Switch, &p.Fabric, &p.Port, &p.State, &p.Logins, &p.WWPN, &p.Host, &p.Zoned, &p.Mode, &p.Array, &p.ArrayPort); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// FabricSymmetry counts what one fabric has and the other lacks.
type FabricSymmetry struct {
	HostsOneFabric  int            // hosts whose logged-in HBAs are all on one fabric
	HBAsNotLoggedIn int            // host HBAs logged in nowhere
	Zones           map[string]int // active zones per fabric
}

// Symmetry returns the A/B balance of the fabric.
func (s *Snapshot) Symmetry(ctx context.Context) (*FabricSymmetry, error) {
	f := &FabricSymmetry{Zones: map[string]int{}}
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM (SELECT b.host_id FROM hbas b JOIN wwpn_hop w ON w.wwpn = b.wwpn
GROUP BY b.host_id HAVING count(DISTINCT w.fabric) = 1)`).Scan(&f.HostsOneFabric); err != nil {
		return nil, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM hbas b WHERE NOT EXISTS (SELECT 1 FROM wwpn_hop w WHERE w.wwpn = b.wwpn)`).Scan(&f.HBAsNotLoggedIn); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT fabric, count(*) FROM zones GROUP BY fabric")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		f.Zones[k] = n
	}
	return f, rows.Err()
}

// IssuesOf returns up to limit issues of the given kinds, and how many there are of each.
func (s *Snapshot) IssuesOf(ctx context.Context, limit int, kinds ...string) ([]Issue, map[string]int, error) {
	in := strings.TrimSuffix(strings.Repeat("?,", len(kinds)), ",")
	args := make([]any, len(kinds))
	for i, k := range kinds {
		args[i] = k
	}
	var list []Issue
	for _, k := range kinds {
		part, err := s.issues(ctx, "SELECT kind, COALESCE(vc,''), object, detail FROM issues WHERE kind = ? ORDER BY object LIMIT ?", k, limit)
		if err != nil {
			return nil, nil, err
		}
		list = append(list, part...)
	}
	counts := map[string]int{}
	rows, err := s.db.QueryContext(ctx, "SELECT kind, count(*) FROM issues WHERE kind IN ("+in+") GROUP BY kind", args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, nil, err
		}
		counts[k] = n
	}
	return list, counts, rows.Err()
}
