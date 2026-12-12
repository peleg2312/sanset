package demo

import (
	"strings"
)

// The demo's versions (Advisories page) and ransomware signals (Ransomware
// page): what the collectors and Harvest would publish. docs/advisories.md,
// docs/ransomware.md.

// ArrayVersion is a demo array's model and microcode: six on an older
// PowerMaxOS 10 (the sample pack's critical DSA), six on 5978.
func ArrayVersion(i int) (model, ucode string) {
	switch {
	case i < 6:
		return "PowerMax_8500", "6079.175.0"
	case i >= 18:
		return "PowerMax_8000", "5978.711.711"
	}
	return "PowerMax_8500", "6079.225.0"
}

// SourceVersion is what sanset_source_info says for a source: MDS per
// switch (four still on NX-OS 8.4), PowerFlex per system.
func SourceVersion(typ, name string) string {
	switch typ {
	case "mds":
		if strings.HasSuffix(name, "-05") || strings.HasSuffix(name, "-06") {
			return "8.4(2c)"
		}
		return "9.3(2)"
	case "powerflex":
		if name == "pflex-dc1" {
			return "4.5.2.100"
		}
		return "4.6.0.200"
	}
	return map[string]string{"aria": "8.18.2", "unisphere": "10.1.0.6", "ucs": "2.0(1q)", "kuparashit": "1.4", "openshift": "4.16", "vcenter": "8.0.3"}[typ]
}

// ontapVersion: Harvest's node_labels version, by cluster.
func ontapVersion(cluster string) string {
	if cluster == naCluster {
		return "NetApp Release 9.14.1P3: Mon Sep 08 12:00:00 UTC 2026"
	}
	return "NetApp Release 9.15.1P2: Tue Oct 21 12:00:00 UTC 2026"
}

// ransomSG: the planted storage group (encrypted writes since last night),
// one to watch, an array still learning, and one array whose Unisphere
// returns no reduction numbers (a coverage gap).
func (e *Estate) ransomRole(g GroupInfo) string {
	idx := -1
	for i, a := range e.Arrays {
		if a == g.Array {
			idx = i
		}
	}
	switch {
	case idx == 22:
		return "none"
	case idx == 23:
		return "learning"
	}
	if idx == 7 && g.Name == e.firstGroup(7, "signal") {
		return "signal"
	}
	if idx == 9 && g.Name == e.firstGroup(9, "watch") {
		return "watch"
	}
	return ""
}

func (e *Estate) firstGroup(arrayIdx int, _ string) string {
	if arrayIdx >= len(e.Arrays) {
		return ""
	}
	for _, g := range e.Groups {
		if g.Array == e.Arrays[arrayIdx] && !strings.HasSuffix(g.Name, "_RDM") {
			return g.Name
		}
	}
	return ""
}

// securitySeries answers the advisories' and ransomware page's queries.
func (m *Metrics) securitySeries(name, q string) ([]gen, bool) {
	e := m.E
	var out []gen
	add := func(l map[string]string, f func(t float64) float64) { out = append(out, gen{labels: l, f: f}) }
	switch name {
	case "sanset_powermax_array_info":
		for i, a := range e.Arrays {
			model, ucode := ArrayVersion(i)
			if _, up := m.DefChangePick(); up == a { // upgraded last night (defchange.go)
				add(map[string]string{"instance": e.unisphereOf(a), "array": a, "model": model, "ucode": defPMaxFrom}, m.defVersionGen(DefChangePMax, true))
				add(map[string]string{"instance": e.unisphereOf(a), "array": a, "model": model, "ucode": ucode}, m.defVersionGen(DefChangePMax, false))
				continue
			}
			add(map[string]string{"instance": e.unisphereOf(a), "array": a, "model": model, "ucode": ucode}, func(float64) float64 { return 1 })
		}
	case "node_labels":
		seen := map[string]bool{}
		upgraded, _ := m.DefChangePick() // its nodes carry their upgrade (below)
		for _, n := range naNodes {
			seen[naCluster+"/"+n] = true
			add(map[string]string{"cluster": naCluster, "node": n, "version": ontapVersion(naCluster)}, func(float64) float64 { return 1 })
		}
		for _, v := range e.NAVols {
			if k := v.Cluster + "/" + v.Node; !seen[k] && v.Node != "" && v.Cluster != upgraded {
				seen[k] = true
				add(map[string]string{"cluster": v.Cluster, "node": v.Node, "version": ontapVersion(v.Cluster)}, func(float64) float64 { return 1 })
			}
		}
		// The OpenShift ONTAP cluster upgraded to 9.18.1 HA pair by HA pair (defchange.go).
		if up := upgraded; up != "" {
			for i := range DefONTAPNodes {
				n := DefONTAPNode(up, i)
				if seen[up+"/"+n] {
					continue
				}
				add(map[string]string{"cluster": up, "node": n, "version": defONTAPFrom}, m.defNodeVersionGen(i, true))
				add(map[string]string{"cluster": up, "node": n, "version": defONTAPTo}, m.defNodeVersionGen(i, false))
			}
		}
	case "sanset_powermax_sg_unreducible_bytes", "sanset_powermax_sg_reducible_bytes", "sanset_powermax_sg_drr":
		first := strings.Contains(q, "tfirst_over_time")
		gb := m.groupBytes()
		now := m.now()
		for _, g := range e.Groups {
			role := e.ransomRole(g)
			if role == "none" {
				continue
			}
			data := 0.55 * gb[g.Array+"/"+g.Name]
			if data <= 0 {
				continue
			}
			base := 0.10 + 0.25*frac("unred"+g.Name)
			g := g
			add(map[string]string{"instance": e.unisphereOf(g.Array), "array": g.Array, "sg": g.Name}, func(t float64) float64 {
				if first {
					if role == "learning" {
						return now - 6*86400
					}
					return now - 40*86400
				}
				share := base
				if t >= 0 {
					switch role {
					case "signal":
						share = 0.78 // since about 02:00: the data stopped reducing
					case "watch":
						share = base + 0.13
					}
				}
				switch name {
				case "sanset_powermax_sg_unreducible_bytes":
					return data * share
				case "sanset_powermax_sg_reducible_bytes":
					return data * (1 - share)
				}
				return 1 / (share + (1-share)/4)
			})
		}
	case "ems_events":
		now := m.now()
		last := strings.Contains(q, "tlast_over_time")
		if !last { // the planted EMS cases (ems.go) next to the ARP events; tlast_over_time asks for times
			out = append(out, m.emsSeries(q)...)
		}
		for i, v := range e.NAVols {
			if len(v.LUNs) == 0 || arpRaw(v) != "enabled" || i%7 != 0 {
				continue
			}
			at := now - float64(3600*(5+i%40))
			add(map[string]string{"cluster": v.Cluster, "node": v.Node, "message": "arw.volume.state", "volume": v.Volume, "svm": v.SVM, "severity": "notice"}, func(float64) float64 {
				if last {
					return at
				}
				return 1
			})
		}
	default:
		return nil, false
	}
	return out, true
}

// arpRaw is a demo ONTAP volume's anti_ransomware.state as Harvest labels it.
func arpRaw(v NAVol) string {
	switch f := frac("arp" + v.Cluster + v.Volume); {
	case v.Type == "dp":
		return "disabled"
	case f < 0.6:
		return "enabled"
	case f < 0.8:
		return "dry_run"
	}
	return "disabled"
}
