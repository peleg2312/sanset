package demo

// Demo series for seasonal anomalies and capacity (docs/anomaly.md,
// docs/capacity-surge.md): the hour-of-week normals the collector would
// store, the OpenShift PVC fullness it would read from Thanos, and a
// capacity surge on the first production OpenShift array.

import (
	"math"
	"regexp"
	"strings"
)

// learning: about one object in ten is too young for a seasonal normal.
func learning(key string) bool { return frac(key+"learn") < 0.1 }

var reID = regexp.MustCompile(`\bid="([^"]+)"`)

// normals answers sanset_normal_latency_ms (std: sanset_normal_latency_std_ms).
// The normal follows the routine daily shapes (backup, boot, day) but not
// the incident, which is what makes the incident stand out.
func (m *Metrics) normals(std bool, q string) []gen {
	if m.NoBaselines {
		return nil
	}
	var out []gen
	only := ""
	if x := reID.FindStringSubmatch(q); x != nil {
		only = x[1]
	}
	add := func(kind, sys, id string, f func(t float64) float64) {
		if (only != "" && id != only) || learning(kind+id) {
			return
		}
		g := gen{labels: map[string]string{"kind": kind, "system": sys, "id": id}, f: f}
		if std {
			g.f = func(t float64) float64 { return 0.08*f(t) + 0.03 }
		}
		out = append(out, g)
	}
	// A storage object's chart asks for its kind (kind="sg"): no VMs then.
	wantVM := !strings.Contains(q, `kind!="vm"`) && (!strings.Contains(q, `kind="`) || strings.Contains(q, `kind="vm"`))
	if wantVM {
		for _, v := range m.E.VMs {
			v := v
			add("vm", v.VC, v.VC+"/"+v.Name, func(float64) float64 { return v.Base })
		}
		if only != "" && len(out) > 0 {
			return out
		}
	}
	for _, g := range m.E.Groups {
		g := g
		if !m.E.Young[g.Name] {
			add("sg", g.Array, g.Name, func(t float64) float64 { return g.Base + pattern(g.Pattern, t) })
		}
	}
	for _, v := range m.E.PFVols {
		v := v
		add("pflex", v.System, v.Name, func(float64) float64 { return v.Base })
	}
	for _, b := range m.baselines() {
		if b.labels["kind"] == "ontap" {
			b := b
			add("ontap", b.labels["system"], b.labels["id"], b.f)
		}
	}
	return out
}

// pvcStats answers sanset_pvc_used_bytes and sanset_pvc_capacity_bytes for
// the bound claims: most half full, a few nearly full, some big ones barely used.
func (m *Metrics) pvcStats(name string) []gen {
	var out []gen
	for _, inv := range m.E.Inputs.OpenShift {
		for _, pv := range inv.PVs {
			if pv.Claim == "" || pv.Phase != "Bound" || strings.HasPrefix(pv.Claim, "restore/") {
				continue
			}
			ns, claim, _ := strings.Cut(pv.Claim, "/")
			size := float64(pv.SizeBytes)
			fill := 0.25 + 0.5*frac(inv.Cluster+pv.Claim)
			switch x := frac(inv.Cluster + pv.Claim + "full"); {
			case x < 0.015:
				fill = 0.9 + 0.09*frac(pv.Claim+"f")
			case x < 0.06 && size >= 200<<30:
				fill = 0.005 + 0.03*frac(pv.Claim+"e")
			}
			v := size
			if name == "sanset_pvc_used_bytes" {
				v = math.Round(fill * size)
			}
			out = append(out, gen{labels: map[string]string{"instance": inv.Cluster, "namespace": ns, "pvc": claim}, f: func(float64) float64 { return v }})
		}
	}
	return out
}

// surgeBytes is the demo surge: 9 TiB written into one OpenShift storage
// group over the last 3 hours.
const surgeBytes = 9 << 40

// surgeGroup is the storage group that surges (array, name).
func (m *Metrics) surgeGroup() (string, string) {
	for _, g := range m.E.Groups {
		if strings.HasPrefix(g.Name, "SG_OCP_PROD") {
			return g.Array, g.Name
		}
	}
	return "", ""
}

// surge is how much of the surge had landed by t (0..1): from 2 h 45 min
// ago to 30 min ago.
func (m *Metrics) surge(t float64) float64 {
	if t < 0 {
		return 1
	}
	start := m.now() - 165*60
	return math.Max(0, math.Min(1, (t-start)/(135*60)))
}
