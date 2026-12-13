package topology

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// Impact answers "what breaks if I take this down": for every VM with a
// path through the element, whether it loses a device (no lane left) or only
// redundancy (some lanes left).
type Impact struct {
	Target string
	Lanes  int // VM-device-HBA lanes the element cuts or weakens
	// PathsCut: of those lanes' paths (HBA x array port), how many the element
	// takes away: one of 4 array ports is 1 per lane, a director 2. A host
	// taken down does not count here (all its lanes go).
	PathsCut                   int `json:",omitempty"`
	LoseAccess, LoseRedundancy []ImpactVM
	Unknown                    int    // lanes SANset cannot judge (HBA or zoning not known)
	UnknownWhy                 string `json:",omitempty"` // why, for people ("zoning", "hba", "ucs")
	// Transit is set when a switch or port taken down carries ISLs: lanes
	// that only pass through it are not counted (see transit).
	Transit *Transit `json:",omitempty"`
	// ByZoning counts PowerMax lanes the window touches that were judged by
	// zoning alone: no masking view (port group) is known for their device.
	// A port group narrower than the zoning would make them worse than shown.
	ByZoning     int    `json:",omitempty"`
	ByZoningNote string `json:",omitempty"`
	// PowerFlex is set when the window takes down an SDS, a protection
	// domain's SDS or a PowerFlex gateway (impact_pflex.go).
	PowerFlex *PFImpact `json:",omitempty"`
	// StaleSwitches: switches whose inventory is older than MDSMaxAge (they
	// stopped answering; their logins and zones are kept as last read, on
	// purpose). StaleDomains: UCS domains Central lost sight of (FI data is
	// the last good read). StaleNote says so in words and CheckFirst is set:
	// the counts above are only as good as that old data, and an empty list
	// is not "no VM affected".
	StaleSwitches []string `json:",omitempty"`
	StaleDomains  []string `json:",omitempty"`
	StaleNote     string   `json:",omitempty"`
	CheckFirst    bool     `json:",omitempty"`
}

// Transit says what an impact answer leaves out for ISLs. SANset reads no
// FSPF routes or ISL peers, so it cannot tell which lanes cross a switch
// when neither the host HBA nor the array port logs in to it.
type Transit struct {
	Switches []string // switches (or switch/port for an ISL port) taken down that carry ISLs
	ISLPorts int      // E/TE ports and port channels on them
	// Crossing: host HBAs on the same fabric, not on a switch taken down,
	// zoned to an array port on another switch also not taken down. Some or
	// all of them may route through it.
	Crossing int
	// Checked: the ISL map (show topology, docs/fabric-map.md) covers every
	// switch of these fabrics, so routes were followed: Cut host HBAs lose
	// every route to some zoned array port; the rest go around.
	Checked bool
	Cut     int
	Note    string
}

// ImpactVM is one affected VM.
type ImpactVM struct {
	VC, Name, Host, Cluster string
	Devices                 int // devices that lose every lane (LoseAccess) or some lanes
}

// Element is one thing taken down. Kind and Value:
//   - switch: switch name
//   - port: "switch/port" (host side or array side)
//   - fabric: "A" (at every site), or "site/A" (one site's fabric A)
//   - fi: UCS "domain/A"
//   - host: "vc/name"
//   - arrayport: "array/FA-2D:4" (PowerMax), or a target WWPN (any array, e.g. a NetApp LIF)
//   - director: "array/1D" or "array/FA-1D" (PowerMax front-end director)
//   - array: "000120000001", a whole PowerMax array (every front-end port),
//     or an ONTAP cluster name (every FC LIF)
//   - node: "ntap-01/ntap-01-02" or just "ntap-01-02", an ONTAP node (its FC LIFs)
//   - sds, pfpd, pfpool, pfgateway: PowerFlex (see pflexKinds)
type Element struct{ Kind, Value string }

// ImpactKinds are the element kinds Impact knows.
var ImpactKinds = []string{"switch", "port", "fabric", "fi", "host", "array", "arrayport", "director", "node", "sds", "pfpd", "pfpool", "pfgateway"}

// UnknownError says an element names nothing in the snapshot.
type UnknownError struct {
	Kind, Value string
	// Why: the element exists but SANset lacks what it needs to judge it
	// (a PowerMax array whose front-end ports were not read).
	Why string
}

func (e *UnknownError) Error() string {
	w := map[string]string{"arrayport": "array port", "fi": "fabric interconnect"}[e.Kind]
	if w == "" {
		w = e.Kind
	}
	if e.Why != "" {
		return fmt.Sprintf("cannot judge %s %q: %s", w, e.Value, e.Why)
	}
	return fmt.Sprintf("unknown %s %q", w, e.Value)
}

// BadElement says an element is malformed ("port must be switch/port").
type BadElement string

func (e BadElement) Error() string { return string(e) }

// IsBadElement reports whether err is a BadElement.
func IsBadElement(err error) bool {
	var b BadElement
	return errors.As(err, &b)
}

// IsUnknown reports whether err is an UnknownError.
func IsUnknown(err error) bool {
	var u *UnknownError
	return errors.As(err, &u)
}

// Impact computes the impact of taking down one element (see Element).
func (s *Snapshot) Impact(ctx context.Context, kind, value string) (*Impact, error) {
	return s.ImpactMany(ctx, []Element{{kind, value}})
}

// down is what a change window takes down, resolved to names and WWPNs.
type down struct {
	switches, fabrics, ports map[string]bool // ports: "switch/port"
	swFabrics                map[string]bool // "switch\x00letter": one fabric of a switch that carries both (fabric at a site)
	initiators               map[string]bool // host HBAs cut at the host side (FI)
	targets                  map[string]bool // array ports taken down by name
	hosts                    map[int64]bool
}

// impactBase is the small part of the fabric every impact reads whole.
type impactBase struct {
	hop     map[string][3]string // wwpn -> fabric, switch, port (first login)
	hbaHost map[string]int64
	zoned   map[string][]Target // host HBA -> zoned non-host WWPNs, with Array and Vendor
	fabrics int
	// loginsUnknown: a configured switch is unread, so an array port logged
	// in nowhere SANset read may be live there (mds_logins_unknown).
	loginsUnknown bool
	mask          *maskData // nil when no array's masking was read
	// zonesRead: switches whose active zoneset was read (an HBA on one with
	// no zone to an array port is zoned to nothing: no path, not an unknown one).
	zonesRead map[string]bool
	// listedArrays, listedClusters: PowerMax arrays whose front-end ports and
	// ONTAP clusters whose FC LIFs were read. An HBA zoned to none of a
	// listed array's ports has no path to its devices (a zone to another
	// array's ports is not one).
	listedArrays, listedClusters map[string]bool
}

// maskData is the PowerMax masking SANset read (masking views, port group
// WWPNs, initiator group WWPNs), for the arrays in read.
type maskData struct {
	read   map[string]bool
	views  map[string][]mview            // array\x00sg -> views
	pg     map[string]map[string]bool    // array\x00pg -> array port WWPNs
	ig     map[string]map[string]bool    // array\x00ig -> initiator WWPNs (absent: not read)
	lunSGs map[int64]map[string][]string // lun -> array -> storage groups
	memo   map[string]portSet
	ip     map[string]bool // array\x00pg -> a port group of Ethernet ports only (iSCSI, NVMe/TCP); nil: not recorded
}

type mview struct{ name, pg, ig string }

// portSet is the array ports a device is served over to one HBA. ok false:
// no masking view known for it (judge by zoning alone).
type portSet struct {
	key   string
	ports map[string]bool
	ok    bool
}

