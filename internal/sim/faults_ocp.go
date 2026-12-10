package sim

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// OpenShift fault modes (docs/simulation.md): answers a real API server or
// a hand-written PV gives and the tidy fake does not.
const (
	// FaultOCPQuantities: PV sizes in the other forms the API server keeps
	// as given: plain bytes, a decimal exponent ("1073741824e2"), lower-case
	// kilo ("1099511627.776k"), and one PV per cluster with "N/A".
	FaultOCPQuantities = "ocp-quantities"
	// FaultOCPContinueExpired: every continue token the fake hands out has
	// expired by the time it comes back (410 Gone, as after an etcd
	// compaction); the 410 Status carries a fresh token that works.
	FaultOCPContinueExpired = "ocp-continue-expired"
	// FaultOCPContinueIgnored: the last cluster's lists ignore the continue
	// parameter (a proxy dropping it): every call answers the first page.
	FaultOCPContinueIgnored = "ocp-continue-ignored"
	// FaultOCPPodsForbidden: the first cluster answers 403 to the pod list
	// (an account allowed to read PVs only).
	FaultOCPPodsForbidden = "ocp-pods-forbidden"
	// FaultOCPFCWWID: every ninth PowerMax PV is a static FC PV whose WWID
	// is written as admins copy it ("scsi-3...", "wwn-0x...", "naa.",
	// "0x", upper case, colons); one per cluster is unreadable ("TBD").
	FaultOCPFCWWID = "ocp-fc-wwid"
	// FaultOCPThanosNaN: the first cluster's Thanos answers "NaN" and
	// "+Inf" for some claims.
	FaultOCPThanosNaN = "ocp-thanos-nan"
)

func init() {
	FaultModes = append(FaultModes, FaultOCPQuantities, FaultOCPContinueExpired, FaultOCPContinueIgnored,
		FaultOCPPodsForbidden, FaultOCPFCWWID, FaultOCPThanosNaN)
}

// ocpListFault runs before an OpenShift list handler: true when it answered.
// It may rewrite the request's continue parameter for the handler.
func (e *Estate) ocpListFault(w http.ResponseWriter, r *http.Request, idx int) bool {
	if e.ocpClusterFault(w, r, idx) {
		return true
	}
	if e.Fault(FaultOCPPodsForbidden) && idx == 0 && r.URL.Path == "/api/v1/pods" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","metadata":{},"status":"Failure","message":"pods is forbidden: User \"system:serviceaccount:sanset:sanset-reader\" cannot list resource \"pods\" in API group \"\" at the cluster scope","reason":"Forbidden","details":{"kind":"pods"},"code":403}`)
		return true
	}
	q := r.URL.Query()
	cont := q.Get("continue")
	if e.Fault(FaultOCPContinueIgnored) && idx == e.Scale.OCPClusters-1 && cont != "" {
		q.Del("continue")
		r.URL.RawQuery = q.Encode()
		return false
	}
	if e.Fault(FaultOCPContinueExpired) && cont != "" {
		if fresh, ok := strings.CutSuffix(cont, "!"); ok {
			q.Set("continue", fresh)
			r.URL.RawQuery = q.Encode()
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusGone)
		fmt.Fprintf(w, `{"kind":"Status","apiVersion":"v1","metadata":{"continue":%q},"status":"Failure","message":"The provided continue parameter is too old to display a consistent list result. You can start a new list without the continue parameter, or use the continue token in this response to retrieve the remainder of the results. Continuing with the provided token results in an inconsistent list - objects that were created, modified, or deleted between the time the first chunk was returned and now may show up in the list.","reason":"Expired","code":410}`, cont+"!")
		return true
	}
	return false
}

// ocpPVFault rewrites a PV page (items from PV index from on) of cluster idx.
func (e *Estate) ocpPVFault(idx, from int, items []any) {
	for i, it := range items {
		p := from + i
		m, _ := it.(map[string]any)
		spec, _ := m["spec"].(map[string]any)
		if spec == nil {
			continue
		}
		e.ocpHandleFault(idx, p, m)
		if e.Fault(FaultOCPQuantities) {
			cp, _ := spec["capacity"].(map[string]any)
			z := pvcSize(p)
			switch {
			case p == 2:
				cp["storage"] = "N/A"
			case p%3 == 0:
				cp["storage"] = fmt.Sprintf("%.0f", z.bytes)
			case p%3 == 1:
				cp["storage"] = fmt.Sprintf("%.0fe2", z.bytes/100)
			default:
				cp["storage"] = strconv.FormatFloat(z.bytes/1000, 'f', -1, 64) + "k"
			}
		}
		if e.Fault(FaultOCPFCWWID) && ocpBackend(p) == "pmax" && p%9 == 2 && e.ocpDev[idx][p] != nil {
			spec["fc"] = map[string]any{"wwids": []string{ocpWWIDForm(e.ocpDev[idx][p].NAA, p)}, "lun": 0}
			delete(spec, "csi")
		}
	}
}

// ocpWWIDForm writes naa ("naa.6000...") the way PV p's admin did.
func ocpWWIDForm(naa string, p int) string {
	id := strings.TrimPrefix(naa, "naa.")
	switch (p / 9) % 7 {
	case 0:
		return "3" + id
	case 1:
		return "scsi-3" + id
	case 2:
		return "wwn-0x" + id
	case 3:
		return naa
	case 4:
		return "0x" + strings.ToUpper(id)
	case 5:
		var b strings.Builder
		for i := 0; i < len(id); i += 2 {
			if i > 0 {
				b.WriteByte(':')
			}
			b.WriteString(id[i:min(i+2, len(id))])
		}
		return b.String()
	}
	return "TBD"
}

// ocpThanosFault spoils some values of the first cluster's Thanos answer.
func (e *Estate) ocpThanosFault(idx int, res []any) {
	if !e.Fault(FaultOCPThanosNaN) || idx != 0 {
		return
	}
	for i, it := range res {
		m, _ := it.(map[string]any)
		v, _ := m["value"].([]any)
		if len(v) == 2 && i%7 == 3 {
			v[1] = []string{"NaN", "+Inf"}[i/7%2]
		}
	}
}
