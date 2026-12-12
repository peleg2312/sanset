package demo

import (
	"sort"
	"strings"
)

// KupFolder is where the demo's kuparashit exports are read from: the
// topology job reports its pull numbers under this folder (the Sources page
// shows it as the vCenter inventory row).
const KupFolder = "/var/lib/sanset/inventory/kuparashit"

// feedJobs are the pull rows that are not configured sources: one per ONTAP
// cluster read through Harvest (collector/ontap_health.go records them
// hourly) and the kuparashit topology job, under its folder. The Sources
// page lists them with their age (WP8 F11).
func (e *Estate) feedJobs() []Source {
	seen := map[string]bool{}
	for _, v := range e.NAVols {
		if v.Cluster != "" {
			seen[v.Cluster] = true
		}
	}
	for _, l := range e.NALuns {
		if l.Cluster != "" {
			seen[l.Cluster] = true
		}
	}
	for _, n := range e.NANamespaces {
		if n.Cluster != "" {
			seen[n.Cluster] = true
		}
	}
	var cl []string
	for c := range seen {
		cl = append(cl, c)
	}
	sort.Strings(cl)
	out := make([]Source, 0, len(cl)+1)
	for _, c := range cl {
		out = append(out, Source{Type: "harvest", Name: c})
	}
	return append(out, Source{Type: "kuparashit", Name: KupFolder})
}

// sdcVersion is the SDC driver version the gateway reports (versionInfo),
// "R4_6.0.200" for a 4.6.0.200 system: the SDCs run their system's release.
func sdcVersion(system string) string {
	return "R" + strings.Replace(SourceVersion("powerflex", system), ".", "_", 1)
}

// tridentVols are the Trident FlexVols, one per OpenShift namespace or LUN
// (each PV has its own FlexVol).
func (e *Estate) tridentVols() []NANamespace {
	seen := map[string]bool{}
	var out []NANamespace
	for _, n := range e.NANamespaces {
		if k := n.Cluster + "/" + n.SVM + "/" + n.Volume; n.Volume != "" && !seen[k] {
			seen[k] = true
			out = append(out, n)
		}
	}
	return out
}
