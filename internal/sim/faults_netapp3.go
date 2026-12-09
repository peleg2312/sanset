package sim

import (
	"bytes"
	"net/http"
	"strings"
	"time"
)

// NetApp end to end, round 3: a Harvest that is half-working per cluster.
// Harvest is no SANset source, so these must show as per-cluster "harvest"
// rows on Settings > Sources, in sanset probe, and keep Reclaim honest.
const (
	// FaultONTAPPerfStopped: ntap-02's Harvest still exports its Rest
	// objects (lun_labels, sizes) but no RestPerf numbers (lun_* and
	// volume_* perf series): the RestPerf poller died or its Lun and
	// Volume perf templates are not loaded.
	FaultONTAPPerfStopped = "ontap-perf-stopped"
	// FaultONTAPClusterGone: ONTAPGoneAfter after start, ntap-03's Harvest
	// exporter answers 503 with an HTML page (poller down behind a proxy):
	// SANset's scrape pushes nothing more for that cluster.
	FaultONTAPClusterGone = "ontap-cluster-gone"
)

// ONTAPGoneAfter is when ontap-cluster-gone takes ntap-03's exporter down.
var ONTAPGoneAfter = 5 * time.Minute

func init() { FaultModes = append(FaultModes, FaultONTAPPerfStopped, FaultONTAPClusterGone) }

// ontapPerfStopped empties ntap-02's perf part of lun_ and volume_ series (EMS stays).
func (e *Estate) ontapPerfStopped(idx int, b *bytes.Buffer) {
	if idx != 1 || !e.Fault(FaultONTAPPerfStopped) {
		return
	}
	var out bytes.Buffer
	for _, line := range strings.SplitAfter(b.String(), "\n") {
		if strings.HasPrefix(line, "lun_") || strings.HasPrefix(line, "volume_") {
			continue
		}
		out.WriteString(line)
	}
	*b = out
}

// ontapGone answers for ntap-03's exporter once it is down; true: answered.
func (e *Estate) ontapGone(idx int, w http.ResponseWriter) bool {
	if idx != 2 || !e.Fault(FaultONTAPClusterGone) || time.Since(e.started) < ONTAPGoneAfter {
		return false
	}
	w.Header().Set("Content-Type", "text/html")
	w.WriteHeader(http.StatusServiceUnavailable)
	w.Write([]byte("<html><body><h1>503 Service Unavailable</h1>No server is available to handle this request.</body></html>\n"))
	return true
}
