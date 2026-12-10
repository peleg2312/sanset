package sim

import (
	"regexp"
	"strings"
)

// FaultHarvestVserver: every fake Harvest exporter names the SVM "vserver",
// not "svm", on every series (a site's Harvest release or a hand-written
// template that does not rename it with "^vserver => svm"). The inventory
// and every NetApp page, latency, IOPS and neighbours read must still work
// (internal/metrics/harvestsvm.go).
const FaultHarvestVserver = "harvest-vserver"

func init() { FaultModes = append(FaultModes, FaultHarvestVserver) }

var reSVMKey = regexp.MustCompile(`([{,])svm="`)

// harvestVserverBody renames the svm label to vserver in an exposition body.
func (e *Estate) harvestVserverBody(body []byte) []byte {
	if !e.Fault(FaultHarvestVserver) {
		return body
	}
	var out strings.Builder
	for _, line := range strings.SplitAfter(string(body), "\n") {
		if !strings.HasPrefix(line, "#") {
			line = reSVMKey.ReplaceAllString(line, `${1}vserver="`)
		}
		out.WriteString(line)
	}
	return []byte(out.String())
}