// loadMasking reads the masking tables; nil when no array's masking was read.
func (s *Snapshot) loadMasking(ctx context.Context) (*maskData, error) {
	m := &maskData{read: map[string]bool{}, views: map[string][]mview{}, pg: map[string]map[string]bool{},
		ig: map[string]map[string]bool{}, lunSGs: map[int64]map[string][]string{}, memo: map[string]portSet{}}
	if err := s.each(ctx, "SELECT array FROM pmax_masking_read", func(rs *sql.Rows) error {
		var a string
		if err := rs.Scan(&a); err != nil {
			return err
		}
		m.read[a] = true
		return nil
	}); err != nil || len(m.read) == 0 {
		return nil, err
	}
	if err := s.each(ctx, "SELECT array, name, sg, pg, ig FROM pmax_mviews ORDER BY array, name", func(rs *sql.Rows) error {
		var a string
		var v mview
		var sg string
		if err := rs.Scan(&a, &v.name, &sg, &v.pg, &v.ig); err != nil {
			return err
		}
		m.views[a+"\x00"+sg] = append(m.views[a+"\x00"+sg], v)
		return nil
	}); err != nil {
		return nil, err
	}
	set := func(q string, into map[string]map[string]bool) error {
		return s.each(ctx, q, func(rs *sql.Rows) error {
			var a, g, w string
			if err := rs.Scan(&a, &g, &w); err != nil {
				return err
			}
			k := a + "\x00" + g
			if into[k] == nil {
				into[k] = map[string]bool{}
			}
			into[k][w] = true
			return nil
		})
	}
	if err := set("SELECT array, pg, wwpn FROM pmax_pg_ports WHERE wwpn IS NOT NULL", m.pg); err != nil {
		return nil, err
	}
	if err := set("SELECT array, ig, wwpn FROM pmax_ig_wwpns", m.ig); err != nil {
		return nil, err
	}
	err := s.each(ctx, `SELECT v.lun_id, v.array, g.sg FROM pmax_volumes v JOIN pmax_vol_sgs g ON g.volume = v.id
WHERE v.lun_id IS NOT NULL AND v.array IN (SELECT array FROM pmax_masking_read)`, func(rs *sql.Rows) error {
		var lun int64
		var a, sg string
		if err := rs.Scan(&lun, &a, &sg); err != nil {
			return err
		}
		if m.lunSGs[lun] == nil {
			m.lunSGs[lun] = map[string][]string{}
		}
		m.lunSGs[lun][a] = append(m.lunSGs[lun][a], sg)
		return nil
	})
	return m, err
}

// ports is the array ports device lun on array is served over to hba: the
// port groups of the masking views of its storage groups whose initiator
// group holds the HBA (every such view when none does, or its initiators
// were not read).
func (m *maskData) ports(lun int64, array, hba string) portSet {
	if m == nil || !m.read[array] {
		return portSet{}
	}
	return m.portsOf(array, m.lunSGs[lun][array], hba)
}

// ethernetOnly says the device in storage groups sgs of array reaches hba
// over Ethernet: a masking view serves it through Ethernet ports only, and
// none that could serve this HBA (its initiator group holds it, or was not
// read) uses a port group with an FC port. Both ways: unknown (no view, no
// record) is not Ethernet.
func (m *maskData) ethernetOnly(array string, sgs []string, hba string) bool {
	if m == nil || !m.read[array] || len(m.ip) == 0 {
		return false
	}
	eth := false
	for _, sg := range sgs {
		for _, v := range m.views[array+"\x00"+sg] {
			if m.ip[array+"\x00"+v.pg] {
				eth = true
				continue
			}
			if ig, ok := m.ig[array+"\x00"+v.ig]; !ok || ig[hba] {
				return false
			}
		}
	}
	return eth
}

// portsOf is ports for a device in storage groups sgs of array.
func (m *maskData) portsOf(array string, sgs []string, hba string) portSet {
	if m == nil || !m.read[array] {
		return portSet{}
	}
	mk := array + "\x00" + strings.Join(sgs, "\x00") + "\x00" + hba
	if ps, ok := m.memo[mk]; ok {
		return ps
	}
	var all, mine []mview
	for _, sg := range sgs {
		for _, v := range m.views[array+"\x00"+sg] {
			all = append(all, v)
			if ig, ok := m.ig[array+"\x00"+v.ig]; !ok || ig[hba] {
				mine = append(mine, v)
			}
		}
	}
	if len(mine) == 0 {
		mine = all
	}
	ps := portSet{ports: map[string]bool{}}
	var names []string
	for _, v := range mine {
		for w := range m.pg[array+"\x00"+v.pg] {
			ps.ports[w] = true
		}
		names = append(names, v.pg)
	}
	sort.Strings(names)
	ps.key = strings.Join(names, ",")
	ps.ok = len(ps.ports) > 0
	m.memo[mk] = ps
	return ps
}

// loadImpactBase is the snapshot's impact maps, read once per snapshot (they
// took ~140 ms of every first impact answer at full scale). Each caller gets
// its own copy of the masking memo, the one part an answer writes to.
func (s *Snapshot) loadImpactBase(ctx context.Context) (*impactBase, error) {
	s.impMu.Lock()
	defer s.impMu.Unlock()
	if s.impBase == nil {
		b, err := s.readImpactBase(ctx)
		if err != nil {
			return nil, err
		}
		s.impBase = b
	}
	c := *s.impBase
	if c.mask != nil {
		m := *c.mask
		m.memo = map[string]portSet{}
		c.mask = &m
	}
	return &c, nil
}

// WarmImpact reads the impact maps and the "not judged" lane count a switch
// or port window asks, so the first "what breaks" after a topology swap
// does not wait on them (the api's warm pass calls it).
func (s *Snapshot) WarmImpact(ctx context.Context) error {
	b, err := s.loadImpactBase(ctx)
	if err != nil {
		return err
	}
	var im Impact
	return s.impactUnknown(ctx, &im, map[string]bool{"switch": true}, b.fabrics, &down{})
}

// impCount is a count(*) query's answer, kept per snapshot (impactUnknown's
// counts scan the paths table: ~0.2 s each at full scale).
func (s *Snapshot) impCount(ctx context.Context, into *int, q string, args ...any) error {
	key := fmt.Sprint(q, args)
	s.impMu.Lock()
	n, ok := s.impUnk[key]
	s.impMu.Unlock()
	if ok {
		*into = n
		return nil
	}
	if err := s.db.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
		return err
	}
	s.impMu.Lock()
	if s.impUnk == nil {
		s.impUnk = map[string]int{}
	}
	s.impUnk[key] = n
	s.impMu.Unlock()
	*into = n
	return nil
}

