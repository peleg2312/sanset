package incidents

import (
	"fmt"
	"io"
	"strings"
)

// WritePrometheus writes the open incidents as series, for Grafana:
//
//	sanset_incidents_open                                  how many are open
//	sanset_incident_open{incident,kind,element,severity,...}  1 per open incident
//
// The element is also split into the labels SANset's own series use
// (array and sg, switch and port, vc and host, system and pool, cluster
// and aggr), so a rule can say "unless on (array) sanset_incident_open".
//
// The API adds sanset_incident_vm and sanset_incident_host (the blast
// radius), so per-VM alert rules can leave out VMs under an open incident.
//
// names false (sign-in on: /metrics is open) leaves out the element and its
// labels: sanset_incident_open{incident,kind,severity}. At most max open
// incidents get a series (0: no limit); sanset_incidents_open counts all.
func WritePrometheus(w io.Writer, st *State, names bool, max int) {
	n := 0
	for _, in := range st.Incidents {
		if !in.Open() {
			continue
		}
		n++
		if max > 0 && n > max {
			continue
		}
		if !names {
			fmt.Fprintf(w, "sanset_incident_open{incident=%s,kind=%s,severity=%s} 1\n", Quote(in.ID), Quote(Kind(in.Element)), Quote(in.Severity))
			continue
		}
		var extra strings.Builder
		for _, l := range ElementLabels(in.Element) {
			fmt.Fprintf(&extra, ",%s=%s", l[0], Quote(l[1]))
		}
		fmt.Fprintf(w, "sanset_incident_open{incident=%s,kind=%s,element=%s,severity=%s%s} 1\n",
			Quote(in.ID), Quote(Kind(in.Element)), Quote(Value(in.Element)), Quote(in.Severity), extra.String())
	}
	fmt.Fprintf(w, "sanset_incidents_open %d\n", n)
}

// Quote is a Prometheus label value in quotes.
func Quote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return `"` + r.Replace(s) + `"`
}

// elemLabels names the parts of each element kind's value, in the label
// names SANset's own series use.
var elemLabels = map[string][]string{
	"vm": {"vc", "vm"}, "host": {"vc", "host"}, "cluster": {"vc", "esx_cluster"}, "ds": {"vc", "datastore"},
	"sg": {"array", "sg"}, "director": {"array", "director"}, "srdf": {"array", "rdf_group"}, "array": {"array"},
	"port": {"switch", "port"}, "switch": {"switch"}, "fabric": {"fabric"}, "fi": {"domain", "fi"},
	"pfvol": {"system", "volume"}, "pfpool": {"system", "pool"}, "pfsystem": {"system"},
	"navol": {"cluster", "svm", "volume"}, "aggr": {"cluster", "aggr"}, "ontap": {"cluster"},
	"lun": {"naa"}, "pv": {"ocp_cluster", "pv"}, "ocp": {"ocp_cluster"}, "vcenter": {"vc"},
}

// ElementLabels splits an element into label pairs ("sg:0123/SG_A" ->
// array=0123, sg=SG_A). The last part takes the rest of the value (port
// names hold "/").
func ElementLabels(elem string) [][2]string {
	names := elemLabels[Kind(elem)]
	if len(names) == 0 {
		return nil
	}
	parts := strings.SplitN(Value(elem), "/", len(names))
	if len(parts) != len(names) {
		return nil
	}
	out := make([][2]string, len(names))
	for i, n := range names {
		out[i] = [2]string{n, parts[i]}
	}
	return out
}
