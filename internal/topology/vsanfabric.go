package topology

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ucs"
)

// Fabric per VSAN (docs/vsan-fabrics.md).
//
// Most sites give each MDS switch one fabric: every VSAN on a fabric A switch
// is fabric A. Some run both fabrics on one switch, one VSAN each (VSAN 10 =
// fabric A, VSAN 20 = fabric B). The fabric of a login, zone or port is then
// the fabric of its VSAN, not of its switch. fabricMap gives it.
//
// How a VSAN's fabric is decided, first answer wins:
//  1. config: mds.vsan_fabrics of the switch.
//  2. switch: a switch with its fabric set and at most one VSAN with logins
//     is that fabric, whatever else says (one VSAN cannot carry two fabrics).
//  3. ucs: the UCS FI side (A/B) of the vHBAs logged in on that VSAN, when at
//     least 4 in 5 agree (one miscabled vHBA does not flip a VSAN).
//  4. peer: on a switch without its fabric set, the same VSAN number on
//     other switches of the site, decided by 1-3, all agreeing.
//  5. name: the VSAN name ("VSAN_A_PROD", "FAB-B", "SAN_B").
//  6. switch: the fabric set on the switch.
//  7. pair: a switch with exactly two host VSANs, one decided: the other is
//     the other fabric.
//  8. "" (unknown), as a switch without a fabric is today.

// VSANFabric is one decided VSAN of one switch.
type VSANFabric struct {
	Switch string `json:"switch"`
	VSAN   int    `json:"vsan"`
	Fabric string `json:"fabric"`
	How    string `json:"how"` // config | switch | ucs | peer | name | pair
}

type fabricMap struct {
	vs     map[string]map[int]VSANFabric // switch -> vsan -> decided
	label  map[string]string             // switch -> "A", "B", "A+B" or ""
	lets   map[string][]string           // switch -> its letters, sorted ("" when none)
	byName map[string]*mds.Inventory
}

// of is the fabric letter of a row of switch sw in VSAN vsan.
func (m *fabricMap) of(sw string, vsan int) string {
	if m == nil {
		return ""
	}
	if f, ok := m.vs[sw][vsan]; ok {
		return f.Fabric
	}
	if l := m.lets[sw]; len(l) == 1 {
		return l[0]
	}
	if inv := m.byName[sw]; inv != nil && len(m.lets[sw]) == 0 {
		return inv.Fabric
	}
	return "" // a VSAN not decided on a switch that carries two fabrics
}

// letters of switch sw: one for a switch in one fabric, two for a switch
// that carries both, none ("") when unknown.
func (m *fabricMap) letters(sw string) []string {
	if l := m.lets[sw]; len(l) > 0 {
		return l
	}
	return []string{""}
}

// split: switch sw carries more than one fabric.
func (m *fabricMap) split(sw string) bool { return len(m.lets[sw]) > 1 }

// switchLabel is what the switches table shows: "A", "B", "A+B" or "".
func (m *fabricMap) switchLabel(sw string) string { return m.label[sw] }

// rows: every decided VSAN, sorted, for the vsan_fabrics table.
func (m *fabricMap) rows() []VSANFabric {
	var out []VSANFabric
	for _, vs := range m.vs {
		for _, f := range vs {
			out = append(out, f)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Switch != out[j].Switch {
			return out[i].Switch < out[j].Switch
		}
		return out[i].VSAN < out[j].VSAN
	})
	return out
}

