package demo

import (
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

// Smart zoning and fcalias, as at Gilad's site (docs/demo.md "Smart zoning"):
// every switch reports smart zoning on for its VSAN ("show zone status"),
// every zone member is given by an fcalias with its role (host HBAs init,
// array ports target), and each fabric's fcalias database comes with the
// zones ("show fcalias"). The NPV domain (npv.go) gets a multi-host cluster
// zone, legal under smart zoning. Planted mistakes:
//   - maof fabric A: one zone with an array port given no role (acts as both),
//     one zone with a host HBA tagged target;
//   - dr fabric A: smart zoning off on VSAN 10 while its zones give roles;
//   - maof fabric A's fcalias database: an fcalias no zone uses whose pWWN
//     logs in nowhere, and an empty one.

// SmartCase names the planted zones and fcaliases (for tests and docs).
type SmartCase struct {
	NoRoleZone, WrongRoleZone, ClusterZone string // maof fabric A zone names
	OffSwitch                              string // dr's fabric A switch, smart zoning off
	Unused, Empty                          string // maof fabric A fcaliases
}

func isArrayWWPN(w string) bool {
	return strings.HasPrefix(w, "50:") || strings.Contains(w, ":00:a0:98:")
}

// swPos is a demo switch's place in its fabric ("01".."06"): 01-03 maof, 04-05 fn, 06 dr.
func swPos(sw string) string { return sw[max(0, len(sw)-2):] }

func swSiteKey(sw string) string {
	p := swPos(sw)
	site := "maof"
	switch {
	case p == "04" || p == "05":
		site = "fn"
	case p == "06":
		site = "dr"
	}
	return site + "/" + strings.ToUpper(sw[4:5])
}

func (e *Estate) smartZones() {
	e.SmartCase = SmartCase{}
	name := map[string]string{} // wwpn -> fcalias name
	for _, x := range e.Exports {
		for h, host := range x.ESX {
			for k, w := range host.PWWNs {
				name[w] = "fca_" + h + "_hba" + string(rune('0'+k))
			}
		}
	}
	for _, inv := range e.Inputs.PowerMax {
		for _, a := range inv.Arrays {
			for _, p := range a.Ports {
				name[p.WWPN] = "fca_" + a.Array[max(0, len(a.Array)-4):] + "_" + strings.NewReplacer(":", "_", "-", "").Replace(p.ID)
			}
		}
	}
	aliasOf := func(w string) string {
		if n := name[w]; n != "" {
			return n
		}
		return "fca_" + strings.ReplaceAll(w[max(0, len(w)-8):], ":", "")
	}
	// The NPV domain's cluster zone: up to four of its hosts' fabric A
	// HBAs zoned to the same array ports, in one zone.
	if fi := e.npvFI("A"); fi != nil {
		inv := e.fab[fi.Switch]
		byTargets := map[string][]int{}
		var order []string
		for i, z := range inv.Zones {
			if len(z.Members) < 2 || isArrayWWPN(z.Members[0]) || !e.behind(fi, z.Members[0]) {
				continue
			}
			k := strings.Join(z.Members[1:], ",")
			if len(byTargets[k]) == 0 {
				order = append(order, k)
			}
			byTargets[k] = append(byTargets[k], i)
		}
		for _, k := range order {
			zs := byTargets[k]
			if len(zs) < 2 {
				continue
			}
			zs = zs[:min(4, len(zs))]
			first := inv.Zones[zs[0]]
			z := mds.Zone{VSAN: first.VSAN, Zoneset: first.Zoneset, Name: "zc_" + e.npvDom + "_cluster_a"}
			for _, i := range zs {
				z.Members = append(z.Members, inv.Zones[i].Members[0])
			}
			z.Members = append(z.Members, first.Members[1:]...)
			inv.Zones = append(inv.Zones, z)
			e.SmartCase.ClusterZone = z.Name
			break
		}
	}
	db := map[string]map[string][]string{} // site/letter -> vsan/name -> wwpns
	for _, inv := range e.Inputs.Fabric {
		sk := swSiteKey(inv.Switch)
		if db[sk] == nil {
			db[sk] = map[string][]string{}
		}
		on := map[int]bool{}
		for i := range inv.Zones {
			z := &inv.Zones[i]
			z.RolesRead, z.Roles, z.FCAliases = true, map[string]string{}, map[string][]string{}
			on[z.VSAN] = true
			for _, w := range z.Members {
				role := mds.RoleInit
				if isArrayWWPN(w) {
					role = mds.RoleTarget
				}
				z.Roles[w] = role
				a := aliasOf(w)
				z.FCAliases[a] = []string{w}
				db[sk][itoa(z.VSAN)+"/"+a] = []string{w}
			}
		}
		if swPos(inv.Switch) == "06" && inv.Fabric == "A" && len(on) > 0 {
			for v := range on {
				on[v] = false // dr fabric A: smart zoning off, roles given anyway
			}
			e.SmartCase.OffSwitch = inv.Switch
		}
		if len(on) > 0 {
			inv.SmartZoning = on
		}
	}
	// maof fabric A: a zone with an array port without a role, one with a
	// host HBA tagged target (zones on mds-a-02, sorted, past the first ones).
	if inv := e.fab["mds-a-02"]; inv != nil {
		var idx []int
		for i, z := range inv.Zones {
			if len(z.Members) == 3 && !isArrayWWPN(z.Members[0]) && isArrayWWPN(z.Members[1]) {
				idx = append(idx, i)
			}
		}
		sort.SliceStable(idx, func(a, b int) bool { return inv.Zones[idx[a]].Name < inv.Zones[idx[b]].Name })
		if len(idx) > 12 {
			nr, wr := &inv.Zones[idx[10]], &inv.Zones[idx[12]]
			delete(nr.Roles, nr.Members[2])
			wr.Roles[wr.Members[0]] = mds.RoleTarget
			e.SmartCase.NoRoleZone, e.SmartCase.WrongRoleZone = nr.Name, wr.Name
		}
	}
	if d := db["maof/A"]; d != nil {
		e.SmartCase.Unused, e.SmartCase.Empty = "fca_esx_retired_hba0", "fca_spare_slot"
		d["10/"+e.SmartCase.Unused] = []string{"20:00:00:25:b5:ee:ee:01"}
		d["10/"+e.SmartCase.Empty] = nil
	}
	for _, inv := range e.Inputs.Fabric {
		if d := db[swSiteKey(inv.Switch)]; len(d) > 0 {
			inv.FCAliasDB = d
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for ; n > 0; n /= 10 {
		s = string(rune('0'+n%10)) + s
	}
	return s
}

// npvFI is the NPV domain's FI on one side.
func (e *Estate) npvFI(side string) *FIInfo {
	for i := range e.FIs {
		if e.FIs[i].Domain == e.npvDom && e.FIs[i].Side == side && e.npvDom != "" {
			return &e.FIs[i]
		}
	}
	return nil
}

// behind: the WWPN logs in on the FI's MDS port-channel.
func (e *Estate) behind(fi *FIInfo, w string) bool {
	for _, l := range e.fab[fi.Switch].Logins {
		if l.WWPN == w {
			return l.Port == fi.MDSPC
		}
	}
	return false
}
