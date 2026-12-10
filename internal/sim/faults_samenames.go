package sim

import "fmt"

// FaultSameArrayNames: PowerFlex system 1 reports the name of NetApp cluster
// 1 ("ntap-01"), as sites do when two platforms name their systems after
// the same data center. The estate is the same; only the name repeats.
// Every page, link, filter and metric join that keys an array by its bare
// name must keep the two apart (docs/simulation.md).
const FaultSameArrayNames = "same-array-names"

func init() { FaultModes = append(FaultModes, FaultSameArrayNames) }

// FaultSameNamesSites: PowerFlex system 2 reports the name of system 1, as
// two data centers do that each name their system the same ("pflex-01" at
// maof and at fn). Both are PowerFlex, so the platform does not tell them
// apart: the site (or the source name) must (docs/simulation.md).
const FaultSameNamesSites = "same-names-sites"

func init() { FaultModes = append(FaultModes, FaultSameNamesSites) }

// pfSystemName is the name PowerFlex system idx gives itself.
func (e *Estate) pfSystemName(idx int) string {
	if idx == 1 && e.Fault(FaultSameNamesSites) {
		return fmt.Sprintf("pflex-%02d", 1)
	}
	if idx == 0 && e.Fault(FaultSameArrayNames) {
		return ONTAPName(0)
	}
	return fmt.Sprintf("pflex-%02d", idx+1)
}
