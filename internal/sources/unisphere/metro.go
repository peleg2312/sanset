package unisphere

// SRDF/Metro bias and witness (docs/checks.md pmax_metro_bias,
// pmax_metro_witness_lost; research pmax-metro-bias). A Metro pair in
// ActiveBias has no witness deciding who survives: if the bias (R1) side
// fails, the other side goes Not Ready too and every host loses the
// devices, though ESXi sees paths to both arrays. For replication health
// ActiveBias stays a healthy state (StateRank); this is a separate risk.
//
// Read from the RDF group detail SANset already gets hourly
// (GET .../replication/symmetrix/{id}/rdf_group/{n}): witness (the group
// is itself a witness group), witnessConfigured, witnessEffective,
// biasConfigured, biasEffective, witnessProtectedPhysical,
// witnessProtectedVirtual, witnessDegraded. ASSUMED names (Unisphere 9.x/10.x
// rdfGroup model); a field not sent is nil and the pair state alone decides.

import (
	"encoding/json"
	"sort"
	"strings"
)

// MetroWitness is an RDF group's witness and bias fields (nil = not sent).
type MetroWitness struct {
	IsWitness  bool  `json:"is_witness,omitempty"` // the group links to a witness array, carries no data
	Configured *bool `json:"configured,omitempty"`
	Effective  *bool `json:"effective,omitempty"` // witnessEffective, or protected by a physical or virtual witness
	Bias       *bool `json:"bias,omitempty"`      // biasEffective
	Degraded   *bool `json:"degraded,omitempty"`
}

// parseWitness reads the witness fields; nil when none is there.
func parseWitness(o map[string]json.RawMessage) *MetroWitness {
	opt := func(keys ...string) *bool {
		var out *bool
		for _, k := range keys {
			if raw, ok := o[k]; ok && string(raw) != "null" {
				v := boolOf(raw)
				if out == nil || v {
					out = &v
				}
			}
		}
		return out
	}
	w := &MetroWitness{IsWitness: boolOf(o["witness"]), Configured: opt("witnessConfigured"),
		Effective: opt("witnessEffective", "witnessProtectedPhysical", "witnessProtectedVirtual"),
		Bias:      opt("biasEffective"), Degraded: opt("witnessDegraded")}
	if !w.IsWitness && w.Configured == nil && w.Effective == nil && w.Bias == nil && w.Degraded == nil {
		if _, sent := o["witness"]; !sent {
			return nil
		}
	}
	return w
}

// MetroPair is one storage group's SRDF/Metro pair and its witness risk.
type MetroPair struct {
	SG          string `json:"sg"`
	Group       int    `json:"rdf_group"`
	RemoteArray string `json:"remote_array,omitempty"`
	State       string `json:"state,omitempty"`
	// Risk: "witness-lost" (a witness was set up and is not protecting the
	// pair now), "bias" (bias only, no witness), "" (a witness protects it).
	Risk string `json:"risk,omitempty"`
}

// MetroRisk judges one Metro pair from its state and its group's witness fields.
func MetroRisk(state string, w *MetroWitness) string {
	bias := strings.EqualFold(strings.ReplaceAll(strings.TrimSpace(state), " ", ""), "activebias")
	if w != nil && w.Bias != nil && *w.Bias {
		bias = true
	}
	if w != nil && w.Effective != nil && *w.Effective && !bias {
		return ""
	}
	if !bias {
		return ""
	}
	if w != nil && (w.Configured != nil && *w.Configured || w.Degraded != nil && *w.Degraded) {
		return "witness-lost"
	}
	return "bias"
}

func isMetro(mode string) bool {
	l := strings.ToLower(mode)
	return strings.Contains(l, "active") || strings.Contains(l, "metro")
}

// metroPairs lists the Metro pairs of a replication read, sorted.
func metroPairs(r Replication) []MetroPair {
	groups := map[int]RDFGroup{}
	for _, g := range r.Groups {
		groups[g.Number] = g
	}
	var out []MetroPair
	for _, s := range r.SRDF {
		g, known := groups[s.Group]
		if s.SG == "" || !(known && g.Metro || isMetro(s.Mode) || slicesHasBias(s.States)) {
			continue
		}
		if g.Witness != nil && g.Witness.IsWitness {
			continue
		}
		out = append(out, MetroPair{SG: s.SG, Group: s.Group, RemoteArray: s.RemoteArray, State: metroState(s), Risk: MetroRisk(metroState(s), g.Witness)})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SG != out[j].SG {
			return out[i].SG < out[j].SG
		}
		return out[i].Group < out[j].Group
	})
	return out
}

// metroState: ActiveBias when any device of the group is in it (WorstState
// ranks it with ActiveActive, so read the list).
func metroState(s SGRDF) string {
	if slicesHasBias(s.States) {
		return "ActiveBias"
	}
	return s.State
}

func slicesHasBias(states []string) bool {
	for _, x := range states {
		if strings.EqualFold(strings.ReplaceAll(x, " ", ""), "activebias") {
			return true
		}
	}
	return false
}
