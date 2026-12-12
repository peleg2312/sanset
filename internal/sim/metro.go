package sim

// SRDF/Metro witness fields in sansim (internal/sources/unisphere/metro.go,
// docs/checks.md pmax_metro_bias, pmax_metro_witness_lost). Every RDF group
// detail sends witness, witnessConfigured, witnessEffective, biasEffective
// and witnessDegraded (false: no Metro group by default).
//
//	unisphere-metro-bias  the second array's group 10 is SRDF/Metro with a witness configured but not
//	                      effective (degraded): its two storage groups' pairs are ActiveBias
//
// Same calls as before; the fields ride on the hourly rdf_group detail.

const FaultMetroBias = "unisphere-metro-bias"

func init() { FaultModes = append(FaultModes, FaultMetroBias) }

// metroBias: array a's group 10 runs Metro on bias (the fault, second array).
func (e *Estate) metroBias(a int) bool { return a == 1 && e.Fault(FaultMetroBias) }

// metroGroup adds the witness fields to an RDF group detail.
func (e *Estate) metroGroup(a, n int, m map[string]any) map[string]any {
	m["witness"], m["witnessConfigured"], m["witnessEffective"], m["biasEffective"], m["witnessDegraded"] = false, false, false, false, false
	if n == 10 && e.metroBias(a) {
		m["modes"], m["metro"], m["async"] = []string{"Active"}, true, false
		m["witnessConfigured"], m["biasEffective"], m["witnessDegraded"] = true, true, true
	}
	return m
}
