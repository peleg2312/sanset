package topology

import (
	"context"
	"database/sql"
	"sort"
	"strconv"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

// Zones browser and end devices (docs/fabric-pages.md): NDFC SAN's Zoning
// and End devices screens, read-only, from the zones, logins and aliases the
// topology already holds. ZoneIndex reads everything once per snapshot; the
// API filters, sorts and pages it in memory (a few thousand zones and logins
// at full scale).

// Zone flags: what breaks Cisco's zoning best practice.
const (
	ZoneNoTarget       = "no_target"       // no member is an array port (only initiators)
	ZoneNoInitiator    = "no_initiator"    // no member is a known host HBA or initiator
	ZoneSingleMember   = "single_member"   // one member only
	ZoneMemberOffline  = "member_offline"  // a member logs in nowhere
	ZoneMultiInitiator = "multi_initiator" // more than one initiator (not single-initiator)
	ZoneUnresolved     = "unresolved"      // a member given by alias, fcid or interface that matches no login
	ZoneNoRole         = "no_role"         // smart zoning on: a member has no role and acts as both
	ZoneWrongRole      = "wrong_role"      // smart zoning: host HBA tagged target or array port tagged init
	ZoneRolesIgnored   = "roles_ignored"   // roles given but smart zoning is off on the VSAN
)

// ZoneFlags lists every flag, in the order the UI shows them.
var ZoneFlags = []string{ZoneMemberOffline, ZoneNoTarget, ZoneNoInitiator, ZoneSingleMember, ZoneMultiInitiator, ZoneUnresolved,
	ZoneNoRole, ZoneWrongRole, ZoneRolesIgnored}

// Device kinds of an end device or zone member.
const (
	DevHost    = "host"
	DevStorage = "storage"
	DevFI      = "fi"
	DevUnknown = "unknown"
)

// Who says what a WWPN is.
type Who struct {
	Kind      string // host | storage | fi | unknown
	Initiator bool   // a host HBA, UCS vHBA or PowerMax initiator group member
	VC, Host  string `json:",omitempty"` // ESXi host
	HBA       string `json:",omitempty"` // HBA model, or the UCS vHBA name
	Server    string `json:",omitempty"` // UCS service profile or server
	Platform  string `json:",omitempty"` // powermax | ontap
	Array     string `json:",omitempty"` // PowerMax serial or NetApp cluster
	ArrayPort string `json:",omitempty"` // "FA-1D:4" or "svm/lif"
	FI        string `json:",omitempty"` // UCS domain/side
	FIPort    string `json:",omitempty"` // the FI uplink port, when the WWPN is an FI uplink
	Text      string // one line: "esx01 (vc1)", "PowerMax 0001 FA-1D:4", "FI ucs1/A uplink fc1/1"
}

// DevLogin is one FLOGI/FDISC login.
type DevLogin struct {
	Switch, Fabric, Site, Port string
	VSAN                       int
	FCID, Speed                string
}

// ZoneRow is one active zone.
type ZoneRow struct {
	ID                                                 int64 `json:"-"`
	Fabric, Site                                       string
	VSAN                                               int
	Zoneset, Name                                      string
	Members, Initiators, Targets, LoggedIn, Unresolved int
	Flags                                              []string
	// Smart: smart zoning on the zone's VSAN, "on", "off" or "" (not read).
	Smart string
	// FCAliases: the fcalias names its members were given by.
	FCAliases []string
	// WithRole, NoRole, WrongRole: members with a smart-zoning role, with
	// none (roles known), and with one that does not match the device.
	WithRole, NoRole, WrongRole int
	rolesRead, vsanRoles        bool
}

// Dom is the zone's fabric as "site/A" (or "A" without sites).
func (z ZoneRow) Dom() string { return fabricDom(z.Site, z.Fabric) }

// EndDevice is one login (NDFC "End devices").
type EndDevice struct {
	WWPN  string
	Alias string
	// FCAlias: the fcalias names holding this WWPN on its fabric (comma separated).
	FCAlias string
	DevLogin
	Who
	Zones int
}

// Zoneset is one active zoneset of a fabric and VSAN.
type Zoneset struct {
	Fabric, Site string
	VSAN         int
	Name         string
	Zones        int
	Read         string // newest inventory time of the switches that read the fabric's zones
}

// ZoneIndex is every zone and login with what each WWPN is.
type ZoneIndex struct {
	Zones    []ZoneRow
	Devices  []EndDevice
	Zonesets []Zoneset
	// RefsKnown: the snapshot records how members were given and the
	// device-alias database (built by a release that stores them).
	RefsKnown bool
	who       map[string]Who
	logins    map[string][]DevLogin
	zonesOf   map[string]int
	aliases   map[string]string // dom/wwpn -> alias
	byKey     map[string]int    // dom/vsan/name -> index in Zones
	members   map[int64][]string
	roles     map[int64]map[string]string // zone -> wwpn -> role ("" none)
	fcaOf     map[string][]string         // dom/wwpn -> fcalias names
	zoneFCA   map[int64]map[string]string // zone -> wwpn -> fcalias
	zoneNames map[int64][]string          // zone -> fcalias names (resolved or not)
}

// FCAliasOf is the fcalias names holding a WWPN on a fabric ("site/A" or "A").
func (x *ZoneIndex) FCAliasOf(dom, w string) []string { return x.fcaOf[dom+"/"+w] }

// MembersOf lists the WWPNs of a zone (by its ZoneRow).
func (x *ZoneIndex) MembersOf(z ZoneRow) []string { return x.members[z.ID] }

// WhoIs says what a WWPN is.
func (x *ZoneIndex) WhoIs(w string) Who {
	if v, ok := x.who[w]; ok {
		return v
	}
	return Who{Kind: DevUnknown, Text: "unknown device"}
}

// AliasOf is the device-alias of a WWPN on a fabric ("site/A" or "A").
func (x *ZoneIndex) AliasOf(dom, w string) string { return x.aliases[dom+"/"+w] }

// LoginsOf lists where a WWPN is logged in.
func (x *ZoneIndex) LoginsOf(w string) []DevLogin { return x.logins[w] }

// ZoneIndex reads zones, logins, aliases and what each WWPN is.
func (s *Snapshot) ZoneIndex(ctx context.Context) (*ZoneIndex, error) {
	x := &ZoneIndex{who: map[string]Who{}, logins: map[string][]DevLogin{}, zonesOf: map[string]int{}, aliases: map[string]string{}, byKey: map[string]int{}, members: map[int64][]string{},
		roles: map[int64]map[string]string{}, fcaOf: map[string][]string{}, zoneFCA: map[int64]map[string]string{}, zoneNames: map[int64][]string{}}
	x.RefsKnown = s.hasTable(ctx, "zone_refs") && s.hasTable(ctx, "device_aliases")
	set := func(w string, f func(*Who)) {
		v := x.who[w]
		f(&v)
		x.who[w] = v
	}
	// What each WWPN is. Later reads win for the kind: storage over host
	// over FI over unknown, so read the weakest first.
	if err := s.each(ctx, `SELECT u.wwpn, u.domain, u.fi, u.port FROM ucs_uplinks u WHERE u.wwpn IS NOT NULL AND u.wwpn != ''`, func(r *sql.Rows) error {
		var w, d, f, p string
		if err := r.Scan(&w, &d, &f, &p); err != nil {
			return err
		}
		set(w, func(v *Who) { v.Kind, v.FI, v.FIPort = DevFI, d+"/"+f, p })
		return nil
	}); err != nil {
		return nil, err
	}
	if err := s.each(ctx, `SELECT wwpn FROM initiators`, func(r *sql.Rows) error {
		var w string
		if err := r.Scan(&w); err != nil {
			return err
		}
		set(w, func(v *Who) { v.Kind, v.Initiator = DevHost, true })
		return nil
	}); err != nil {
		return nil, err
	}
	if err := s.each(ctx, `SELECT wwpn, domain, fi, COALESCE(vhba,''), COALESCE(profile,''), COALESCE(server,'') FROM ucs_vhbas`, func(r *sql.Rows) error {
		var w, d, f, vh, prof, srv string
		if err := r.Scan(&w, &d, &f, &vh, &prof, &srv); err != nil {
			return err
		}
		set(w, func(v *Who) {
			v.Kind, v.Initiator, v.FI, v.HBA = DevHost, true, d+"/"+f, vh
			v.Server = prof
			if v.Server == "" {
				v.Server = srv
			}
		})
		return nil
	}); err != nil {
		return nil, err
	}
	// ESXi HBAs: the first host by name when a WWPN is listed twice (hba_two_hosts).
	if err := s.each(ctx, `SELECT b.wwpn, c.name, h.name, COALESCE((SELECT i.model FROM hba_info i WHERE i.wwpn = b.wwpn AND i.host_id = b.host_id),'')
FROM hbas b JOIN hosts h ON h.id = b.host_id JOIN vcenters c ON c.id = h.vc_id ORDER BY b.wwpn, c.name DESC, h.name DESC`, func(r *sql.Rows) error {
		var w, vc, h, model string
		if err := r.Scan(&w, &vc, &h, &model); err != nil {
			return err
		}
		set(w, func(v *Who) {
			v.Kind, v.Initiator, v.VC, v.Host = DevHost, true, vc, h
			if model != "" {
				v.HBA = model
			}
		})
		return nil
	}); err != nil {
		return nil, err
	}
	if err := s.each(ctx, `SELECT wwpn, cluster, svm || '/' || name FROM ontap_lifs ORDER BY wwpn, cluster DESC`, func(r *sql.Rows) error {
		var w, c, l string
		if err := r.Scan(&w, &c, &l); err != nil {
			return err
		}
		set(w, func(v *Who) { *v = Who{Kind: DevStorage, Platform: "ontap", Array: c, ArrayPort: l} })
		return nil
	}); err != nil {
		return nil, err
	}
	if err := s.each(ctx, `SELECT wwpn, array, port FROM pmax_ports ORDER BY wwpn, array DESC`, func(r *sql.Rows) error {
		var w, a, p string
		if err := r.Scan(&w, &a, &p); err != nil {
			return err
		}
		set(w, func(v *Who) { *v = Who{Kind: DevStorage, Platform: "powermax", Array: a, ArrayPort: p} })
		return nil
	}); err != nil {
		return nil, err
	}
	for w, v := range x.who {
		v.Text = whoText(v)
		x.who[w] = v
	}

	if x.RefsKnown {
		if err := s.each(ctx, `SELECT site, fabric, name, wwpn FROM device_aliases ORDER BY site, fabric, name DESC`, func(r *sql.Rows) error {
			var site, f, n, w string
			if err := r.Scan(&site, &f, &n, &w); err != nil {
				return err
			}
			x.aliases[fabricDom(site, f)+"/"+w] = n // two aliases for one WWPN: the first by name
			return nil
		}); err != nil {
			return nil, err
		}
	}
	if err := s.each(ctx, `SELECT m.wwpn, count(DISTINCT z.fabric || '/' || COALESCE(z.vsan,0) || '/' || z.name) FROM zone_members m JOIN zones z ON z.id = m.zone_id GROUP BY m.wwpn`, func(r *sql.Rows) error {
		var w string
		var n int
		if err := r.Scan(&w, &n); err != nil {
			return err
		}
		x.zonesOf[w] = n
		return nil
	}); err != nil {
		return nil, err
	}

	smart := map[string]string{} // dom/vsan -> on | off
	if err := x.readSmart(ctx, s, smart); err != nil {
		return nil, err
	}

	// Logins, with the switch port's speed.
	if err := s.each(ctx, `SELECT l.wwpn, l.switch, l.fabric, w.site, l.port, COALESCE(l.vsan,0), COALESCE(l.fcid,''), COALESCE(p.speed,'')
FROM fabric_logins l JOIN switches w ON w.name = l.switch
LEFT JOIN switch_ports p ON p.switch = l.switch AND p.port = l.port
ORDER BY w.fabric, l.switch, l.port, l.wwpn`, func(r *sql.Rows) error {
		var w string
		var l DevLogin
		if err := r.Scan(&w, &l.Switch, &l.Fabric, &l.Site, &l.Port, &l.VSAN, &l.FCID, &l.Speed); err != nil {
			return err
		}
		x.logins[w] = append(x.logins[w], l)
		x.Devices = append(x.Devices, EndDevice{WWPN: w, Alias: x.aliases[fabricDom(l.Site, l.Fabric)+"/"+w], FCAlias: strings.Join(x.fcaOf[fabricDom(l.Site, l.Fabric)+"/"+w], ", "),
			DevLogin: l, Who: x.WhoIs(w), Zones: x.zonesOf[w]})
		return nil
	}); err != nil {
		return nil, err
	}
	sort.SliceStable(x.Devices, func(i, j int) bool {
		a, b := x.Devices[i], x.Devices[j]
		if a.Site != b.Site || a.Fabric != b.Fabric || a.Switch != b.Switch {
			return a.Site+"/"+a.Fabric+"/"+a.Switch < b.Site+"/"+b.Fabric+"/"+b.Switch
		}
		return portLess(a.Port, b.Port)
	})

	// Zones with their counts.
	unres := map[int64]int{}
	if x.RefsKnown {
		if err := s.each(ctx, `SELECT zone_id, count(*) FROM zone_refs WHERE wwpn = '' GROUP BY zone_id`, func(r *sql.Rows) error {
			var id int64
			var n int
			if err := r.Scan(&id, &n); err != nil {
				return err
			}
			unres[id] = n
			return nil
		}); err != nil {
			return nil, err
		}
	}
	if err := s.each(ctx, `SELECT z.id, z.fabric, z.site, COALESCE(z.vsan,0), COALESCE(z.zoneset,''), z.name, m.wwpn
FROM zones z LEFT JOIN zone_members m ON m.zone_id = z.id ORDER BY z.id`, func(r *sql.Rows) error {
		var z ZoneRow
		var w sql.NullString
		if err := r.Scan(&z.ID, &z.Fabric, &z.Site, &z.VSAN, &z.Zoneset, &z.Name, &w); err != nil {
			return err
		}
		n := len(x.Zones)
		if n == 0 || x.Zones[n-1].ID != z.ID {
			z.Unresolved = unres[z.ID]
			x.Zones = append(x.Zones, z)
			n++
		}
		if !w.Valid {
			return nil
		}
		cur := &x.Zones[n-1]
		x.members[z.ID] = append(x.members[z.ID], w.String)
		cur.Members++
		if x.WhoIs(w.String).Initiator {
			cur.Initiators++
		} else {
			cur.Targets++
		}
		if len(x.logins[w.String]) > 0 {
			cur.LoggedIn++
		}
		if rs, ok := x.roles[z.ID]; ok {
			cur.rolesRead = true
			switch r, who := rs[w.String], x.WhoIs(w.String); {
			case r == "":
				cur.NoRole++
			case r == mds.RoleTarget && who.Initiator && who.Kind != DevStorage, r == mds.RoleInit && who.Kind == DevStorage:
				cur.WithRole++
				cur.WrongRole++
			default:
				cur.WithRole++
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	sets := map[string]*Zoneset{}
	vsanRoles := map[string]bool{}
	for i := range x.Zones {
		z := &x.Zones[i]
		k := z.Dom() + "/" + strconv.Itoa(z.VSAN)
		z.Smart = smart[k]
		vsanRoles[k] = vsanRoles[k] || z.WithRole > 0
		seen := map[string]bool{}
		for _, a := range x.zoneNames[z.ID] {
			if !seen[a] {
				seen[a] = true
				z.FCAliases = append(z.FCAliases, a)
			}
		}
		sort.Strings(z.FCAliases)
	}
	for i := range x.Zones {
		z := &x.Zones[i]
		z.vsanRoles = vsanRoles[z.Dom()+"/"+strconv.Itoa(z.VSAN)]
		z.Flags = zoneFlags(*z)
		x.byKey[zoneKey(z.Dom(), z.VSAN, z.Name)] = i
		k := zoneKey(z.Dom(), z.VSAN, z.Zoneset)
		if sets[k] == nil {
			sets[k] = &Zoneset{Fabric: z.Fabric, Site: z.Site, VSAN: z.VSAN, Name: z.Zoneset}
		}
		sets[k].Zones++
	}
	read := map[string]string{} // dom -> newest collected of a switch that read zones
	if err := s.each(ctx, `SELECT f.site, f.fabric, max(w.collected) FROM `+s.switchFabricsSQL(ctx)+` f JOIN switches w ON w.name = f.switch WHERE w.zones_read = 1 GROUP BY f.site, f.fabric`, func(r *sql.Rows) error {
		var site, f, c string
		if err := r.Scan(&site, &f, &c); err != nil {
			return err
		}
		read[fabricDom(site, f)] = c
		return nil
	}); err != nil {
		return nil, err
	}
	for _, v := range sets {
		v.Read = read[fabricDom(v.Site, v.Fabric)]
		x.Zonesets = append(x.Zonesets, *v)
	}
	sort.Slice(x.Zonesets, func(i, j int) bool {
		a, b := x.Zonesets[i], x.Zonesets[j]
		if fabricDom(a.Site, a.Fabric) != fabricDom(b.Site, b.Fabric) {
			return fabricDom(a.Site, a.Fabric) < fabricDom(b.Site, b.Fabric)
		}
		return a.VSAN < b.VSAN
	})
	return x, nil
}

func zoneKey(dom string, vsan int, name string) string {
	return dom + "\x00" + strconv.Itoa(vsan) + "\x00" + name
}

// zoneFlags says which best-practice rules a zone breaks.
func zoneFlags(z ZoneRow) []string {
	f := []string{}
	if z.LoggedIn < z.Members {
		f = append(f, ZoneMemberOffline)
	}
	if z.Targets == 0 {
		f = append(f, ZoneNoTarget)
	}
	if z.Initiators == 0 {
		f = append(f, ZoneNoInitiator)
	}
	if z.Members+z.Unresolved == 1 {
		f = append(f, ZoneSingleMember)
	}
	if z.Initiators > 1 && z.Smart != "on" { // smart zoning keeps hosts apart: not a problem
		f = append(f, ZoneMultiInitiator)
	}
	if z.Unresolved > 0 {
		f = append(f, ZoneUnresolved)
	}
	if z.Smart == "on" && z.rolesRead && z.vsanRoles && z.NoRole > 0 {
		f = append(f, ZoneNoRole)
	}
	if z.WrongRole > 0 {
		f = append(f, ZoneWrongRole)
	}
	if z.Smart == "off" && z.WithRole > 0 {
		f = append(f, ZoneRolesIgnored)
	}
	return f
}

func whoText(v Who) string {
	switch {
	case v.Kind == DevStorage && v.Platform == "ontap":
		return "NetApp " + v.Array + " " + v.ArrayPort
	case v.Kind == DevStorage:
		return "PowerMax " + v.Array + " " + v.ArrayPort
	case v.Host != "":
		return v.Host + " (" + v.VC + ")"
	case v.Kind == DevHost && v.Server != "":
		return "UCS " + v.Server + " " + v.HBA
	case v.Kind == DevHost:
		return "host initiator, not an ESXi host SANset reads"
	case v.Kind == DevFI:
		return "UCS FI " + v.FI + " uplink " + v.FIPort
	}
	return "unknown device"
}

// FindZone returns a zone by fabric ("A", or "site/A"), VSAN and name.
func (x *ZoneIndex) FindZone(fabric string, vsan int, name string) (ZoneRow, bool) {
	if i, ok := x.byKey[zoneKey(fabric, vsan, name)]; ok {
		return x.Zones[i], true
	}
	return ZoneRow{}, false
}

// ZoneMember is one member of a zone: how it was given and what it is.
type ZoneMember struct {
	// Role: the smart-zoning role (init, target, both); "" none given or not known.
	Role string
	// FCAlias: the fcalias this member was given by.
	FCAlias string
	Given   string // pwwn | fwwn | fcid | interface | device-alias
	GivenAs string // the value as zoned (the WWPN, alias, FCID or "fc1/5 swwn ...")
	Alias   string // the WWPN's device-alias on the zone's fabric
	WWPN    string // "" when the member resolves to no WWPN
	Who
	Logins []DevLogin
	Zones  int // active zones the WWPN is in
}

// SharedZone is another zone holding some of the same members.
type SharedZone struct {
	Fabric, Site    string
	VSAN            int
	Name            string
	Shared, Members int
}

// ZoneDetail is one zone with its members and the zones that share them.
type ZoneDetail struct {
	ZoneRow
	List        []ZoneMember
	Shared      []SharedZone
	SharedTotal int
	RefsKnown   bool
}

// ZoneDetail reads one zone's members.
func (s *Snapshot) ZoneDetail(ctx context.Context, x *ZoneIndex, z ZoneRow) (*ZoneDetail, error) {
	d := &ZoneDetail{ZoneRow: z, List: []ZoneMember{}, Shared: []SharedZone{}, RefsKnown: x.RefsKnown}
	given := map[string]ZoneMember{}
	var unres []ZoneMember
	if x.RefsKnown {
		if err := s.each(ctx, `SELECT kind, given, wwpn FROM zone_refs WHERE zone_id = ? ORDER BY kind, given, wwpn`, func(r *sql.Rows) error {
			var m ZoneMember
			if err := r.Scan(&m.Given, &m.GivenAs, &m.WWPN); err != nil {
				return err
			}
			if m.WWPN == "" {
				unres = append(unres, m)
			} else if _, ok := given[m.WWPN]; !ok {
				given[m.WWPN] = m
			}
			return nil
		}, z.ID); err != nil {
			return nil, err
		}
	}
	dom := z.Dom()
	if err := s.each(ctx, `SELECT wwpn FROM zone_members WHERE zone_id = ? ORDER BY wwpn`, func(r *sql.Rows) error {
		var w string
		if err := r.Scan(&w); err != nil {
			return err
		}
		m, ok := given[w]
		if !ok {
			m = ZoneMember{Given: "pwwn", GivenAs: w, WWPN: w}
		}
		m.Alias = x.AliasOf(dom, w)
		m.Role = x.roles[z.ID][w]
		m.FCAlias = x.zoneFCA[z.ID][w]
		m.Who = x.WhoIs(w)
		m.Logins = x.LoginsOf(w)
		m.Zones = x.zonesOf[w]
		d.List = append(d.List, m)
		return nil
	}, z.ID); err != nil {
		return nil, err
	}
	for _, m := range unres {
		m.Who = Who{Kind: DevUnknown, Text: "matches no login and no device-alias"}
		if m.Given == "vsan" {
			m.Who.Text = "logged in on another VSAN: not zoned by this zone"
		}
		d.List = append(d.List, m)
	}
	// Initiators first, then array ports, then the rest; offline before online inside each.
	rank := func(m ZoneMember) int {
		switch {
		case m.WWPN == "":
			return 3
		case m.Initiator:
			return 0
		case m.Kind == DevStorage:
			return 1
		}
		return 2
	}
	sort.SliceStable(d.List, func(i, j int) bool {
		a, b := d.List[i], d.List[j]
		if rank(a) != rank(b) {
			return rank(a) < rank(b)
		}
		return a.Text < b.Text
	})
	// Other zones of the same fabric with some of the same members, most shared first.
	err := s.each(ctx, `SELECT z.fabric, z.site, COALESCE(z.vsan,0), z.name, count(*), (SELECT count(*) FROM zone_members x WHERE x.zone_id = z.id)
FROM zone_members m JOIN zone_members m2 ON m2.wwpn = m.wwpn AND m2.zone_id != m.zone_id JOIN zones z ON z.id = m2.zone_id
WHERE m.zone_id = ? AND z.site = ? AND z.fabric = ? GROUP BY z.id ORDER BY count(*) DESC, z.name`, func(r *sql.Rows) error {
		d.SharedTotal++
		if len(d.Shared) >= 10 {
			return nil
		}
		var sz SharedZone
		if err := r.Scan(&sz.Fabric, &sz.Site, &sz.VSAN, &sz.Name, &sz.Shared, &sz.Members); err != nil {
			return err
		}
		d.Shared = append(d.Shared, sz)
		return nil
	}, z.ID, z.Site, z.Fabric)
	return d, err
}

// refGiven says how a zone member that is no pWWN was given.
func refGiven(r mds.MemberRef) (kind, given string) {
	switch {
	case r.Port != "":
		g := r.Port
		if r.SWWN != "" {
			g += " swwn " + r.SWWN
		}
		if r.SWWN == "" && r.Domain > 0 {
			g += " domain-id " + strconv.Itoa(r.Domain)
		}
		return "interface", g
	case r.Alias != "":
		return "device-alias", r.Alias
	}
	return "fcid", r.FCID
}
