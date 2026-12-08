package incidents

import (
	"fmt"
	"io"
	"strings"
)

// WritePrometheus writes the open incidents as series, for Grafana:
//
//	sanset_incidents_open                                  how many are open
//	sanset_incident_open{incident,kind,element,severity}  1 per open incident
//
// The API adds sanset_incident_vm and sanset_incident_host (the blast
// radius), so per-VM alert rules can leave out VMs under an open incident.
func WritePrometheus(w io.Writer, st *State) {
	n := 0
	for _, in := range st.Incidents {
		if !in.Open() {
			continue
		}
		n++
		fmt.Fprintf(w, "sanset_incident_open{incident=%s,kind=%s,element=%s,severity=%s} 1\n",
			Quote(in.ID), Quote(Kind(in.Element)), Quote(Value(in.Element)), Quote(in.Severity))
	}
	fmt.Fprintf(w, "sanset_incidents_open %d\n", n)
}

// Quote is a Prometheus label value in quotes.
func Quote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return `"` + r.Replace(s) + `"`
}