func (s *Snapshot) readImpactBase(ctx context.Context) (*impactBase, error) {
	b := &impactBase{hop: map[string][3]string{}, hbaHost: map[string]int64{}, zoned: map[string][]Target{},
		zonesRead: map[string]bool{}, listedArrays: map[string]bool{}, listedClusters: map[string]bool{}}
	for q, into := range map[string]map[string]bool{"SELECT name FROM switches WHERE zones_read = 1": b.zonesRead,
		"SELECT DISTINCT array FROM pmax_ports": b.listedArrays, "SELECT DISTINCT cluster FROM ontap_lifs": b.listedClusters} {
		err := s.each(ctx, q, func(rs *sql.Rows) error {
			var n string
			if err := rs.Scan(&n); err != nil {
				return err
			}
			into[n] = true
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	if err := s.db.QueryRowContext(ctx, "SELECT count(DISTINCT fabric) FROM "+s.switchFabricsSQL(ctx)).Scan(&b.fabrics); err != nil {
		return nil, err
	}
	if s.hasTable(ctx, "mds_logins_unknown") {
		if err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM mds_logins_unknown)").Scan(&b.loginsUnknown); err != nil {
			return nil, err
		}
	}
	err := s.each(ctx, "SELECT wwpn, fabric, switch, port FROM wwpn_hop", func(rs *sql.Rows) error {
		var w string
		var h [3]string
		if err := rs.Scan(&w, &h[0], &h[1], &h[2]); err != nil {
			return err
		}
		b.hop[w] = h
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.each(ctx, "SELECT wwpn, host_id FROM hbas", func(rs *sql.Rows) error {
		var w string
		var id int64
		if err := rs.Scan(&w, &id); err != nil {
			return err
		}
		b.hbaHost[w] = id
		return nil
	})
	if err != nil {
		return nil, err
	}
	// The same pairs as the VM page's targets (zonedWithAll), for every HBA.
	err = s.each(ctx, `
SELECT DISTINCT m1.wwpn, m2.wwpn, COALESCE((SELECT pp.array FROM pmax_ports pp WHERE pp.wwpn = m2.wwpn LIMIT 1),''),
  COALESCE((SELECT na.cluster FROM ontap_lifs na WHERE na.wwpn = m2.wwpn),''), COALESCE((SELECT na.state FROM ontap_lifs na WHERE na.wwpn = m2.wwpn),'')
FROM hbas h JOIN zone_members m1 ON m1.wwpn = h.wwpn
JOIN zone_members m2 ON m2.zone_id = m1.zone_id AND m2.wwpn != m1.wwpn
WHERE NOT EXISTS (SELECT 1 FROM initiators x WHERE x.wwpn = m2.wwpn)
ORDER BY m1.wwpn, m2.wwpn`, func(rs *sql.Rows) error {
		var hba string
		var t Target
		if err := rs.Scan(&hba, &t.WWPN, &t.Array, &t.Cluster, &t.LIFState); err != nil {
			return err
		}
		t.setVendor()
		b.zoned[hba] = append(b.zoned[hba], t)
		return nil
	})
	if err != nil {
		return nil, err
	}
	b.mask, err = s.loadMasking(ctx)
	return b, err
}

var wwpnRe = regexp.MustCompile(`^(?:[0-9a-f]{2}:){7}[0-9a-f]{2}$`)

// feDirector splits a PowerMax front-end port id "FA-2D:4" into "FA-2D".
func feDirector(port string) string {
	d, _, _ := strings.Cut(port, ":")
	return d
}

// sameDirector matches "1D", "FA-1D" or "fa-1d" against a port's director "FA-1D".
// A port or director stored without its type ("1D:4", a Unisphere that
// prints it so) matches "FA-1D:4" too, so the match drops the type from
// both sides.
func sameDirector(dir, want string) bool {
	return strings.EqualFold(dir, want) || strings.EqualFold(noFEType(dir), noFEType(want))
}

// noFEType drops the director type of a port or director id: "FA-1D:4" -> "1D:4".
func noFEType(s string) string {
	if _, short, ok := strings.Cut(s, "-"); ok {
		return short
	}
	return s
}

// resolve adds one element to d. It fails with an UnknownError when the
// element names nothing SANset knows.
func (s *Snapshot) resolve(ctx context.Context, e Element, d *down) error {
	exists := func(q string, args ...any) (bool, error) {
		var n int
		err := s.db.QueryRowContext(ctx, "SELECT EXISTS ("+q+")", args...).Scan(&n)
		return n == 1, err
	}
	unknown := &UnknownError{Kind: e.Kind, Value: e.Value}
	var ok bool
	var err error
	switch e.Kind {
	case "switch":
		if ok, err = exists("SELECT 1 FROM switches WHERE name = ?", e.Value); ok {
			d.switches[e.Value] = true
		}
	case "fabric":
		if site, f, cut := strings.Cut(e.Value, "/"); cut {
			// One site's fabric (each site has its own A and B): every switch
			// of it; of a switch that carries both fabrics, only this one's VSANs.
			err = s.each(ctx, "SELECT f.switch, (SELECT count(*) FROM "+s.switchFabricsSQL(ctx)+" g WHERE g.switch = f.switch) FROM "+s.switchFabricsSQL(ctx)+" f WHERE f.site = ? AND f.fabric = ?", func(rs *sql.Rows) error {
				var sw string
				var n int
				ok = true
				if err := rs.Scan(&sw, &n); err != nil {
					return err
				}
				if n > 1 {
					d.swFabrics[sw+"\x00"+f] = true
				} else {
					d.switches[sw] = true
				}
				return nil
			}, site, f)
			break
		}
		if ok, err = exists("SELECT 1 FROM "+s.switchFabricsSQL(ctx)+" WHERE fabric = ?", e.Value); ok {
			d.fabrics[e.Value] = true
		}
	case "port":
		sw, port, cut := strings.Cut(e.Value, "/")
		if !cut {
			return BadElement("port must be switch/port")
		}
		if ok, err = exists("SELECT 1 FROM switch_ports WHERE switch = ? AND port = ? UNION ALL SELECT 1 FROM fabric_logins WHERE switch = ? AND port = ?", sw, port, sw, port); ok {
			d.ports[e.Value] = true
		}
	case "fi":
		dom, side, cut := strings.Cut(e.Value, "/")
		if !cut {
			return BadElement("fi must be domain/A or domain/B")
		}
		err = s.each(ctx, "SELECT wwpn FROM ucs_vhbas WHERE domain = ? AND fi = ?", func(rs *sql.Rows) error {
			var w string
			ok = true
			if err := rs.Scan(&w); err != nil {
				return err
			}
			d.initiators[w] = true
			return nil
		}, dom, side)
		if err == nil && !ok {
			ok, err = exists("SELECT 1 FROM ucs_uplinks WHERE domain = ? AND fi = ?", dom, side)
		}
	case "host":
		vc, name, cut := strings.Cut(e.Value, "/")
		if !cut {
			return BadElement("host must be vc/name")
		}
		var id int64
		err = s.db.QueryRowContext(ctx, "SELECT h.id FROM hosts h JOIN vcenters c ON c.id = h.vc_id WHERE c.name = ? AND h.name = ?", vc, name).Scan(&id)
		if ok = err == nil; ok {
			d.hosts[id] = true
		} else if errors.Is(err, sql.ErrNoRows) {
			err = nil
		}
	case "array":
		// The whole array: every front-end port it has goes down with it.
		arr := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(e.Value), "PowerMax "))
		err = s.each(ctx, "SELECT wwpn FROM pmax_ports WHERE array = ?", func(rs *sql.Rows) error {
			var w string
			if err := rs.Scan(&w); err != nil {
				return err
			}
			ok = true
			d.targets[w] = true
			return nil
		}, arr)
		if err == nil && !ok { // not a PowerMax serial: an ONTAP cluster, every FC LIF it has
			err = s.each(ctx, "SELECT wwpn FROM ontap_lifs WHERE cluster = ? COLLATE NOCASE", func(rs *sql.Rows) error {
				var w string
				if err := rs.Scan(&w); err != nil {
					return err
				}
				ok = true
				d.targets[w] = true
				return nil
			}, strings.TrimSpace(e.Value))
		}
	case "node":
		// An ONTAP node takes its FC LIFs down with it. Its LUNs go to the HA
		// partner (takeover), whose LIFs are the lane's remaining paths when zoned.
		cl, node, cut := strings.Cut(strings.TrimSpace(e.Value), "/")
		// The node the LIF is on now (a failed-over or migrated LIF is on its
		// current node, not its home: Target.CurrentNode, as ALUA reads it).
		// A snapshot built before the column was kept has the home node only.
		at := "home_node"
		if s.hasColumn(ctx, "ontap_lifs", "node") {
			at = "COALESCE(NULLIF(TRIM(node), ''), home_node)"
		}
		q, args := "SELECT wwpn FROM ontap_lifs WHERE "+at+" = ? COLLATE NOCASE", []any{cl}
		if cut {
			q, args = "SELECT wwpn FROM ontap_lifs WHERE cluster = ? COLLATE NOCASE AND "+at+" = ? COLLATE NOCASE", []any{cl, node}
			if !strings.HasPrefix(strings.ToLower(node), strings.ToLower(cl)) { // "ntap-01/02" for "ntap-01-02"
				args[1] = cl + "-" + strings.TrimPrefix(node, "-")
			}
		}
		err = s.each(ctx, q, func(rs *sql.Rows) error {
			var w string
			if err := rs.Scan(&w); err != nil {
				return err
			}
			ok = true
			d.targets[w] = true
			return nil
		}, args...)
	case "arrayport", "director":
		v := strings.TrimSpace(e.Value)
		if e.Kind == "arrayport" && wwpnRe.MatchString(strings.ToLower(v)) {
			w := strings.ToLower(v)
			ok, err = exists(`SELECT 1 FROM zone_members WHERE wwpn = ?1 UNION ALL SELECT 1 FROM fabric_logins WHERE wwpn = ?1
UNION ALL SELECT 1 FROM pmax_ports WHERE wwpn = ?1`, w)
			if ok {
				var host bool
				if host, err = exists("SELECT 1 FROM hbas WHERE wwpn = ?", w); host {
					ok = false // a host HBA is not an array port
				}
			}
			if ok {
				d.targets[w] = true
			}
			break
		}
		arr, port, cut := strings.Cut(v, "/")
		if !cut {
			if e.Kind == "director" {
				return BadElement("director must be array/director, e.g. 000120000001/1D")
			}
			return BadElement("arrayport must be array/port (000120000001/FA-2D:4) or a WWPN")
		}
		err = s.each(ctx, "SELECT wwpn, port FROM pmax_ports WHERE array = ?", func(rs *sql.Rows) error {
			var w, p string
			if err := rs.Scan(&w, &p); err != nil {
				return err
			}
			hit := strings.EqualFold(p, port)
			if e.Kind == "arrayport" && !hit {
				// "2D:4" for "FA-2D:4", and "FA-2D:4" for a stored "2D:4"
				hit = strings.EqualFold(noFEType(p), noFEType(port))
			}
			if e.Kind == "director" {
				hit = sameDirector(feDirector(p), port)
			}
			if hit {
				ok = true
				d.targets[w] = true
			}
			return nil
		}, arr)
	default:
		return BadElement(fmt.Sprintf("unknown element kind %q", e.Kind))
	}
	if err != nil {
		return err
	}
	if !ok {
		if a := impactArray(e); a != "" && s.PMaxPortsUnread(ctx, a) {
			unknown.Why = "SANset has the devices of array " + a + " but Unisphere did not list its front-end ports, so it cannot tell which hosts use them (see Settings > Sources)"
		}
		return unknown
	}
	return nil
}

// impactArray is the PowerMax array an array, arrayport or director element names.
func impactArray(e Element) string {
	v := strings.TrimSpace(e.Value)
	switch e.Kind {
	case "array":
		return strings.TrimSpace(strings.TrimPrefix(v, "PowerMax "))
	case "arrayport", "director":
		if a, _, ok := strings.Cut(v, "/"); ok {
			return a
		}
	}
	return ""
}

// ImpactMany is Impact for several elements down at the same time (one
// change window): a VM loses access when every lane of a device runs
// through one of them, even if each alone leaves a path.
//
// A lane is one VM-device-HBA path. It is cut when its HBA, the host, the
// FI or the switch port the HBA logs in to goes down, or when every array
// port zoned with the HBA that can serve the device goes down (the array
// side counts as much as the host side: a switch reboot also cuts hosts
// cabled to other switches whose array ports sit on it). PowerFlex lanes
// go over IP (WWPN ""): only the host takes them down.
func (s *Snapshot) ImpactMany(ctx context.Context, elems []Element) (*Impact, error) {
	if len(elems) == 0 {
		return nil, BadElement("no element")
	}
	d := &down{switches: map[string]bool{}, fabrics: map[string]bool{}, swFabrics: map[string]bool{}, ports: map[string]bool{},
		initiators: map[string]bool{}, targets: map[string]bool{}, hosts: map[int64]bool{}}
	var names []string
	kinds := map[string]bool{}
	fc := 0
	for _, e := range elems {
		names = append(names, e.Kind+" "+e.Value)
		if pflexKinds[e.Kind] {
			continue
		}
		fc++
		if err := s.resolve(ctx, e, d); err != nil {
			return nil, err
		}
		kinds[e.Kind] = true
	}
	if err := s.downChannels(ctx, d); err != nil {
		return nil, err
	}
	pf, pfLost, pfWeak, err := s.pfImpact(ctx, elems)
	if err != nil {
		return nil, err
	}
	if fc == 0 {
		im := &Impact{Target: strings.Join(names, ", "), PowerFlex: pf}
		return im, s.addPFVMs(ctx, im, pfLost, pfWeak)
	}
	im, err := s.impactFC(ctx, d, kinds, names)
	if err != nil {
		return nil, err
	}
	im.PowerFlex = pf
	if err := s.impactStale(ctx, im, elems, kinds); err != nil {
		return nil, err
	}
	return im, s.addPFVMs(ctx, im, pfLost, pfWeak)
}

// downChannels takes a port-channel down when the window takes down all its
// member ports (or the rest are down already). Logins on an NPV uplink name
// the port-channel, never a member, so without this a window on every member
// (or on the one member of a one-member channel) would break "nothing".
func (s *Snapshot) downChannels(ctx context.Context, d *down) error {
	if len(d.ports) == 0 {
		return nil
	}
	pcs, err := s.PortChannels(ctx)
	if err != nil || !pcs.Known {
		return err
	}
	var logins map[string][]string // switch -> login ports, read when a channel goes down
	for _, pc := range pcs.List {
		if d.switches[pc.Switch] || len(pc.Members) == 0 {
			continue
		}
		hit, all := 0, true
		for _, m := range pc.Members {
			switch {
			case d.ports[pc.Switch+"/"+m.Port]:
				hit++
			case portUp(m.State):
				all = false
			}
		}
		if hit == 0 || !all {
			continue
		}
		d.ports[pc.Switch+"/"+pc.Name] = true
		if logins == nil {
			logins = map[string][]string{}
			err := s.each(ctx, "SELECT DISTINCT switch, port FROM fabric_logins", func(rs *sql.Rows) error {
				var sw, p string
				if err := rs.Scan(&sw, &p); err != nil {
					return err
				}
				logins[sw] = append(logins[sw], p)
				return nil
			})
			if err != nil {
				return err
			}
		}
		for _, p := range logins[pc.Switch] { // the login may spell the channel another way
			if portNameKey(p) == portNameKey(pc.Name) {
				d.ports[pc.Switch+"/"+p] = true
			}
		}
	}
	return nil
}

// impactFC is the FC part of ImpactMany.
func (s *Snapshot) impactFC(ctx context.Context, d *down, kinds map[string]bool, names []string) (*Impact, error) {
	b, err := s.loadImpactBase(ctx)
	if err != nil {
		return nil, err
	}
	fabricHit := func(w string) bool {
		h, ok := b.hop[w]
		return ok && (d.fabrics[h[0]] || d.switches[h[1]] || d.ports[h[1]+"/"+h[2]] || d.swFabrics[h[1]+"\x00"+h[0]])
	}
	initHit := func(w string) bool { return d.initiators[w] || fabricHit(w) }
	tgtHit := func(w string) bool { return d.targets[w] || fabricHit(w) }

	// Hosts with a lane the window touches: all their lanes are read, so a
	// device with a lane left elsewhere is not counted lost.
	hosts := map[int64]bool{}
	for id := range d.hosts {
		hosts[id] = true
	}
	for w, id := range b.hbaHost {
		if hosts[id] {
			continue
		}
		if initHit(w) {
			hosts[id] = true
			continue
		}
		for _, t := range b.zoned[w] {
			if tgtHit(t.WWPN) {
				hosts[id] = true
				break
			}
		}
	}
	im := &Impact{Target: strings.Join(names, ", ")}
	if err := s.impactUnknown(ctx, im, kinds, b.fabrics, d); err != nil {
		return nil, err
	}
	if (kinds["switch"] || kinds["port"] || kinds["fabric"]) && b.fabrics >= 2 && s.hasTable(ctx, "hba_login_unknown") {
		// Lanes on HBAs logged in to no switch read while a configured
		// switch is unread: they are left out below (no hop), but they may
		// well be live lanes on that switch: not judged, and said so.
		var n int
		if err := s.impCount(ctx, &n, `SELECT count(*) FROM vm_paths p WHERE p.wwpn IN (SELECT wwpn FROM hba_login_unknown)`); err != nil {
			return nil, err
		}
		if n > 0 && im.Unknown == 0 {
			im.UnknownWhy = "hba"
		}
		im.Unknown += n
	}
	if !kinds["host"] || len(kinds) > 1 {
		// VMs on a host whose export lists no HBA WWPNs have no lane to place:
		// a switch, port or array window may well cut them.
		var n int
		nvme := "" // a namespace the host reaches over NVMe/TCP has its lane (nvme.go): not unknown
		if s.hasTable(ctx, "nvme_paths") {
			nvme = " AND NOT EXISTS (SELECT 1 FROM nvme_paths np WHERE np.host_id = v.host_id AND np.lun_id = l.id)"
		}
		if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM vms v WHERE v.host_id IS NOT NULL
AND NOT EXISTS (SELECT 1 FROM hbas h WHERE h.host_id = v.host_id)
AND EXISTS (SELECT 1 FROM vm_datastores vd JOIN ds_devices dd ON dd.ds_id = vd.ds_id JOIN luns l ON l.naa = dd.naa
  WHERE vd.vm_id = v.id AND NOT EXISTS (SELECT 1 FROM pflex_volumes f WHERE f.lun_id = l.id)`+nvme+`)`).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 && im.Unknown == 0 {
			im.UnknownWhy = "hba"
		}
		im.Unknown += n
	}
	if im.Transit, err = s.transit(ctx, d, b); err != nil {
		return nil, err
	}
	if len(hosts) == 0 {
		return im, nil
	}

	// Lane states: 0 untouched, 1 weakened (some array ports down), 2 cut.
	const (
		untouched = iota
		weakened
		cut
		dead // already carries no I/O: no zoned array port is logged in
		// unknownLane: the lane's surviving array ports are logged in on no
		// switch read while a configured switch is unread: maybe live
		// there, maybe not. Counted as Unknown and kept as a lane that
		// survives (not claimed lost).
		unknownLane
	)
	type laneKey struct{ hba, platform, array, pgs string }
	laneState := map[laneKey]int{}
	laneCut := map[laneKey]int{} // paths (HBA x target port) of the lane the window cuts
	// zonedLive lists the array ports that carry this HBA's I/O to the
	// device (laneTargets). A non-zero status says the lane is dead already
	// (dead) or not judged (unknownLane).
	zonedLive := func(hba, platform, array string, ps portSet) (ts []Target, status int) {
		ts, maybe, isDead := b.laneTargets(hba, platform, array, ps)
		if isDead {
			return nil, dead
		}
		if maybe > 0 && (len(ts) == 0 || allHit(ts, tgtHit)) {
			return ts, unknownLane
		}
		return ts, untouched
	}
	// ps: the device's port groups for this HBA (PowerMax with masking read).
	state := func(hostID int64, hba, platform, array string, ps portSet) int {
		if d.hosts[hostID] {
			return cut
		}
		if hba == "" { // PowerFlex over IP
			return untouched
		}
		k := laneKey{hba, platform, array, ps.key}
		if st, ok := laneState[k]; ok {
			return st
		}
		st := untouched
		ts, status := zonedLive(hba, platform, array, ps)
		if status == dead { // no zoned port serves it: the window cuts nothing that was carrying I/O
			laneState[k] = status
			return status
		}
		if initHit(hba) {
			st = cut
			laneCut[k] = len(ts)
		} else if status != untouched {
			laneState[k] = status
			return status
		} else {
			hit := 0
			for _, t := range ts {
				if tgtHit(t.WWPN) {
					hit++
				}
			}
			switch {
			case hit > 0 && hit == len(ts):
				st = cut
			case hit > 0:
				st = weakened
			}
			laneCut[k] = hit
		}
		laneState[k] = st
		return st
	}

	type dev struct{ total, cut, touched int }
	type vmAgg struct {
		devs  map[int64]*dev
		lanes int
	}
	vms := map[int64]*vmAgg{}
	ids := make([]int64, 0, len(hosts))
	for id := range hosts {
		ids = append(ids, id)
	}
	hj, _ := json.Marshal(ids)
	platformOf := map[int64][2]string{}
	err = s.each(ctx, `
SELECT p.vm_id, p.lun_id, p.wwpn, p.host_id, l.pm_array, l.naa, l.sys, EXISTS(SELECT 1 FROM ontap_luns o WHERE o.lun_id = p.lun_id)
FROM vm_paths p JOIN luns l ON l.id = p.lun_id
WHERE p.host_id IN (SELECT value FROM json_each(?)) AND p.host_sees_lun = 1`, func(rs *sql.Rows) error {
		var vm, lun, host int64
		var wwpn, arr, naa, sys string
		var onta bool
		if err := rs.Scan(&vm, &lun, &wwpn, &host, &arr, &naa, &sys, &onta); err != nil {
			return err
		}
		// A lane on an HBA logged in to no switch carries no I/O. When both
		// fabrics are polled such a lane is dead, not unknown: it must not
		// count as the path that survives (as the builder's single-fabric check).
		if wwpn != "" && b.fabrics >= 2 {
			if _, ok := b.hop[wwpn]; !ok {
				return nil
			}
		}
		pa, ok := platformOf[lun]
		if !ok {
			switch {
			case arr != "":
				pa = [2]string{"powermax", arr}
			case NetAppSerial(naa) != "" || onta: // onta without a serial: an NVMe namespace (eui.*)
				pa = [2]string{"netapp", sys} // sys: the ONTAP cluster, when Harvest lists the LUN
			}
			platformOf[lun] = pa
		}
		// An eui. device with no PowerMax or NetApp record (PowerFlex, NVMe, a
		// source not read): its path type is not known, so no FC lane is drawn
		// through the host's HBAs. A host that goes down still loses it
		// (the host rows below).
		if pa[0] == "" && wwpn != "" && euiLike(naa) && !d.hosts[host] {
			return nil
		}
		var ps portSet
		if pa[0] == "powermax" && wwpn != "" {
			ps = b.mask.ports(lun, pa[1], wwpn)
		}
		st := state(host, wwpn, pa[0], pa[1], ps)
		if st == dead {
			return nil
		}
		if st == unknownLane {
			if im.Unknown == 0 {
				im.UnknownWhy = "login"
			}
			im.Unknown++
			st = untouched // not claimed lost: said unknown
		}
		if pa[0] == "powermax" && wwpn != "" && !ps.ok && st != untouched {
			im.ByZoning++
		}
		a := vms[vm]
		if a == nil {
			a = &vmAgg{devs: map[int64]*dev{}}
			vms[vm] = a
		}
		dv := a.devs[lun]
		if dv == nil {
			dv = &dev{}
			a.devs[lun] = dv
		}
		dv.total++
		if st == cut {
			dv.cut++
		}
		if st != untouched {
			dv.touched++
			a.lanes++
			im.PathsCut += laneCut[laneKey{wwpn, pa[0], pa[1], ps.key}]
		}
		return nil
	}, string(hj))
	if err != nil {
		return nil, err
	}
	type res struct {
		id   int64
		v    ImpactVM
		lost bool
	}
	var hit []res
	var hitIDs []int64
	// A host taken down loses every VM it runs, also those with no path row:
	// a host whose export lists no HBA WWPNs (iSCSI, NVMe, adapters not read)
	// gets none, and "reboot this host" listed none of its VMs.
	if len(d.hosts) > 0 {
		hj, _ := json.Marshal(slices.Sorted(maps.Keys(d.hosts)))
		err = s.each(ctx, `SELECT v.id, (SELECT count(DISTINCT dd.naa) FROM vm_datastores vd JOIN ds_devices dd ON dd.ds_id = vd.ds_id WHERE vd.vm_id = v.id)
  + (SELECT count(*) FROM vm_rdms r WHERE r.vm_id = v.id)
FROM vms v WHERE v.host_id IN (SELECT value FROM json_each(?))`, func(rs *sql.Rows) error {
			var id int64
			var n int
			if err := rs.Scan(&id, &n); err != nil {
				return err
			}
			if a := vms[id]; a == nil && n > 0 { // no SAN device: no SAN impact
				vms[id] = &vmAgg{devs: map[int64]*dev{}, lanes: 1}
				for i := 0; i < n; i++ { // n devices, each cut
					vms[id].devs[int64(-1-i)] = &dev{total: 1, cut: 1, touched: 1}
				}
			}
			return nil
		}, string(hj))
		if err != nil {
			return nil, err
		}
	}
	for id, a := range vms {
		if a.lanes == 0 {
			continue
		}
		r := res{id: id}
		lost, touched := 0, 0
		for _, dv := range a.devs {
			if dv.touched > 0 {
				touched++
			}
			if dv.cut == dv.total {
				lost++
			}
		}
		r.lost = lost > 0
		r.v.Devices = touched
		if r.lost {
			r.v.Devices = lost
		}
		im.Lanes += a.lanes
		hit = append(hit, r)
		hitIDs = append(hitIDs, id)
	}
	// A host reboot cuts its own paths whatever the port group says: the
	// zoning caveat only matters when fabric or array parts go down.
	if im.ByZoning > 0 && !(len(kinds) == 1 && kinds["host"]) {
		im.ByZoningNote = fmt.Sprintf("%s PowerMax path%s judged by zoning alone: SANset has no masking view for the device, so a port group narrower than the zoning is not seen.",
			commas(im.ByZoning), map[bool]string{true: " is", false: "s are"}[im.ByZoning == 1])
	}
	if len(hit) == 0 {
		return im, nil
	}
	vj, _ := json.Marshal(hitIDs)
	info := map[int64]ImpactVM{}
	err = s.each(ctx, `SELECT v.id, c.name, v.name, COALESCE(v.host_name,''), COALESCE(v.cluster,'')
FROM vms v JOIN vcenters c ON c.id = v.vc_id WHERE v.id IN (SELECT value FROM json_each(?))`, func(rs *sql.Rows) error {
		var id int64
		var v ImpactVM
		if err := rs.Scan(&id, &v.VC, &v.Name, &v.Host, &v.Cluster); err != nil {
			return err
		}
		info[id] = v
		return nil
	}, string(vj))
	if err != nil {
		return nil, err
	}
	for i := range hit {
		n := hit[i].v.Devices
		hit[i].v = info[hit[i].id]
		hit[i].v.Devices = n
	}
	sort.Slice(hit, func(i, j int) bool {
		if hit[i].v.VC != hit[j].v.VC {
			return hit[i].v.VC < hit[j].v.VC
		}
		return hit[i].v.Name < hit[j].v.Name
	})
	for _, r := range hit {
		if r.lost {
			im.LoseAccess = append(im.LoseAccess, r.v)
		} else {
			im.LoseRedundancy = append(im.LoseRedundancy, r.v)
		}
	}
	return im, nil
}

// transit reports the ISLs on the switches and ports taken down. A lane is
// placed only by where its two ends log in, so a core switch that only
// carries ISL traffic would look like "nothing breaks". SANset does not read
// FSPF routes or ISL peers (show fspf, show topology), so it does not guess
// which lanes cross it: it says they are not counted, and how many host
// HBAs reach their array ports over some ISL. Nil when no ISL is down, the
// whole fabric is, or no lane has both ends on other switches (then none
// can only pass through).
func (s *Snapshot) transit(ctx context.Context, d *down, b *impactBase) (*Transit, error) {
	tr := &Transit{}
	fabrics := map[string]bool{}
	// One per link (PortKind): the members of an ISL port-channel are not
	// counted next to it; an F/TF port-channel to a UCS FI is no ISL.
	var sws []string
	for sw := range d.switches {
		sws = append(sws, sw)
	}
	sort.Strings(sws)
	isls, err := s.islPorts(ctx, sws)
	if err != nil {
		return nil, err
	}
	perSw := map[string]int{}
	fabOf := map[string]string{}
	for _, p := range isls {
		perSw[p.Switch]++
		fabOf[p.Switch] = p.Fabric
	}
	for _, sw := range sws {
		if n := perSw[sw]; n > 0 && !d.fabrics[fabOf[sw]] {
			tr.Switches = append(tr.Switches, sw)
			tr.ISLPorts += n
			fabrics[fabOf[sw]] = true
		}
	}
	for p := range d.ports {
		sw, port, _ := strings.Cut(p, "/")
		if d.switches[sw] {
			continue
		}
		var isl bool
		var fab string
		var state, mode string
		var logins int
		err := s.db.QueryRowContext(ctx, `SELECT COALESCE(p.state,''), COALESCE(p.mode,''), p.logins, COALESCE(`+s.portFabricSQL(ctx, "p", "w")+`,'') FROM switch_ports p
LEFT JOIN switches w ON w.name = p.switch WHERE p.switch = ?1 AND p.port = ?2`, sw, port).Scan(&state, &mode, &logins, &fab)
		if err != nil && err != sql.ErrNoRows {
			return nil, err
		}
		if err == nil {
			isl = PortKind(PortFacts{Name: port, Mode: mode, State: state, Logins: logins, MemberModes: s.memberModes(ctx, sw, port)}) == KindISL
		}
		if isl && !d.fabrics[fab] {
			tr.Switches = append(tr.Switches, p)
			tr.ISLPorts++
			fabrics[fab] = true
		}
	}
	if len(tr.Switches) == 0 {
		return nil, nil
	}
	sort.Strings(tr.Switches)
	downSw := func(sw string) bool { return d.switches[sw] }
	for w := range b.hbaHost {
		h, ok := b.hop[w]
		if !ok || !fabrics[h[0]] || downSw(h[1]) {
			continue
		}
		for _, t := range b.zoned[w] {
			if th, ok := b.hop[t.WWPN]; ok && th[0] == h[0] && th[1] != h[1] && !downSw(th[1]) {
				tr.Crossing++
				break
			}
		}
	}
	if tr.Crossing == 0 {
		// Every lane on this fabric has an end on a switch taken down, or
		// both ends on one switch: none can only pass through.
		return nil, nil
	}
	if g, ok, err := s.islGraph(ctx, d, fabrics); err != nil {
		return nil, err
	} else if ok {
		tr.Checked = true
		// Before: the same graph with nothing down. A host and array port
		// with no ISL route between them today (separate sites, or a fabric
		// split already) are not cut by this change.
		g0, _, err := s.islGraph(ctx, &down{switches: map[string]bool{}, ports: map[string]bool{}}, fabrics)
		if err != nil {
			return nil, err
		}
		for w := range b.hbaHost {
			h, ok := b.hop[w]
			if !ok || !fabrics[h[0]] || downSw(h[1]) {
				continue
			}
			for _, t := range b.zoned[w] {
				if th, ok := b.hop[t.WWPN]; ok && th[0] == h[0] && th[1] != h[1] && !downSw(th[1]) && !g.reach(h[1], th[1]) && g0.reach(h[1], th[1]) {
					tr.Cut++
					break
				}
			}
		}
		if tr.Cut == 0 {
			tr.Note = fmt.Sprintf("Checked with the ISL map: the %s host HBAs that reach array ports on other switches keep a route through other ISLs.", commas(tr.Crossing))
			return tr, nil
		}
		tr.Note = fmt.Sprintf("ISL map: %s host HBA%s lose every route to some of their array ports on other switches. Their VMs are not in the counts above: check them before the change.",
			commas(tr.Cut), map[bool]string{true: "", false: "s"}[tr.Cut == 1])
		return tr, nil
	}
	what := "carries"
	if len(tr.Switches) > 1 {
		what = "carry"
	}
	tr.Note = fmt.Sprintf("Transit: %s %s %s ISL port%s. Paths that only pass through (neither the host HBA nor the array port on it) are not counted: SANset does not read FSPF routes.",
		strings.Join(tr.Switches, ", "), what, commas(tr.ISLPorts), map[bool]string{true: "", false: "s"}[tr.ISLPorts == 1])
	tr.Note += fmt.Sprintf(" %s host HBAs on this fabric reach array ports on another switch; check which of them route through it (show fspf internal route).", commas(tr.Crossing))
	return tr, nil
}

// islGraph is the ISL map of the given fabrics with the switches and ISL
// ports taken down removed. ok is false when some switch of these fabrics
// has no ISL peer read (older snapshot or a refusing release).
type islGraphT map[string][]string

func (g islGraphT) reach(a, b string) bool {
	seen := map[string]bool{a: true}
	q := []string{a}
	for len(q) > 0 {
		x := q[0]
		q = q[1:]
		if x == b {
			return true
		}
		for _, y := range g[x] {
			if !seen[y] {
				seen[y] = true
				q = append(q, y)
			}
		}
	}
	return false
}

func (s *Snapshot) islGraph(ctx context.Context, d *down, fabrics map[string]bool) (islGraphT, bool, error) {
	m, err := s.FabricMap(ctx)
	if err != nil || !m.Known {
		return nil, false, err
	}
	for _, x := range m.Switches {
		if fabrics[x.Fabric] && !x.ISLsRead {
			return nil, false, nil
		}
	}
	up := func(st string) bool { return st == "" || isUpState(st) }
	g := islGraphT{}
	for _, l := range m.Links {
		if d.switches[l.A] || d.switches[l.B] || d.ports[l.A+"/"+l.APort] || d.ports[l.B+"/"+l.BPort] || !up(l.State) || !up(l.BState) {
			continue
		}
		if l.Members > 0 && l.MembersUp == 0 {
			continue
		}
		g[l.A] = append(g[l.A], l.B)
		g[l.B] = append(g[l.B], l.A)
	}
	return g, true, nil
}

// unreadZoneSwitches lists the switches of a fabric whose zoneset no switch
// reported. A fabric is site + letter (each site has its own A and B), so
// fabric B read at one site leaves the other site's fabric B unknown.
// A switch that carries both fabrics counts for both.
func (s *Snapshot) unreadZoneSwitches(ctx context.Context) string {
	sf := s.switchFabricsSQL(ctx)
	return `SELECT f.switch FROM ` + sf + ` f WHERE NOT EXISTS
  (SELECT 1 FROM ` + sf + ` z JOIN switches zs ON zs.name = z.switch WHERE z.site = f.site AND z.fabric = f.fabric AND zs.zones_read = 1)`
}

// impactUnknown counts the FC lanes SANset cannot judge for these kinds.
func (s *Snapshot) impactUnknown(ctx context.Context, im *Impact, kinds map[string]bool, fabrics int, d *down) error {
	fd := []string{}
	for f := range d.fabrics {
		fd = append(fd, f)
	}
	fj, _ := json.Marshal(fd)
	fabricsDown := string(fj)
	switch {
	case kinds["fi"]:
		im.UnknownWhy = "ucs"
		return s.impCount(ctx, &im.Unknown, `SELECT count(*) FROM vm_paths p WHERE p.wwpn != '' AND NOT EXISTS (SELECT 1 FROM ucs_vhbas u WHERE u.wwpn = p.wwpn)`)
	case (kinds["switch"] || kinds["port"] || kinds["fabric"]) && fabrics < 2:
		im.UnknownWhy = "hba"
		return s.impCount(ctx, &im.Unknown, `SELECT count(*) FROM vm_paths p WHERE p.wwpn != '' AND NOT EXISTS (SELECT 1 FROM wwpn_hop h WHERE h.wwpn = p.wwpn)`)
	case kinds["array"] || kinds["arrayport"] || kinds["director"] || kinds["node"] || kinds["switch"] || kinds["port"]:
		// Lanes on a fabric whose zoneset no switch reported: which array ports
		// they use is not known, so a switch or port that only the array side
		// of such a lane logs in to would look safe.
		im.UnknownWhy = "zoning"
		if !kinds["array"] && !kinds["arrayport"] && !kinds["director"] && !kinds["node"] {
			return s.impCount(ctx, &im.Unknown, `SELECT count(*) FROM vm_paths p JOIN wwpn_hop h ON h.wwpn = p.wwpn
WHERE h.switch IN (`+s.unreadZoneSwitches(ctx)+`)
  AND h.fabric NOT IN (SELECT value FROM json_each(?))`, fabricsDown)
		}
		return s.impCount(ctx, &im.Unknown, `SELECT count(*) FROM vm_paths p JOIN wwpn_hop h ON h.wwpn = p.wwpn
WHERE h.switch IN (`+s.unreadZoneSwitches(ctx)+`)`)
	}
	return nil
}

// allHit: every target is taken down by the window.
func allHit(ts []Target, hit func(string) bool) bool {
	for _, t := range ts {
		if !hit(t.WWPN) {
			return false
		}
	}
	return true
}

// impactStale marks an answer that rests on switch or UCS data that stopped
// refreshing. A switch that has not answered for MDSMaxAge keeps its last
// logins (an HBA is not called logged out because its switch is unreachable),
// so a lane may be judged by a login that moved, and a window on that switch
// or on its neighbours is not a certain answer. Same for an FI of a UCS
// domain Central lost sight of. Host-only windows do not read logins.
func (s *Snapshot) impactStale(ctx context.Context, im *Impact, elems []Element, kinds map[string]bool) error {
	var notes []string
	if un := s.metaList(ctx, MetaUnreadVCenters); len(un) > 0 {
		notes = append(notes, fmt.Sprintf("The export of vCenter %s could not be read: its VMs are missing from this answer.", listFirst(un, 3)))
	}
	if len(kinds) > 1 || !kinds["host"] {
		sw, err := s.Switches(ctx)
		if err != nil {
			return err
		}
		if un := s.metaList(ctx, MetaUnreadSwitches); len(un) > 0 {
			notes = append(notes, fmt.Sprintf("Switch %s was not read (down since the start, or no logins), so its hosts, array ports and zones are missing from this answer.", listFirst(un, 3)))
		} else if len(sw) == 0 {
			notes = append(notes, "No switch is read, so which hosts reach this through the fabric is not known.")
		}
		var late []string
		for _, w := range sw {
			if !w.Stale {
				continue
			}
			im.StaleSwitches = append(im.StaleSwitches, w.Name)
			late = append(late, w.Name+" (last read "+w.Collected+")")
		}
		if len(late) > 0 {
			// With 12 switches down the note named all 12 with their times (4+ lines); more than 3 fold to a count and the first three.
			who := "Switch " + strings.Join(late, ", ")
			if len(late) > 3 {
				who = fmt.Sprintf("%d switches (%s and %d more)", len(late), strings.Join(im.StaleSwitches[:3], ", "), len(late)-3)
			}
			notes = append(notes, fmt.Sprintf("%s has not answered for over %s: its logins and zones are as it last reported them, so a host or array port may have moved or logged out since.",
				who, MDSMaxAge))
		}
	}
	if kinds["port"] {
		// A switch port that is not up already carries nothing: the hosts that
		// logged in through it are gone or moved, so an empty list is not "safe".
		for _, e := range elems {
			sw, port, cut := strings.Cut(e.Value, "/")
			if e.Kind != "port" || !cut {
				continue
			}
			var st string
			err := s.db.QueryRowContext(ctx, `SELECT state FROM switch_ports WHERE switch = ? AND port = ? ORDER BY state = 'up' LIMIT 1`, sw, port).Scan(&st)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			if l := strings.ToLower(st); l != "" && l != "up" && l != "trunking" {
				notes = append(notes, fmt.Sprintf("Port %s is %s now, so the hosts that logged in through it may already be cut or moved.", e.Value, st))
			}
		}
	}
	if kinds["fi"] && s.hasTable(ctx, "ucs_domain_state") {
		for _, e := range elems {
			if e.Kind != "fi" {
				continue
			}
			dom := e.Value
			if i := strings.LastIndex(dom, "/"); i >= 0 {
				dom = dom[:i]
			}
			var why string
			var since int64
			err := s.db.QueryRowContext(ctx, `SELECT reason, since FROM ucs_domain_state WHERE domain = ?`, dom).Scan(&why, &since)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			im.StaleDomains = append(im.StaleDomains, dom)
			if len(im.StaleDomains) <= 2 {
				notes = append(notes, fmt.Sprintf("UCS Central cannot see domain %s (%s, since %s): its vHBAs and uplinks are the last good read.",
					dom, why, time.Unix(since, 0).UTC().Format("2006-01-02 15:04")))
			}
		}
		if n := len(im.StaleDomains); n > 2 {
			// Past two domains one sentence for the rest (the full list is StaleDomains).
			more := ""
			if n > 5 {
				more = " and more"
			}
			notes = append(notes, fmt.Sprintf("UCS Central also cannot see %d more domains (%s): their vHBAs and uplinks are the last good read.", n-2, strings.Join(im.StaleDomains[2:min(n, 5)], ", ")+more))
		}
	}
	if len(notes) == 0 {
		return nil
	}
	im.CheckFirst = true
	tail := "Treat the lists as a minimum and check first."
	if len(im.LoseAccess)+len(im.LoseRedundancy) == 0 {
		tail = "No VM is listed as affected, but that is not a safe answer on old data. Check first."
	}
	im.StaleNote = strings.Join(notes, " ") + " " + tail
	return nil
}

// metaList reads a comma separated meta value ("" or a missing key: nil).
func (s *Snapshot) metaList(ctx context.Context, key string) []string {
	var v string
	_ = s.db.QueryRowContext(ctx, "SELECT value FROM meta WHERE key=?", key).Scan(&v)
	if v == "" {
		return nil
	}
	return strings.Split(v, ",")
}

// listFirst names up to n of names and counts the rest.
func listFirst(names []string, n int) string {
	if len(names) <= n {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:n], ", "), len(names)-n)
}

// laneTargets lists the array ports that carry hba's I/O to a device of
// platform on array: zoned, of its platform and cluster, in the device's
// port groups (ps, PowerMax with masking read), logged in to a polled switch
// and not a LIF that is down. dead: the lane carries no I/O already (zoned to
// nothing on a read fabric, only to other arrays' ports, outside the port
// groups, LIFs down, or every port logged in nowhere). maybe: with two
// fabrics polled, zoned ports logged in on no switch read while a configured
// switch is unread (they may be live there); they are not in ts.
func (b *impactBase) laneTargets(hba, platform, array string, ps portSet) (ts []Target, maybe int, dead bool) {
	r := &PathRow{Platform: platform, Array: array}
	if platform == "netapp" {
		r.Array = ""
		if array != "" {
			r.NetApp = &NALUN{Cluster: array}
		}
	}
	ts = targetsFor(r, b.zoned[hba])
	if len(ts) == 0 {
		// Zoned to nothing on a fabric whose zoneset was read: no path.
		if h, ok := b.hop[hba]; ok && b.zonesRead[h[1]] {
			return nil, 0, true
		}
	} else if array != "" {
		// Zoned only to ports of other arrays (targetsFor keeps them when it
		// finds no match, for ports it does not know): none of this device's.
		own := 0
		for _, t := range ts {
			if platform == "powermax" && t.Array == array || platform == "netapp" && t.Cluster == array {
				own++
			}
		}
		if own == 0 && (platform == "powermax" && b.listedArrays[array] || platform == "netapp" && b.listedClusters[array]) {
			return nil, 0, true
		}
	}
	if ps.ok && len(ts) > 0 {
		// Only the array ports of the device's port groups serve it:
		// zoned ports outside them carry none of its I/O. None left:
		// this HBA has no path to the device at all.
		in := ts[:0:0]
		for _, t := range ts {
			if ps.ports[t.WWPN] {
				in = append(in, t)
			}
		}
		if len(in) == 0 {
			return nil, 0, true
		}
		ts = in
	}
	// A LIF that is down carries no I/O, with one polled fabric or two.
	if len(ts) > 0 {
		up := ts[:0:0]
		for _, t := range ts {
			if !t.Down() {
				up = append(up, t)
			}
		}
		if len(up) == 0 {
			return nil, 0, true
		}
		ts = up
	}
	if b.fabrics >= 2 && len(ts) > 0 {
		// An array port logged in to no polled switch carries no I/O
		// (as an HBA logged in nowhere): it is not a lane that
		// survives. With every zoned port logged out the lane is dead
		// before the window and is left out.
		live := ts[:0:0]
		for _, t := range ts {
			if _, ok := b.hop[t.WWPN]; ok {
				live = append(live, t)
			} else if b.loginsUnknown {
				maybe++
			}
		}
		if len(live) == 0 && maybe == 0 {
			return nil, 0, true
		}
		ts = live
	}
	return ts, maybe, false
}
