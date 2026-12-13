package topology

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Switch is one polled MDS switch with its counts.
type Switch struct {
	Name, Fabric, Collected string
	ZonesRead               bool
	Ports, PortsUp, Logins  int
	HostHBAs                int // logins that are known ESXi HBAs
	AnalyticsPorts          []string
	AnalyticsNote           string // why there is no flow data, when AnalyticsPorts is empty
	Site                    string // its data center (docs/sites.md)
	// FlogiState: how its FLOGI read went (read, refused, npv, failed), "" in
	// an inventory saved before it; FlogiWhy the plain reason. Not "read" means
	// its login table is not known (HBAs behind it are "login not known").
	FlogiState, FlogiWhy string `json:",omitempty"`
	// Stale: its inventory is more than MDSMaxAge older than the snapshot
	// (the switch has not answered for hours): its ports, logins and zones
	// are as it last reported them.
	Stale bool `json:",omitempty"`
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
		sites := s.SiteMap(ctx, SiteSwitch)
		for i := range s.switches {
			s.switches[i].Site = sites[s.switches[i].Name]
		}
	}
	return append([]Switch(nil), s.switches...), nil
}

func (s *Snapshot) readSwitches(ctx context.Context) ([]Switch, error) {
	var built string
	_ = s.db.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = 'built_at'").Scan(&built)
	bt, _ := time.Parse(time.RFC3339, built)
	fl := "'', ''" // snapshots before flogi_state have no such column
	if s.hasColumn(ctx, "switches", "flogi_state") {
		fl = "w.flogi_state, w.flogi_why"
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT w.name, w.fabric, w.collected, w.zones_read, w.analytics_ports, w.analytics_note, `+fl+`,
 (SELECT count(*) FROM switch_ports p WHERE p.switch = w.name AND p.port NOT LIKE 'port-channel%' AND p.port NOT LIKE 'san-port-channel%'),
 (SELECT count(*) FROM switch_ports p WHERE p.switch = w.name AND p.port NOT LIKE 'port-channel%' AND p.port NOT LIKE 'san-port-channel%' AND lower(p.state) IN ('up','trunking')),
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
		if err := rows.Scan(&w.Name, &w.Fabric, &w.Collected, &w.ZonesRead, &ap, &w.AnalyticsNote, &w.FlogiState, &w.FlogiWhy, &w.Ports, &w.PortsUp, &w.Logins, &w.HostHBAs); err != nil {
			return nil, err
		}
		w.AnalyticsPorts = strings.Fields(ap)
		if c, err := time.Parse(time.RFC3339, w.Collected); err == nil && c.Year() > 1 && !bt.IsZero() && bt.Sub(c) > MDSMaxAge {
			w.Stale = true
		}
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
	// ZonesUnread: no switch of this login's fabric had its active zoneset
	// read, so Zones 0 means "not known", not "in no zone".
	ZonesUnread      bool   `json:",omitempty"`
	Array, ArrayPort string `json:",omitempty"` // PowerMax serial and port ("FA-1D:4"), or NetApp cluster and FC LIF ("svm1/lif2"), when the login is an array front-end port
	// FI is "domain/A" when the login is a UCS fabric interconnect's NPV
	// uplink; ViaFI is "domain/A" when it is a UCS server vHBA behind one.
	FI    string `json:",omitempty"`
	ViaFI string `json:",omitempty"`
}

// SwitchDetail is the switch page.
type SwitchDetail struct {
	Switch
	PortList []SwitchPort
	// PortChannels: each port-channel and its members; PortChannelsKnown is
	// false on a snapshot built before membership was read.
	PortChannels      []PortChannel
	PortChannelsKnown bool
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
	sf := s.switchFabricsSQL(ctx)
	rows, err = s.db.QueryContext(ctx, `
SELECT l.port, l.wwpn, COALESCE(c.name,''), COALESCE(h.name,''), (SELECT count(DISTINCT z.fabric || '/' || COALESCE(z.vsan,0) || '/' || z.name) FROM zone_members m JOIN zones z ON z.id = m.zone_id WHERE m.wwpn = l.wwpn),
  COALESCE(pp.array, nl.cluster, ''), COALESCE(pp.port, nl.svm || '/' || nl.name, ''),
  COALESCE((SELECT u.domain || '/' || u.fi FROM ucs_uplinks u WHERE u.wwpn = l.wwpn LIMIT 1), ''),
  COALESCE((SELECT v.domain || '/' || v.fi FROM ucs_vhbas v WHERE v.wwpn = l.wwpn), ''),
  NOT EXISTS (SELECT 1 FROM `+sf+` f2 JOIN switches s2 ON s2.name = f2.switch WHERE f2.fabric = l.fabric AND f2.site = COALESCE((SELECT s1.site FROM switches s1 WHERE s1.name = l.switch), '') AND s2.zones_read = 1)
FROM fabric_logins l
LEFT JOIN pmax_ports pp ON pp.wwpn = l.wwpn AND pp.array = (SELECT min(x.array) FROM pmax_ports x WHERE x.wwpn = l.wwpn)
LEFT JOIN ontap_lifs nl ON nl.wwpn = l.wwpn
LEFT JOIN hbas b ON b.wwpn = l.wwpn LEFT JOIN hosts h ON h.id = b.host_id LEFT JOIN vcenters c ON c.id = h.vc_id
WHERE l.switch = ? ORDER BY l.port, l.wwpn`, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var port string
		var l PortLogin
		if err := rows.Scan(&port, &l.WWPN, &l.VC, &l.Host, &l.Zones, &l.Array, &l.ArrayPort, &l.FI, &l.ViaFI, &l.ZonesUnread); err != nil {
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
	if err := rows.Err(); err != nil {
		return nil, err
	}
	markFIPortChannelLogins(d.PortList)
	pcs, err := s.PortChannels(ctx)
	if err != nil {
		return nil, err
	}
	d.PortChannels, d.PortChannelsKnown = pcs.BySwitch(name), pcs.Known
	return &d, nil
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

// FI is one side of a UCS domain.
type FI struct {
	Domain, Side              string
	VHBAs, Uplinks, UplinksUp int
	ESXiHBAs                  int // vHBAs that are known ESXi HBAs
	Site                      string
	// PortChannels: SAN port-channel ids; SpeedGbps: the speed of the
	// uplinks that are up (0 when UCS reports no speed).
	PortChannels []string
	SpeedGbps    int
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
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	sites := s.SiteMap(ctx, SiteUCS)
	info := s.hasTable(ctx, "ucs_uplink_info")
	for i := range out {
		f := &out[i]
		f.Site = sites[f.Domain]
		err := s.each(ctx, "SELECT DISTINCT pc FROM ucs_uplinks WHERE domain = ? AND fi = ? AND pc != '' ORDER BY pc", func(rs *sql.Rows) error {
			var pc string
			if err := rs.Scan(&pc); err != nil {
				return err
			}
			f.PortChannels = append(f.PortChannels, pc)
			return nil
		}, f.Domain, f.Side)
		if err != nil {
			return nil, err
		}
		if info {
			_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(sum(i.speed),0) FROM ucs_uplinks u JOIN ucs_uplink_info i ON i.domain = u.domain AND i.fi = u.fi AND i.port = u.port
WHERE u.domain = ? AND u.fi = ? AND lower(u.state) IN ('up','link-up')`, f.Domain, f.Side).Scan(&f.SpeedGbps)
		}
	}
	return out, nil
}

// FabricPort is one switch port with what logs in on it, for the fabric page.
type FabricPort struct {
	Switch, Fabric, Port, State string
	Logins                      int
	WWPN                        string // first login on the port
	Host                        string // vc/host when that login is a known ESXi HBA
	Zoned                       bool   // that login is in an active zone
	Mode                        string // F, E, TE, NP, ... as the switch reports it
	Array                       string // PowerMax serial or NetApp cluster when that login is an array front-end port
	ArrayPort                   string // its port id ("FA-1D:4", or the LIF "svm/lif")
	// LastSeen: nothing is logged in now; WWPN (and Host, Array) is the
	// last login the change history saw on the port (a flapping HBA).
	LastSeen bool
	// FIUplink: that login is a UCS fabric interconnect's NPV uplink. The FI's
	// own login is never zoned (the vHBAs behind it are), so it is not "not zoned".
	FIUplink bool
	// MemberModes: a port-channel's members' modes (for PortKind), not sent.
	MemberModes []string `json:"-"`
	// Channel: the port-channel this port is a member of (not sent).
	Channel string `json:"-"`
}

// lastLoginCTE is, per "switch/port", the WWPN of the newest login change
// (in or out) in the change history.
const lastLoginCTE = `last AS (
 SELECT substr(rp.ref, 6) AS sp, substr(rw.ref, 6) AS wwpn, max(c.id) AS id
 FROM changes c
 JOIN change_refs rp ON rp.change_id = c.id AND rp.ref >= 'port:' AND rp.ref < 'port;'
 JOIN change_refs rw ON rw.change_id = c.id AND rw.ref >= 'wwpn:' AND rw.ref < 'wwpn;'
 WHERE c.kind = 'login' GROUP BY sp)`

// LastPorts is, for WWPNs not logged in now, the switch, port and fabric of
// their newest login change: where a flapping HBA was last seen.
func (s *Snapshot) LastPorts(ctx context.Context, wwpns []string) (map[string][3]string, error) {
	out := map[string][3]string{}
	if len(wwpns) == 0 {
		return out, nil
	}
	refs := make([]any, len(wwpns))
	for i, w := range wwpns {
		refs[i] = "wwpn:" + w
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT substr(rw.ref, 6), substr(rp.ref, 6), max(c.id)
FROM change_refs rw JOIN changes c ON c.id = rw.change_id AND c.kind = 'login'
JOIN change_refs rp ON rp.change_id = c.id AND rp.ref >= 'port:' AND rp.ref < 'port;'
WHERE rw.ref IN (?`+strings.Repeat(",?", len(refs)-1)+`) GROUP BY rw.ref`, refs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var w, sp string
		var id int64
		if err := rows.Scan(&w, &sp, &id); err != nil {
			return nil, err
		}
		sw, port, _ := strings.Cut(sp, "/")
		out[w] = [3]string{sw, port, ""}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for w, v := range out {
		var f string
		q := `SELECT fabric FROM switches WHERE name = ?1`
		if s.hasTable(ctx, "port_fabrics") { // a switch that carries both fabrics: the port's own
			q = `SELECT COALESCE((SELECT fabric FROM port_fabrics WHERE switch = ?1 AND port = ?2), fabric) FROM switches WHERE name = ?1`
		}
		if err := s.db.QueryRowContext(ctx, q, v[0], v[1]).Scan(&f); err == nil {
			v[2] = f
			out[w] = v
		}
	}
	return out, nil
}

// FabricPorts lists every polled switch port.
func (s *Snapshot) FabricPorts(ctx context.Context) ([]FabricPort, error) {
	// A port with nothing logged in now falls back to its last login in the
	// change history, so a flapping HBA or array port still says what it is.
	rows, err := s.db.QueryContext(ctx, `
WITH `+lastLoginCTE+`, base AS (
SELECT p.switch, `+s.portFabricSQL(ctx, "p", "w")+` AS fabric, p.port, COALESCE(p.state,'') AS st, p.logins, COALESCE(p.mode,'') AS mode,
  COALESCE(l.wwpn, la.wwpn, '') AS wwpn, l.wwpn IS NULL AND la.wwpn IS NOT NULL AS lastseen
FROM switch_ports p JOIN switches w ON w.name = p.switch
LEFT JOIN fabric_logins l ON l.switch = p.switch AND l.port = p.port AND l.wwpn = (SELECT min(wwpn) FROM fabric_logins x WHERE x.switch = p.switch AND x.port = p.port)
LEFT JOIN last la ON l.wwpn IS NULL AND la.sp = p.switch || '/' || p.port)
SELECT switch, fabric, port, st, logins, wwpn,
  COALESCE((SELECT c.name || '/' || h.name FROM hbas b JOIN hosts h ON h.id = b.host_id JOIN vcenters c ON c.id = h.vc_id WHERE b.wwpn = base.wwpn LIMIT 1),''),
  EXISTS (SELECT 1 FROM zone_members z WHERE z.wwpn = base.wwpn),
  mode,
  COALESCE((SELECT pp.array FROM pmax_ports pp WHERE pp.wwpn = base.wwpn LIMIT 1),(SELECT x.cluster FROM ontap_lifs x WHERE x.wwpn = base.wwpn),''),
  COALESCE((SELECT pp.port FROM pmax_ports pp WHERE pp.wwpn = base.wwpn LIMIT 1),(SELECT x.svm || '/' || x.name FROM ontap_lifs x WHERE x.wwpn = base.wwpn),''),
  lastseen,
  base.wwpn != '' AND EXISTS (SELECT 1 FROM ucs_uplinks u WHERE u.wwpn = base.wwpn)
FROM base ORDER BY fabric, switch, port`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FabricPort
	for rows.Next() {
		var p FabricPort
		if err := rows.Scan(&p.Switch, &p.Fabric, &p.Port, &p.State, &p.Logins, &p.WWPN, &p.Host, &p.Zoned, &p.Mode, &p.Array, &p.ArrayPort, &p.LastSeen, &p.FIUplink); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, s.addMemberModes(ctx, out)
}

// FabricSymmetry counts what one fabric has and the other lacks.
type FabricSymmetry struct {
	HostsOneFabric  int            // hosts whose logged-in HBAs are all on one fabric
	HBAsNotLoggedIn int            // host HBAs logged in nowhere
	Zones           map[string]int // active zones per fabric
	// SiteZones: active zones per site's fabric ("maof/A"), when sites are set.
	SiteZones map[string]int `json:",omitempty"`
	// Groups: which fabric each site's letter is (not sent).
	Groups *FabricGroups `json:"-"`
}

// Symmetry returns the A/B balance of the fabric.
func (s *Snapshot) Symmetry(ctx context.Context) (*FabricSymmetry, error) {
	f := &FabricSymmetry{Zones: map[string]int{}}
	// A host with an HBA whose login is not known (a switch unread) is not "one fabric": the host_one_fabric check leaves it out too.
	oneQ := `SELECT count(*) FROM (SELECT b.host_id FROM hbas b JOIN wwpn_hop w ON w.wwpn = b.wwpn
%sGROUP BY b.host_id HAVING count(DISTINCT w.fabric) = 1)`
	where := []string{}
	if s.hasTable(ctx, "hba_login_unknown") {
		where = append(where, "NOT EXISTS (SELECT 1 FROM hba_login_unknown u JOIN hbas x ON x.wwpn = u.wwpn WHERE x.host_id = b.host_id)")
	}
	if s.hasTable(ctx, "hba_targets_down") { // an HBA whose every zoned array port is down is not a working lane
		where = append(where, "b.wwpn NOT IN (SELECT wwpn FROM hba_targets_down)")
	}
	if len(where) > 0 {
		oneQ = fmt.Sprintf(oneQ, "WHERE "+strings.Join(where, " AND ")+"\n")
	} else {
		oneQ = fmt.Sprintf(oneQ, "")
	}
	if err := s.db.QueryRowContext(ctx, oneQ).Scan(&f.HostsOneFabric); err != nil {
		return nil, err
	}
	q := `SELECT count(*) FROM hbas b WHERE NOT EXISTS (SELECT 1 FROM wwpn_hop w WHERE w.wwpn = b.wwpn)`
	if s.hasTable(ctx, "hba_login_unknown") { // a switch unread: their login is not known, not down
		q += ` AND b.wwpn NOT IN (SELECT wwpn FROM hba_login_unknown)`
	}
	if err := s.db.QueryRowContext(ctx, q).Scan(&f.HBAsNotLoggedIn); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT site, fabric, count(*) FROM zones GROUP BY site, fabric")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var site, k string
		var n int
		if err := rows.Scan(&site, &k, &n); err != nil {
			return nil, err
		}
		if site != "" {
			if f.SiteZones == nil {
				f.SiteZones = map[string]int{}
			}
			f.SiteZones[fabricDom(site, k)] = n
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Per fabric, not per letter: a letter spread over two sites is ONE fabric
	// when both sites hold the same zoneset (one zoneset over switches of both
	// sites, or an ISL between them) and counts its zones once; two sites
	// with a fabric A each (different switches, different zones) are two.
	g, err := s.FabricGroups(ctx)
	if err != nil {
		return nil, err
	}
	f.Groups = g
	for id, n := range g.Zones {
		f.Zones[g.Letter[id]] += n
	}
	return f, nil
}

// FabricGroups says which fabric each site's letter is. Two (site, letter)
// are one fabric when they have the same letter and either an ISL joins their
// switches or their active zonesets agree (the same zones with the same
// members, at least 90% of the smaller). The principal switch WWN would say
// the same but is not read (it would be one more command on every switch);
// a zoneset is what the principal pushes to every switch of the fabric.
type FabricGroups struct {
	ID     map[string]string   // "site/A" (or "A") -> fabric id
	Letter map[string]string   // fabric id -> A | B
	Sites  map[string][]string // fabric id -> its sites, sorted
	Zones  map[string]int      // fabric id -> distinct active zones (VSAN, name)
}

// FabricGroups computes the groups (none: no zones read).
func (s *Snapshot) FabricGroups(ctx context.Context) (*FabricGroups, error) {
	g := &FabricGroups{ID: map[string]string{}, Letter: map[string]string{}, Sites: map[string][]string{}, Zones: map[string]int{}}
	type dom struct {
		site, letter string
		keys         map[string]bool // vsan|name|members
		names        map[string]bool // vsan|name
	}
	doms := map[string]*dom{}
	rows, err := s.db.QueryContext(ctx, `SELECT z.site, z.fabric, COALESCE(z.vsan,0), z.name,
COALESCE((SELECT group_concat(m.wwpn) FROM zone_members m WHERE m.zone_id = z.id), '') FROM zones z`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var site, letter, name, mem string
		var vsan int
		if err := rows.Scan(&site, &letter, &vsan, &name, &mem); err != nil {
			return nil, err
		}
		k := fabricDom(site, letter)
		d := doms[k]
		if d == nil {
			d = &dom{site: site, letter: letter, keys: map[string]bool{}, names: map[string]bool{}}
			doms[k] = d
		}
		nm := fmt.Sprintf("%d|%s", vsan, name)
		d.names[nm] = true
		d.keys[nm+"|"+sortedList(mem)] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	parent := map[string]string{}
	var find func(string) string
	find = func(x string) string {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	union := func(a, b string) {
		ra, rb := find(a), find(b)
		if ra == rb {
			return
		}
		if rb < ra {
			ra, rb = rb, ra
		}
		parent[rb] = ra // the smaller name is the id
	}
	keys := make([]string, 0, len(doms))
	for k := range doms {
		keys = append(keys, k)
		parent[k] = k
	}
	sort.Strings(keys)
	for i, a := range keys {
		for _, b := range keys[i+1:] {
			da, db := doms[a], doms[b]
			if da.letter != db.letter || len(da.keys) == 0 || len(db.keys) == 0 {
				continue
			}
			shared := 0
			for k := range da.keys {
				if db.keys[k] {
					shared++
				}
			}
			if shared*10 >= 9*min(len(da.keys), len(db.keys)) {
				union(a, b)
			}
		}
	}
	if s.hasTable(ctx, "isl_peers") {
		_ = s.each(ctx, `SELECT a.fabric, a.site, b.fabric, b.site FROM isl_peers i JOIN switches a ON a.name = i.switch JOIN switches b ON b.name = i.peer_switch
WHERE i.peer_switch <> '' AND a.fabric = b.fabric AND a.site <> b.site`, func(rs *sql.Rows) error {
			var fa, sa, fb, sb string
			if err := rs.Scan(&fa, &sa, &fb, &sb); err != nil {
				return err
			}
			a, b := fabricDom(sa, fa), fabricDom(sb, fb)
			if _, ok := parent[a]; ok {
				if _, ok := parent[b]; ok {
					union(a, b)
				}
			}
			return nil
		})
	}
	names := map[string]map[string]bool{}
	for _, k := range keys {
		id := find(k)
		g.ID[k] = id
		g.Letter[id] = doms[k].letter
		if doms[k].site != "" {
			g.Sites[id] = append(g.Sites[id], doms[k].site)
		}
		if names[id] == nil {
			names[id] = map[string]bool{}
		}
		for n := range doms[k].names {
			names[id][n] = true
		}
	}
	for id, m := range names {
		g.Zones[id] = len(m)
	}
	return g, nil
}

// sortedList sorts a comma list, so the same members compare equal.
func sortedList(s string) string {
	if s == "" {
		return ""
	}
	p := strings.Split(s, ",")
	sort.Strings(p)
	return strings.Join(p, ",")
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
