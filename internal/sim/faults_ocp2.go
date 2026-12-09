package sim

import (
	"fmt"
	"net/http"
	"regexp"
)

// OpenShift fault modes, round 2 (docs/simulation.md): the cluster's Thanos
// as sites run it, and claims made again under the same name.
const (
	// FaultOCPThanosShared: ocp-1's Thanos is a central one (ACM
	// observability): every series carries a cluster label, and the same
	// claims come again for another cluster ("ocp-other") with other values.
	// A cluster="..." matcher in the query narrows the answer.
	FaultOCPThanosShared = "ocp-thanos-shared"
	// FaultOCPThanosForbidden: the last cluster's Thanos answers 403 (a
	// token without cluster-monitoring-view).
	FaultOCPThanosForbidden = "ocp-thanos-forbidden"
	// FaultOCPThanosExported: every cluster's Thanos gives the claim's
	// namespace as exported_namespace, namespace being the kubelet
	// target's (kube-system), as a Prometheus without honor_labels does.
	FaultOCPThanosExported = "ocp-thanos-exported"
	// FaultOCPClaimReused: each Released PV past the first (every 50th)
	// keeps the claimRef of the Bound PV before it: the claim was deleted
	// and made again under the same name (reclaim policy Retain), and the
	// old PV's name sorts after the new one's.
	FaultOCPClaimReused = "ocp-claim-reused"
)

func init() {
	FaultModes = append(FaultModes, FaultOCPThanosShared, FaultOCPThanosForbidden, FaultOCPThanosExported, FaultOCPClaimReused)
}

var ocpClusterMatcher = regexp.MustCompile(`cluster="([^"]*)"`)

// ocpThanosFault2 runs before the Thanos answer of cluster idx is written:
// true when it answered; else it may rewrite res.
func (e *Estate) ocpThanosFault2(w http.ResponseWriter, r *http.Request, idx int, res *[]any) bool {
	if e.Fault(FaultOCPThanosForbidden) && idx == e.Scale.OCPClusters-1 {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return true
	}
	if e.Fault(FaultOCPThanosExported) {
		for _, it := range *res {
			m, _ := it.(map[string]any)
			l, _ := m["metric"].(map[string]string)
			if l != nil {
				l["exported_namespace"], l["namespace"] = l["namespace"], "kube-system"
			}
		}
	}
	if e.Fault(FaultOCPThanosShared) && idx == 0 {
		own := fmt.Sprintf("ocp-%d", idx+1)
		want := ""
		if m := ocpClusterMatcher.FindStringSubmatch(r.URL.Query().Get("query")); m != nil {
			want = m[1]
		}
		var out []any
		for _, cl := range []string{own, "ocp-other"} {
			if want != "" && want != cl {
				continue
			}
			for _, it := range *res {
				m, _ := it.(map[string]any)
				l, _ := m["metric"].(map[string]string)
				v, _ := m["value"].([]any)
				nl := map[string]string{"cluster": cl}
				for k, x := range l {
					nl[k] = x
				}
				nv := v
				if cl != own && len(v) == 2 {
					nv = []any{v[0], "1"}
				}
				out = append(out, map[string]any{"metric": nl, "value": nv})
			}
		}
		*res = out
	}
	return false
}

// ocpPVFault2 rewrites a PV page (items from PV index from on).
func (e *Estate) ocpPVFault2(from int, items []any) {
	if !e.Fault(FaultOCPClaimReused) {
		return
	}
	for i, it := range items {
		p := from + i
		m, _ := it.(map[string]any)
		st, _ := m["status"].(map[string]any)
		spec, _ := m["spec"].(map[string]any)
		if p == 0 || p%50 != 0 || st == nil || spec == nil || st["phase"] != "Released" {
			continue
		}
		spec["claimRef"] = map[string]any{"namespace": fmt.Sprintf("ns%03d", (p-1)%300), "name": fmt.Sprintf("data-%05d", p-1)}
	}
}
