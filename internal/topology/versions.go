package topology

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// Software versions per object, and their changes ("version" in What changed).
//
// Each build records the version every source reports for its objects
// (PowerMaxOS per array, NX-OS per switch, PowerFlex per system, UCS per
// domain, ESXi build and FC HBA driver per host when the vCenter export has
// them). The change history compares them like any other inventory, and the
// Rollouts page (internal/badchange) groups the changes into rollouts.
//
// The table is new in schema 15 without a bump: a snapshot built before it
// has no versions table, and the readers below answer "none" for it.

const versionsSchema = `
-- ref: the object's change ref (host:vc/name, switch:name, array:sid, pfsys:source, ucs:domain).
CREATE TABLE versions (ref TEXT NOT NULL, component TEXT NOT NULL, kind TEXT NOT NULL, name TEXT NOT NULL,
  place TEXT NOT NULL, version TEXT NOT NULL, PRIMARY KEY (ref, component)) WITHOUT ROWID;
`

// Version components.
const (
	CompPowerMax  = "PowerMaxOS"
	CompNXOS      = "NX-OS"
	CompPowerFlex = "PowerFlex"
	CompUCS       = "UCS Manager"
	CompESXi      = "ESXi"
	CompHBADriver = "HBA driver"
	CompHBAFW     = "HBA firmware"
	CompONTAP     = "ONTAP"
)

// ChangeVersion is the change kind of a version or firmware change.
const ChangeVersion = "version"

// RolloutRefPrefix starts the change ref that names a version change's
// rollout: "rollout:<component>|<from>|<to>".
const RolloutRefPrefix = "rollout:"

// RolloutRef is the change ref of one rollout.
func RolloutRef(component, from, to string) string {
	return RolloutRefPrefix + component + "|" + from + "|" + to
}

// ParseRolloutRef reads a RolloutRef.
func ParseRolloutRef(ref string) (component, from, to string, ok bool) {
	rest, ok := strings.CutPrefix(ref, RolloutRefPrefix)
	if !ok {
		return "", "", "", false
	}
	p := strings.SplitN(rest, "|", 3)
	if len(p) != 3 {
		return "", "", "", false
	}
	return p[0], p[1], p[2], true
}

// buildVersions writes the versions table.
func buildVersions(w *writer, exports []*kuparashit.Export, in Inputs) {
	add := func(ref, comp, kind, name, place, ver string) {
		if ver = strings.TrimSpace(ver); ver != "" {
			w.exec("INSERT OR REPLACE INTO versions(ref,component,kind,name,place,version) VALUES(?,?,?,?,?,?)", ref, comp, kind, name, place, ver)
		}
	}
	for _, e := range exports {
		for _, name := range sortedKeys(e.ESX) {
			h := e.ESX[name]
			r := "host:" + ref(e.VC, name)
			add(r, CompESXi, "host", name, e.VC+" / "+h.Cluster, h.Build)
			drv := h.HBADriver
			if drv == "" && len(h.HBAs) > 0 {
				drv = h.HBAs[0].Driver // the multipath reader's HBA details (docs/multipath.md)
			}
			add(r, CompHBADriver, "host", name, e.VC+" / "+h.Cluster, drv)
			add(r, CompHBAFW, "host", name, e.VC+" / "+h.Cluster, hostHBAFirmware(h.HBAs))
		}
	}
	for _, f := range in.Fabric {
		add("switch:"+f.Switch, CompNXOS, "switch", f.Switch, "fabric "+f.Fabric, f.Version)
	}
	for _, u := range in.PowerMax {
		for _, a := range u.Arrays {
			add("array:"+a.Array, CompPowerMax, "array", a.Array, u.Source, a.Ucode)
		}
	}
	for _, p := range in.PowerFlex {
		name := p.System
		if name == "" {
			name = p.Name
		}
		add("pfsys:"+p.Name, CompPowerFlex, "powerflex", name, p.Name, p.Version)
	}
	for _, u := range in.UCS {
		add("ucs:"+u.Domain, CompUCS, "ucs", u.Domain, u.Source, u.Version)
	}
}

