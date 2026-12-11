package demo

import (
	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/probe"
)

// FieldCheckDemo plants the demo's site assumptions (docs/field-checks.md):
// on unis03 the FEPort answers dropped PercentBusy (as in the drift demo)
// and the guessed ransomware field names are not there; on the MDS
// switches the port speed comes as "speed", not "oper_speed".
var FieldCheckDemo = map[string]map[string]string{ // instance -> field -> status ("missing" or the key used)
	"unis03": {
		"FEPort PercentBusy": "missing",
		"systems/*/storage-groups: unreducible_data_gb | unreducible_capacity_gb | unreducible_gb | unreducible_data_tb": "missing",
		"systems/*/storage-groups: reducible_data_gb | reducible_capacity_gb | reducible_gb | reducible_data_tb":         "missing",
	},
}

// fieldFound is sanset_source_field_found for every demo source: every
// expected field found, but what FieldCheckDemo plants. Calls a version
// does not make (PowerFlex 5.x on 4.x) have no series.
func (m *Metrics) fieldFound() []gen {
	var out []gen
	for _, s := range m.Sources {
		for _, f := range probe.Expected(config.Source{Type: s.Type, Name: s.Name}) {
			if f.Source == config.TypePowerFlex && (f.Call == "metrics/query" || f.Call == "Node/instances") {
				continue // 5.x only
			}
			label := f.FieldLabel()
			v, used := 1.0, ""
			if len(f.Keys) > 1 {
				used = f.Keys[0]
			}
			if s.Type == config.TypeMDS && label == "mds:show interface: oper_speed | speed" {
				used = "speed"
			}
			if st, ok := FieldCheckDemo[s.Name][label]; ok && st == "missing" {
				v, used = 0, ""
			}
			l := map[string]string{"source": s.Type, "instance": s.Name, "field": label, "used": used}
			out = append(out, gen{labels: l, f: func(float64) float64 { return v }})
		}
	}
	return out
}
