package demo

import (
	"fmt"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// zoneMaskCases plants the "zoned vs masked" health checks (topology
// zonemask.go, docs/checks.md), on hosts no other case uses:
//
//   - masked_not_zoned: a second masking view gives a host one of its storage
//     groups through a new port group whose ports no zone of the host reaches
//     (the zone request was never done).
//   - masked_one_fabric: a new masking view's port group has only the ports
//     the host's fabric A HBA is zoned to: fabric B is masked but not zoned.
//   - zoned_not_masked: a zone left over from a migration joins a host's
//     fabric A HBA to two ports of a PowerMax array that masks it nothing.
//
// ZoneMask names the planted host and array per check ("vc/host array").
// Run after pmaxMasking.
func (e *Estate) zoneMaskCases() {
	e.ZoneMask = map[string]string{}
	fabOf := map[string]string{} // wwpn -> fabric it logs in on
	swAt := map[string]string{}  // wwpn -> switch it logs in on
	for _, f := range e.Inputs.Fabric {
		for _, l := range f.Logins {
			fabOf[l.WWPN], swAt[l.WWPN] = f.Fabric, f.Switch
		}
	}
	zonedWith := map[string]map[string]bool{}
	for _, f := range e.Inputs.Fabric {
		for _, z := range f.Zones {
			for _, a := range z.Members {
				if zonedWith[a] == nil {
					zonedWith[a] = map[string]bool{}
				}
				for _, b := range z.Members {
					zonedWith[a][b] = true
				}
			}
		}
	}
	type host struct {
		key  string // vc/host
		name string
		a, b string // HBA on fabric A, on fabric B
	}
	var hosts []host
	for _, ex := range e.Exports {
		for _, name := range sortedKeys(ex.ESX) {
			if name == faultHost || name == unzonedHost {
				continue
			}
			h := host{key: ex.VC + "/" + name, name: name}
			for _, w := range ex.ESX[name].PWWNs {
				switch fabOf[w] {
				case "A":
					h.a = w
				case "B":
					h.b = w
				}
			}
			if len(ex.ESX[name].PWWNs) == 2 && h.a != "" && h.b != "" && len(zonedWith[h.a]) > 1 && len(zonedWith[h.b]) > 1 {
				hosts = append(hosts, h)
			}
		}
	}
	// Spread the picks over the estate (later hosts: fewer other cases).
	sort.SliceStable(hosts, func(i, j int) bool { return h32(hosts[i].key+"zm") < h32(hosts[j].key+"zm") })
	used := map[string]bool{}
	type arr struct {
		a      *unisphere.ArrayInventory
		portID map[string]string // wwpn -> port id
	}
	var arrays []arr
	for _, inv := range e.Inputs.PowerMax {
		for i := range inv.Arrays {
			a := &inv.Arrays[i]
			if a.Masking == nil {
				continue
			}
			ids := map[string]string{}
			for _, p := range a.Ports {
				ids[p.WWPN] = p.ID
			}
			arrays = append(arrays, arr{a, ids})
		}
	}
	// viewOf: a host's view on an array (its cluster's), "" when none holds it.
	viewOf := func(x arr, h host) *unisphere.MaskingView {
		igs := map[string]bool{}
		for _, ig := range x.a.Masking.Initiators {
			for _, w := range ig.WWPNs {
				if w == h.a {
					igs[ig.ID] = true
				}
			}
		}
		for i, v := range x.a.Masking.Views {
			if igs[v.IG] {
				return &x.a.Masking.Views[i]
			}
		}
		return nil
	}
	short := func(s string) string { return strings.ReplaceAll(strings.ToUpper(s), "-", "_") }
	addView := func(x arr, h host, sg, tag string, ports []string) {
		m := x.a.Masking
		id := "IG_" + short(h.name) + "_" + tag
		pg := "PG_" + short(h.name) + "_" + tag
		m.Initiators = append(m.Initiators, unisphere.InitiatorGroup{ID: id, WWPNs: []string{h.a, h.b}})
		m.PortGroups = append(m.PortGroups, unisphere.PortGroup{ID: pg, Ports: ports})
		m.Views = append(m.Views, unisphere.MaskingView{ID: sg + "_" + short(h.name) + "_" + tag + "_MV", SG: sg, PG: pg, IG: id})
	}
	// masked_not_zoned and masked_one_fabric.
	for _, check := range []string{"masked_not_zoned", "masked_one_fabric"} {
		done := false
		for _, h := range hosts {
			if used[h.key] || done {
				continue
			}
			for _, x := range arrays {
				v := viewOf(x, h)
				if v == nil {
					continue
				}
				var ports []string
				for _, p := range x.a.Ports {
					inA, inB := zonedWith[h.a][p.WWPN], zonedWith[h.b][p.WWPN]
					if check == "masked_not_zoned" && !inA && !inB && fabOf[p.WWPN] != "" {
						ports = append(ports, p.ID)
					}
					if check == "masked_one_fabric" && inA {
						ports = append(ports, p.ID)
					}
				}
				if len(ports) == 0 {
					continue
				}
				sort.Strings(ports)
				if len(ports) > 4 {
					ports = ports[:4]
				}
				tag := map[string]string{"masked_not_zoned": "NEW", "masked_one_fabric": "A"}[check]
				addView(x, h, v.SG, tag, ports)
				used[h.key], done = true, true
				e.ZoneMask[check] = h.key + " " + x.a.Array
				break
			}
		}
	}
	// zoned_not_masked: a leftover zone on fabric A to an array that masks the host nothing.
	for _, h := range hosts {
		if used[h.key] || e.ZoneMask["zoned_not_masked"] != "" {
			continue
		}
		sw := e.swOf[h.a]
		inv := e.fab[sw]
		if inv == nil {
			continue
		}
		for _, x := range arrays {
			if viewOf(x, h) != nil {
				continue
			}
			var tg []string
			for _, p := range x.a.Ports {
				if fabOf[p.WWPN] == "A" && swAt[p.WWPN] == sw && !zonedWith[h.a][p.WWPN] { // on the host's switch: no ISLs
					tg = append(tg, p.WWPN)
				}
			}
			if len(tg) == 0 {
				continue
			}
			sort.Strings(tg)
			if len(tg) > 2 {
				tg = tg[:2]
			}
			inv.Zones = append(inv.Zones, mds.Zone{VSAN: 10, Zoneset: "zs_a",
				Name: fmt.Sprintf("z_%s_old_%s", h.name, x.a.Array[len(x.a.Array)-4:]), Members: append([]string{h.a}, tg...)})
			used[h.key] = true
			e.ZoneMask["zoned_not_masked"] = h.key + " " + x.a.Array + " fabric A"
			break
		}
	}
}