// hostHBAFirmware is a host's HBA firmware for the version history: the
// first HBA's (by WWPN) that has one, with its model when known
// ("9.14.1 (QLE2772)"), so a card swapped for another model shows too.
func hostHBAFirmware(hbas []kuparashit.HBAInfo) string {
	var best *kuparashit.HBAInfo
	for i := range hbas {
		if hbas[i].Firmware == "" {
			continue
		}
		if best == nil || hbas[i].WWPN < best.WWPN {
			best = &hbas[i]
		}
	}
	if best == nil {
		return ""
	}
	return HBAFirmwareName(best.Firmware, best.Model)
}

// versions records version changes of objects present in both builds.
// An object whose version was not read in one build is not compared.
func (d *differ) versions(l *changeLog) {
	var has int
	if err := d.db.QueryRowContext(d.ctx, "SELECT count(*) FROM p.sqlite_master WHERE type='table' AND name='versions'").Scan(&has); err != nil || has == 0 {
		return
	}
	_, _, chg := d.keyed(`SELECT ref, component, version, name, kind, place FROM {s}versions`, 2)
	for _, c := range chg {
		ref, comp := c.key[0], c.key[1]
		from, to, name := c.old[0], c.new[0], c.new[1]
		if from == to {
			continue
		}
		act := "upgraded"
		if CompareVersions(to, from) < 0 {
			act = "downgraded"
		}
		who := name
		if c.new[2] == "host" && c.new[3] != "" { // host names repeat across vCenters
			who += " (" + c.new[3] + ")"
		}
		l.add(ChangeVersion, act, name, fmt.Sprintf("%s: %s %s → %s", who, comp, from, to), ref, RolloutRef(comp, from, to))
	}
}

