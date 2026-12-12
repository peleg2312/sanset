package demo

// The Dell gaps round in the demo (docs/demo.md): PowerMax alerts (a failed
// director, a failed drive, an SRP near full), SRP efficiency, a port group
// on one director and a storage group with mixed SRDF modes, PowerFlex MDM
// cluster state, an SDS in maintenance, a disk with errors and provisioned
// space per pool. The SG missing Diamond comes from the slow groups
// (objdell.go: they run on Diamond).

import (
	"math"
	"regexp"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// demoAlert is one planted Unisphere alert.
type demoAlert struct {
	array, id, sev, obj, objType, text string
	ago                                float64 // seconds before now it was raised
}

// demoAlerts: a director offline on the first array (crit), a failed drive
// on the second (fatal: sparing), an SRP over its subscription warning and
// a minor one.
func (e *Estate) demoAlerts() []demoAlert {
	var out []demoAlert
	if len(e.Arrays) > 0 {
		out = append(out, demoAlert{e.Arrays[0], "6f1c2d3e-0001", "critical", "FA-2D", "Director", "Director FA-2D is offline: its ports are not logged in", 95 * 60})
	}
	if len(e.Arrays) > 1 {
		out = append(out, demoAlert{e.Arrays[1], "6f1c2d3e-0002", "fatal", "1A:C5", "Disk", "Drive 1A:C5 failed; sparing to a spare drive is in progress", 4 * 3600})
	}
	if len(e.Arrays) > 2 {
		out = append(out, demoAlert{e.Arrays[2], "6f1c2d3e-0003", "warning", "SRP_1", "SRP", "SRP_1 subscribed capacity is above 120% of usable", 26 * 3600},
			demoAlert{e.Arrays[2], "6f1c2d3e-0004", "minor", "", "Array", "Array time differs from the NTP server by 3 s", 3 * 86400})
	}
	return out
}

// dellGapCases sets the topology side: masking, SRDF modes, PowerFlex states.
func (e *Estate) dellGapCases() {
	if len(e.Arrays) > 0 {
		for _, inv := range e.Inputs.PowerMax {
			for ai := range inv.Arrays {
				a := &inv.Arrays[ai]
				if a.Array != e.Arrays[0] || a.Masking == nil || len(a.Masking.Views) == 0 || len(a.Ports) < 2 {
					continue
				}
				// A backup host masked through a port group whose ports are all on one director.
				dir := a.Ports[0].Director()
				var ports []string
				for _, p := range a.Ports {
					if p.Director() == dir && len(ports) < 2 {
						ports = append(ports, p.ID)
					}
				}
				sg := a.Masking.Views[0].SG
				a.Masking.PortGroups = append(a.Masking.PortGroups, unisphere.PortGroup{ID: "PG_BACKUP_" + strings.ReplaceAll(dir, "-", ""), Ports: ports})
				a.Masking.Initiators = append(a.Masking.Initiators, unisphere.InitiatorGroup{ID: "IG_BACKUP01", WWPNs: []string{"10:00:00:90:fa:00:be:01"}})
				a.Masking.Views = append(a.Masking.Views, unisphere.MaskingView{ID: sg + "_BACKUP01_MV", SG: sg, PG: "PG_BACKUP_" + strings.ReplaceAll(dir, "-", ""), IG: "IG_BACKUP01"})
				// SRDF: the group replicates synchronously to one site and asynchronously to another, on separate RDF groups.
				a.RDF = append(a.RDF, unisphere.SGRDFMode{SG: sg, Group: 10, Mode: "Synchronous"}, unisphere.SGRDFMode{SG: sg, Group: 20, Mode: "Asynchronous"})
			}
		}
	}
	three, two, rep := 3, 2, 2
	for n, inv := range e.Inputs.PowerFlex {
		ver := "R4_6.0.0"
		inv.MDM = &powerflex.MDMCluster{State: "ClusteredNormal", Mode: "ThreeNodes", GoodNodes: &three, GoodReplicas: &rep, Versions: []string{ver}}
		if n%4 == 1 { // the second system: an MDM lost
			inv.MDM = &powerflex.MDMCluster{State: "ClusteredDegraded", Mode: "ThreeNodes", GoodNodes: &two, GoodReplicas: &rep, Versions: []string{ver}}
		}
		for i := range inv.SDSs {
			inv.SDSs[i].Maintenance, inv.SDSs[i].Version = "NoMaintenance", ver
			// Firmware upgrade on its server, on the second system (the one
			// already in work, MDM lost): on the first, whose one domain must
			// take one SDS down safely (plan checks), it would make every
			// further SDS down a loss of access.
			if n == 1 && inv.SDSs[i].Name == "sds-03" {
				inv.SDSs[i].Maintenance = "InMaintenance"
			}
		}
		for i := range inv.Devices {
			inv.Devices[i].ErrorState, inv.Devices[i].State = "NoError", "Normal"
			if n == 0 && strings.HasSuffix(inv.Devices[i].SDSID, "-sds05") && i%6 == 4 {
				inv.Devices[i].ErrorState = "MediumError"
			}
		}
		for i := range inv.SDCs {
			if inv.SDCs[i].Version == "" {
				inv.SDCs[i].Version = ver
			}
		}
	}
}

var reSLOLevel = regexp.MustCompile(`slo=~"\(\?i\)(\w+)"`)

// dellGapSeries answers the alert, SRP efficiency, PowerFlex provisioned
// and service level compliance queries.
func (m *Metrics) dellGapSeries(name, q string) ([]gen, bool) {
	e := m.E
	switch {
	case name == unisphere.AlertMetric:
		var out []gen
		now := m.now()
		for _, a := range e.demoAlerts() {
			at := math.Floor(now - a.ago)
			out = append(out, gen{labels: map[string]string{"instance": e.unisphereOf(a.array), "array": a.array, "id": a.id, "severity": a.sev, "state": "new",
				"type": "array", "object": a.obj, "object_type": a.objType, "text": a.text}, f: func(t float64) float64 {
				if t < at {
					return math.NaN()
				}
				return at
			}})
		}
		return out, true
	case name == unisphere.AlertsReadMetric || name == unisphere.AlertsOpenMetric:
		n := map[string]float64{}
		for _, a := range e.Arrays {
			n[e.unisphereOf(a)] += 0
		}
		for _, a := range e.demoAlerts() {
			n[e.unisphereOf(a.array)]++
		}
		var out []gen
		for _, src := range sortedKeys(n) {
			v := 1.0
			if name == unisphere.AlertsOpenMetric {
				v = n[src]
			}
			out = append(out, gen{labels: map[string]string{"instance": src}, f: func(float64) float64 { return v }})
		}
		return out, true
	case strings.HasPrefix(name, "sanset_powermax_srp_") && isSRPEff(name):
		var out []gen
		for _, s := range e.SRPs {
			s := s
			drr := 1.6 + 2.2*frac(s.Array+"drr")
			var v float64
			switch name {
			case unisphere.SRPDRRMetric:
				v = drr
			case unisphere.SRPOverallMetric:
				v = drr * (2.5 + 3*frac(s.Array+"eff"))
			case unisphere.SRPAllocMetric:
				v = s.Used * drr * 0.92
			case unisphere.SRPSnapUsedMetric:
				v = s.Used * (0.03 + 0.09*frac(s.Array+"snap"))
			case unisphere.SRPSnapTotalMetric:
				v = s.Used * (0.6 + 0.8*frac(s.Array+"snapt"))
			case unisphere.SRPEffUsedMetric:
				v = 100 * s.Used / math.Max(s.Total, 1) * 0.97
			case unisphere.SRPDREnabledMetric:
				v = 80 + 20*frac(s.Array+"dre")
			}
			out = append(out, gen{labels: map[string]string{"array": s.Array, "srp": s.Name, "instance": e.unisphereOf(s.Array)}, f: func(float64) float64 { return v }})
		}
		return out, true
	case name == "sanset_powerflex_pool_subscribed_bytes" || name == "sanset_powerflex_pool_thin_provisioned_bytes" ||
		name == "sanset_powerflex_pool_thick_provisioned_bytes" || name == "sanset_powerflex_pool_raw_capacity_bytes":
		var out []gen
		seen := map[string]bool{}
		pools := append([]PFPool{}, e.PFPools...)
		for _, v := range e.PFVols { // the OpenShift systems' pools (as metrics.go)
			pools = append(pools, PFPool{System: v.System, Name: v.Pool})
		}
		for _, p := range pools {
			if seen[p.System+"/"+p.Name] {
				continue
			}
			seen[p.System+"/"+p.Name] = true
			usable := PFPoolUsableBytes(p.System, p.Name)
			sub := usable * (0.8 + 1.4*frac(p.System+p.Name+"sub"))
			v := sub
			switch name {
			case "sanset_powerflex_pool_thin_provisioned_bytes":
				v = sub * 0.85
			case "sanset_powerflex_pool_thick_provisioned_bytes":
				v = sub * 0.15
			case "sanset_powerflex_pool_raw_capacity_bytes":
				v = float64(PFPoolRawBytes(p.System, p.Name))
			}
			out = append(out, gen{labels: map[string]string{"system": p.System, "pool": p.Name}, f: func(float64) float64 { return v }})
		}
		return out, true
	case name == "sanset_powermax_storage_group_write_response_time" && strings.Contains(q, "<= bool"):
		// Service level compliance (dell_slo.go): per group of the asked level,
		// the share of intervals within. The slow groups (Diamond) miss often.
		mm := reSLOLevel.FindStringSubmatch(q)
		if mm == nil {
			return nil, true
		}
		lv, _ := m.dellObjSeries("sanset_powermax_storage_group_slo_info")
		var out []gen
		for _, g := range lv {
			if !strings.EqualFold(g.labels["slo"], mm[1]) {
				continue
			}
			a, id := g.labels["array"], g.labels["id"]
			v := 0.97 + 0.03*frac(a+id+"in")
			if strings.EqualFold(mm[1], "Diamond") {
				v = 0.62 + 0.3*frac(a+id+"in")
			}
			out = append(out, gen{labels: map[string]string{"array": a, "id": id}, f: func(float64) float64 { return v }})
		}
		return out, true
	}
	return nil, false
}

func isSRPEff(name string) bool {
	switch name {
	case unisphere.SRPDRRMetric, unisphere.SRPOverallMetric, unisphere.SRPAllocMetric, unisphere.SRPSnapUsedMetric,
		unisphere.SRPSnapTotalMetric, unisphere.SRPEffUsedMetric, unisphere.SRPDREnabledMetric:
		return true
	}
	return false
}