// reVSANLetter finds the fabric letter in a VSAN name: a lone A or B between
// separators, optionally after FAB/FABRIC/SIDE ("VSAN_A_PROD", "FAB-B",
// "FabricA", "PROD_B").
var reVSANLetter = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:fab(?:ric)?|side)?[-_ ]?([ab])(?:$|[^a-z0-9])`)

// vsanNameLetter is the one fabric letter a VSAN name gives ("" when none or two).
func vsanNameLetter(name string) string {
	got := ""
	for _, m := range reVSANLetter.FindAllStringSubmatch(name, -1) {
		l := strings.ToUpper(m[1])
		if got != "" && got != l {
			return ""
		}
		got = l
	}
	return got
}

// hostVSANs: the VSANs of sw that carry logins, without the FI's own
// logins on a TF trunk port (every VSAN of the trunk; they are not hosts):
// those are logins whose WWPN logs in on several VSANs of one port.
func hostVSANs(inv *mds.Inventory) []int {
	perPort := map[string]map[string]int{} // port -> wwpn -> logins
	for _, l := range inv.Logins {
		if perPort[l.Port] == nil {
			perPort[l.Port] = map[string]int{}
		}
		perPort[l.Port][l.WWPN]++
	}
	seen := map[int]bool{}
	for _, l := range inv.Logins {
		if l.VSAN <= 0 || perPort[l.Port][l.WWPN] > 1 {
			continue
		}
		seen[l.VSAN] = true
	}
	out := make([]int, 0, len(seen))
	for v := range seen {
		out = append(out, v)
	}
	sort.Ints(out)
	return out
}

// resolveVSANFabrics decides the fabric of every VSAN of every switch.
// cfg: switch -> vsan -> letter (mds.vsan_fabrics); swSite: switch -> site.
func resolveVSANFabrics(fabric []*mds.Inventory, units []*ucs.Inventory, cfg map[string]map[int]string, swSite map[string]string) *fabricMap {
	m := &fabricMap{vs: map[string]map[int]VSANFabric{}, label: map[string]string{}, lets: map[string][]string{}, byName: map[string]*mds.Inventory{}}
	fiSide := map[string]string{} // wwpn -> A | B
	for _, u := range units {
		if u == nil {
			continue
		}
		for _, v := range u.VHBAs {
			if f := strings.ToUpper(v.FI); v.WWPN != "" && (f == "A" || f == "B") {
				fiSide[strings.ToLower(v.WWPN)] = f
			}
		}
	}
	// Every VSAN of each switch that has logins, zones or ports in it.
	vsans := map[string][]int{}
	hv := map[string][]int{}
	for _, inv := range fabric {
		m.byName[inv.Switch] = inv
		m.vs[inv.Switch] = map[int]VSANFabric{}
		seen := map[int]bool{}
		add := func(v int) {
			if v > 0 && v < 4079 && !seen[v] {
				seen[v] = true
				vsans[inv.Switch] = append(vsans[inv.Switch], v)
			}
		}
		hv[inv.Switch] = hostVSANs(inv)
		for _, v := range hv[inv.Switch] {
			add(v)
		}
		for _, z := range inv.Zones {
			add(z.VSAN)
		}
		for v := range cfg[inv.Switch] {
			add(v)
		}
		sort.Ints(vsans[inv.Switch])
	}
	set := func(sw string, v int, f, how string) {
		if _, ok := m.vs[sw][v]; !ok && f != "" {
			m.vs[sw][v] = VSANFabric{Switch: sw, VSAN: v, Fabric: f, How: how}
		}
	}
	// 1. config, 2. a one-VSAN switch with its fabric set.
	for _, inv := range fabric {
		for v, f := range cfg[inv.Switch] {
			set(inv.Switch, v, f, "config")
		}
		if inv.Fabric != "" && len(hv[inv.Switch]) <= 1 {
			for _, v := range vsans[inv.Switch] {
				set(inv.Switch, v, inv.Fabric, "switch")
			}
		}
	}
	// 3. UCS FI side of the logins of each VSAN.
	for _, inv := range fabric {
		votes := map[int][2]int{}
		for _, l := range inv.Logins {
			switch fiSide[strings.ToLower(l.WWPN)] {
			case "A":
				c := votes[l.VSAN]
				c[0]++
				votes[l.VSAN] = c
			case "B":
				c := votes[l.VSAN]
				c[1]++
				votes[l.VSAN] = c
			}
		}
		for v, c := range votes {
			switch {
			case c[0] > 0 && c[0] >= 4*c[1]:
				set(inv.Switch, v, "A", "ucs")
			case c[1] > 0 && c[1] >= 4*c[0]:
				set(inv.Switch, v, "B", "ucs")
			}
		}
	}
	// 4. The same VSAN number on other switches of the site.
	type sv struct {
		site string
		vsan int
	}
	peer := map[sv]map[string]bool{}
	for _, inv := range fabric {
		for v, f := range m.vs[inv.Switch] {
			k := sv{swSite[inv.Switch], v}
			if peer[k] == nil {
				peer[k] = map[string]bool{}
			}
			peer[k][f.Fabric] = true
		}
	}
	for _, inv := range fabric {
		if inv.Fabric != "" {
			// A switch with its fabric set: another VSAN on it is that
			// fabric's own (an isolated VSAN), unless UCS, its name or
			// config say otherwise.
			continue
		}
		for _, v := range vsans[inv.Switch] {
			if p := peer[sv{swSite[inv.Switch], v}]; len(p) == 1 {
				for f := range p {
					set(inv.Switch, v, f, "peer")
				}
			}
		}
	}
	// 5. VSAN name, 6. the switch's fabric.
	for _, inv := range fabric {
		if inv.Hardware != nil {
			for _, x := range inv.Hardware.VSANs {
				if slices.Contains(vsans[inv.Switch], x.ID) {
					set(inv.Switch, x.ID, vsanNameLetter(x.Name), "name")
				}
			}
		}
		for _, v := range vsans[inv.Switch] {
			set(inv.Switch, v, inv.Fabric, "switch")
		}
	}
	// 7. Two host VSANs, one decided: the other is the other fabric.
	for _, inv := range fabric {
		h := hv[inv.Switch]
		if len(h) != 2 {
			continue
		}
		a, okA := m.vs[inv.Switch][h[0]]
		b, okB := m.vs[inv.Switch][h[1]]
		switch {
		case okA && !okB:
			set(inv.Switch, h[1], other(a.Fabric), "pair")
		case okB && !okA:
			set(inv.Switch, h[0], other(b.Fabric), "pair")
		}
	}
	for _, inv := range fabric {
		seen := map[string]bool{}
		for _, f := range m.vs[inv.Switch] {
			seen[f.Fabric] = true
		}
		var l []string
		for f := range seen {
			l = append(l, f)
		}
		sort.Strings(l)
		if len(l) == 0 && inv.Fabric != "" {
			l = []string{inv.Fabric} // no VSAN seen yet (no logins, no zones)
		}
		m.lets[inv.Switch] = l
		m.label[inv.Switch] = strings.Join(l, "+")
	}
	return m
}

func other(f string) string {
	switch f {
	case "A":
		return "B"
	case "B":
		return "A"
	}
	return ""
}

// writeVSANFabrics fills switch_fabrics, vsan_fabrics and port_fabrics, and
// flags each switch that carries two fabrics (an info finding: losing the
// switch takes both fabrics of every host on it).
func writeVSANFabrics(w *writer, fabric []*mds.Inventory, fm *fabricMap, swSite map[string]string) {
	for _, inv := range fabric {
		for _, f := range fm.letters(inv.Switch) {
			w.exec("INSERT OR IGNORE INTO switch_fabrics(switch,site,fabric) VALUES(?,?,?)", inv.Switch, swSite[inv.Switch], f)
		}
	}
	for _, r := range fm.rows() {
		w.exec("INSERT OR IGNORE INTO vsan_fabrics(switch,vsan,fabric,how) VALUES(?,?,?,?)", r.Switch, r.VSAN, r.Fabric, r.How)
	}
	for _, inv := range fabric {
		if !fm.split(inv.Switch) {
			continue
		}
		var parts []string
		for _, r := range fm.rows() {
			if r.Switch == inv.Switch {
				parts = append(parts, fmt.Sprintf("VSAN %d = fabric %s (%s)", r.VSAN, r.Fabric, howText[r.How]))
			}
		}
		w.issue("switch_two_fabrics", "", inv.Switch, "carries fabrics "+strings.Join(fm.letters(inv.Switch), " and ")+" as VSANs: "+strings.Join(parts, "; "))
		// A port's fabric: its logins' VSAN, else the port VSAN, else the
		// one fabric of the VSANs up on its trunk.
		loginFab := map[string]map[string]bool{}
		for _, l := range inv.Logins {
			if f := fm.of(inv.Switch, l.VSAN); f != "" {
				if loginFab[l.Port] == nil {
					loginFab[l.Port] = map[string]bool{}
				}
				loginFab[l.Port][f] = true
			}
		}
		for _, p := range inv.Ports {
			fs := loginFab[p.Name]
			if len(fs) == 0 {
				fs = map[string]bool{}
				if f := fm.of(inv.Switch, p.VSAN); f != "" && p.VSAN > 1 {
					fs[f] = true
				}
				for _, v := range p.TrunkUp {
					if f := fm.of(inv.Switch, v); f != "" {
						fs[f] = true
					}
				}
			}
			if len(fs) == 1 {
				for f := range fs {
					w.exec("INSERT OR IGNORE INTO port_fabrics(switch,port,fabric) VALUES(?,?,?)", inv.Switch, p.Name, f)
				}
			}
		}
		// Port-channel members follow their channel.
		for _, pc := range inv.PortChannels {
			for _, m := range pc.Members {
				w.exec(`INSERT OR IGNORE INTO port_fabrics(switch,port,fabric) SELECT switch, ?, fabric FROM port_fabrics WHERE switch = ? AND port = ?`, m.Port, inv.Switch, pc.Name)
			}
		}
	}
}

var howText = map[string]string{"config": "set in config", "switch": "the switch's fabric", "ucs": "UCS FI side of its logins",
	"peer": "same VSAN on other switches", "name": "VSAN name", "pair": "the other VSAN of the pair"}

// switchFabricsSQL is a table of (switch, site, fabric), one row per fabric
// of each switch; from an older snapshot, the switches' own fabric.
func (s *Snapshot) switchFabricsSQL(ctx context.Context) string {
	if s.hasTable(ctx, "switch_fabrics") {
		return "switch_fabrics"
	}
	return "(SELECT name AS switch, site, fabric FROM switches)"
}

// portFabricSQL is the fabric of port alias p (switch_ports) on switch
// alias sw (switches): its own on a switch that carries two fabrics.
func (s *Snapshot) portFabricSQL(ctx context.Context, p, sw string) string {
	if s.hasTable(ctx, "port_fabrics") {
		return fmt.Sprintf("COALESCE((SELECT pf.fabric FROM port_fabrics pf WHERE pf.switch = %s.switch AND pf.port = %s.port), %s.fabric)", p, p, sw)
	}
	return sw + ".fabric"
}

// VSANFabricOf gives a function that corrects the fabric label a metric
// carries (the switch's configured fabric) to the fabric of its VSAN: on a
// switch that carries both fabrics the label is "" or one letter for both.
func (s *Snapshot) VSANFabricOf(ctx context.Context) func(sw string, vsan int, label string) string {
	m := map[string]string{}
	if s.hasTable(ctx, "vsan_fabrics") {
		_ = s.each(ctx, "SELECT switch, vsan, fabric FROM vsan_fabrics", func(rs *sql.Rows) error {
			var sw, f string
			var v int
			if err := rs.Scan(&sw, &v, &f); err != nil {
				return err
			}
			m[fmt.Sprintf("%s|%d", sw, v)] = f
			return nil
		})
	}
	return func(sw string, vsan int, label string) string {
		if f, ok := m[fmt.Sprintf("%s|%d", sw, vsan)]; ok {
			return f
		}
		return label
	}
}