// CompareVersions orders two version strings by their numbers
// ("9.3(9)" < "9.4(2)", "8.0.3-24022510" < "8.0.3-24280767"). Equal numbers
// compare as text.
func CompareVersions(a, b string) int {
	na, nb := versionNums(a), versionNums(b)
	for i := 0; i < len(na) && i < len(nb); i++ {
		if na[i] != nb[i] {
			if na[i] < nb[i] {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(na) < len(nb):
		return -1
	case len(na) > len(nb):
		return 1
	}
	return strings.Compare(a, b)
}

func versionNums(s string) []int64 {
	var out []int64
	cur, in := int64(0), false
	for _, r := range s {
		if r >= '0' && r <= '9' {
			cur, in = cur*10+int64(r-'0'), true
			continue
		}
		if in {
			out = append(out, cur)
		}
		cur, in = 0, false
	}
	if in {
		out = append(out, cur)
	}
	return out
}

// ObjectVersion is one object's current version of one component.
type ObjectVersion struct {
	Ref, Component, Kind, Name, Place, Version string
}

// VersionChange is one recorded version change.
type VersionChange struct {
	Ref, Component, From, To, Name string
	At, Since                      time.Time
}

func (s *Snapshot) hasTable(ctx context.Context, name string) bool {
	var n int
	_ = s.db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", name).Scan(&n)
	return n > 0
}

func (s *Snapshot) hasColumn(ctx context.Context, table, col string) bool {
	var n int
	_ = s.db.QueryRowContext(ctx, "SELECT count(*) FROM pragma_table_info(?) WHERE name=?", table, col).Scan(&n)
	return n > 0
}

// Versions lists every object's current versions (none from a snapshot
// built before the versions table).
func (s *Snapshot) Versions(ctx context.Context) ([]ObjectVersion, error) {
	if !s.hasTable(ctx, "versions") {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, "SELECT ref, component, kind, name, place, version FROM versions ORDER BY component, ref")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ObjectVersion
	for rows.Next() {
		var v ObjectVersion
		if err := rows.Scan(&v.Ref, &v.Component, &v.Kind, &v.Name, &v.Place, &v.Version); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// VersionChanges lists the version changes recorded at or after from, oldest first.
func (s *Snapshot) VersionChanges(ctx context.Context, from time.Time) ([]VersionChange, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.id, c.at, c.since, c.object, r.ref FROM changes c JOIN change_refs r ON r.change_id = c.id
WHERE c.kind = ? AND c.at >= ? ORDER BY c.at, c.id`, ChangeVersion, from.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	by := map[int64]*VersionChange{}
	var order []int64
	for rows.Next() {
		var id int64
		var at, since, obj, r string
		if err := rows.Scan(&id, &at, &since, &obj, &r); err != nil {
			return nil, err
		}
		c := by[id]
		if c == nil {
			c = &VersionChange{Name: obj}
			c.At, _ = time.Parse(time.RFC3339, at)
			c.Since, _ = time.Parse(time.RFC3339, since)
			by[id] = c
			order = append(order, id)
		}
		if comp, f, t, ok := ParseRolloutRef(r); ok {
			c.Component, c.From, c.To = comp, f, t
		} else {
			c.Ref = r
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]VersionChange, 0, len(order))
	for _, id := range order {
		if c := by[id]; c.Ref != "" && c.Component != "" {
			out = append(out, *c)
		}
	}
	return out, nil
}

// FaultEvent is one fault on one object, from the snapshot's own history:
// an HBA or port that logged out, a port that went down, a problem or a
// health check finding that appeared.
type FaultEvent struct {
	Refs []string
	Kind string // "path" (logout, port down) or "check" (problem, check finding)
	At   time.Time
}

// FaultEvents lists the faults recorded at or after from.
func (s *Snapshot) FaultEvents(ctx context.Context, from time.Time) ([]FaultEvent, error) {
	fromS := from.UTC().Format(time.RFC3339)
	rows, err := s.db.QueryContext(ctx, `SELECT c.id, c.at, c.kind, r.ref FROM changes c JOIN change_refs r ON r.change_id = c.id
WHERE c.at >= ? AND ((c.kind = 'login' AND c.action = 'logged out') OR (c.kind = 'port' AND c.action = 'down') OR (c.kind = 'problem' AND c.action = 'appeared'))
ORDER BY c.id`, fromS)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FaultEvent
	last := int64(-1)
	for rows.Next() {
		var id int64
		var at, kind, r string
		if err := rows.Scan(&id, &at, &kind, &r); err != nil {
			return nil, err
		}
		if id != last {
			t, _ := time.Parse(time.RFC3339, at)
			k := "path"
			if kind == ChangeProblem {
				k = "check"
			}
			out = append(out, FaultEvent{Kind: k, At: t})
			last = id
		}
		out[len(out)-1].Refs = append(out[len(out)-1].Refs, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	cr, err := s.db.QueryContext(ctx, "SELECT refs, first_seen FROM check_findings WHERE first_seen >= ?", fromS)
	if err != nil {
		return nil, err
	}
	defer cr.Close()
	for cr.Next() {
		var refs, at string
		if err := cr.Scan(&refs, &at); err != nil {
			return nil, err
		}
		t, _ := time.Parse(time.RFC3339, at)
		out = append(out, FaultEvent{Refs: strings.Fields(refs), Kind: "check", At: t})
	}
	return out, cr.Err()
}

// PortOwners maps "switch/port" to the change refs of what logs in there:
// the switch, the host owning the HBA, the PowerMax array of a front-end
// port, the UCS domain of a vHBA.
func (s *Snapshot) PortOwners(ctx context.Context) (map[string][]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT f.switch, f.port, 'host:' || c.name || '/' || h.name FROM fabric_logins f
  JOIN hbas b ON b.wwpn = f.wwpn JOIN hosts h ON h.id = b.host_id JOIN vcenters c ON c.id = h.vc_id
UNION SELECT f.switch, f.port, 'array:' || p.array FROM fabric_logins f JOIN pmax_ports p ON p.wwpn = f.wwpn
UNION SELECT f.switch, f.port, 'ucs:' || u.domain FROM fabric_logins f JOIN ucs_vhbas u ON u.wwpn = f.wwpn`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var sw, port, r string
		if err := rows.Scan(&sw, &port, &r); err != nil {
			return nil, err
		}
		k := sw + "/" + port
		out[k] = append(out[k], r)
	}
	for k, v := range out {
		sort.Strings(v)
		out[k] = v
	}
	return out, rows.Err()
}
