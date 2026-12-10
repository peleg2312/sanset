package sim

import (
	"fmt"
	"net/http"
	"strings"
)

// Front-end port fault modes (site bug 2026-12-09: "powermax not show
// frontend ports and also netapp"): port lists in the shapes a real
// Unisphere 10.x and a site's own Harvest serve.
const (
	// FaultUniPortsShape: unisphere-1's /systems/{id}/ports items have no
	// "id" (director_id + numeric port_id), the WWPN as wwn_port_name, and
	// the list sits next to a null warnings field.
	FaultUniPortsShape = "unisphere-ports-shape"
	// FaultUniPortsClassic: unisphere-1 has no enhanced ports object (404);
	// the ports are only in the classic sloprovisioning API (list of
	// symmetrixPortKey, then one symmetrixPort per port).
	FaultUniPortsClassic = "unisphere-ports-classic"
	// FaultONTAPNoLIFTemplate: ntap-01's Harvest is the site's own: no
	// fc_lif_labels (SANset's template not installed), only the default
	// RestPerf FcpLif series (fcp_lif_total_ops{svm,lif,node,port}); ntap-02
	// serves fc_lif_labels with vserver and port_address in place of svm and wwpn.
	FaultONTAPNoLIFTemplate = "ontap-no-lif-template"
)

func init() {
	FaultModes = append(FaultModes, FaultUniPortsShape, FaultUniPortsClassic, FaultONTAPNoLIFTemplate)
}

// simPortID is the id of an array's p-th front-end port.
func simPortID(p int) (dir string, port int) { return fmt.Sprintf("FA-%dD", p/2+1), p%2 + 4 }

// uniPortsFault answers /systems/{id}/ports for the port modes on server
// idx; it reports whether it answered.
func (e *Estate) uniPortsFault(w http.ResponseWriter, r *http.Request, idx int, byID map[string]int) bool {
	if idx != 0 {
		return false
	}
	a, ok := byID[r.PathValue("id")]
	switch {
	case !ok:
		return false
	case e.Fault(FaultUniPortsClassic):
		http.Error(w, `{"message":"Not Found (sansim unisphere-ports-classic)"}`, http.StatusNotFound)
		return true
	case e.Fault(FaultUniPortsShape):
		var list []any
		for p, wwpn := range e.FEPorts[a] {
			dir, port := simPortID(p)
			list = append(list, map[string]any{"director_id": dir, "port_id": port, "type": "FibreChannel", "wwn_port_name": strings.ToUpper(wwpn)})
		}
		list = append(list, map[string]any{"director_id": "SE-1E", "port_id": 0, "type": "GigE", "identifier": "iqn.1992-04.com.emc:600009700bcbb7"})
		writeJSON(w, map[string]any{"count": len(list), "warnings": nil, "ports": list})
		return true
	}
	return false
}

// uniPortsClassicRoutes serves the classic port list and port details
// (for every mode; a real Unisphere has them too).
func (e *Estate) uniPortsClassicRoutes(mux *http.ServeMux, byID map[string]int) {
	mux.HandleFunc("GET /univmax/restapi/101/sloprovisioning/symmetrix/{id}/port", func(w http.ResponseWriter, r *http.Request) {
		a, ok := byID[r.PathValue("id")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		var keys []any
		for p := range e.FEPorts[a] {
			dir, port := simPortID(p)
			keys = append(keys, map[string]string{"directorId": dir, "portId": fmt.Sprint(port)})
		}
		keys = append(keys, map[string]string{"directorId": "DF-1C", "portId": "2"}, map[string]string{"directorId": "RF-3E", "portId": "8"})
		writeJSON(w, map[string]any{"symmetrixPortKey": keys})
	})
	// Port details: Unisphere 10.x serves them under /system only (PyU4V
	// 10.5 get_director_port); the sloprovisioning path is 9.x and answers
	// 404 here, as on the site (2026-12-10: OR ports without WWPN).
	mux.HandleFunc("GET /univmax/restapi/101/sloprovisioning/symmetrix/{id}/director/{dir}/port/{port}", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"HTTP 404 Not Found"}`, http.StatusNotFound)
	})
	mux.HandleFunc("GET /univmax/restapi/101/system/symmetrix/{id}/director/{dir}/port/{port}", func(w http.ResponseWriter, r *http.Request) {
		a, ok := byID[r.PathValue("id")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		for p, wwpn := range e.FEPorts[a] {
			dir, port := simPortID(p)
			if dir == r.PathValue("dir") && fmt.Sprint(port) == r.PathValue("port") {
				writeJSON(w, map[string]any{"symmetrixPort": map[string]any{
					"symmetrixPortKey": map[string]string{"directorId": dir, "portId": fmt.Sprint(port)},
					"identifier":       strings.ReplaceAll(wwpn, ":", ""), "type": "FibreChannel", "port_status": "ON"}})
				return
			}
		}
		http.Error(w, `{"message":"port not found"}`, http.StatusNotFound)
	})
}

// ontapLIFFaultBody rewrites cluster idx's static exposition for
// ontap-no-lif-template: ntap-01 loses fc_lif_labels and gains Harvest's
// default fcp_lif perf series; ntap-02's fc_lif_labels name the SVM vserver
// and the WWPN port_address.
func (e *Estate) ontapLIFFaultBody(idx int, body []byte) []byte {
	if !e.Fault(FaultONTAPNoLIFTemplate) || idx > 1 {
		return body
	}
	var out strings.Builder
	for _, line := range strings.SplitAfter(string(body), "\n") {
		if !strings.HasPrefix(line, "fc_lif_labels{") {
			out.WriteString(line)
			continue
		}
		if idx == 1 {
			line = strings.Replace(line, `svm="`, `vserver="`, 1)
			out.WriteString(strings.Replace(line, `wwpn="`, `port_address="`, 1))
			continue
		}
		// fc_lif_labels{cluster,datacenter,home_node,home_port,lif,state,svm,wwpn}
		l := map[string]string{}
		inner := line[strings.Index(line, "{")+1 : strings.LastIndex(line, "}")]
		for _, kv := range strings.Split(inner, ",") {
			k, v, _ := strings.Cut(kv, "=")
			l[k] = strings.Trim(v, `"`)
		}
		fmt.Fprintf(&out, "fcp_lif_total_ops{cluster=%q,datacenter=%q,lif=%q,node=%q,port=%q,svm=%q} %d\n",
			l["cluster"], l["datacenter"], l["lif"], l["home_node"], l["home_port"], l["svm"], 1000+fnvIdx(l["lif"], 1000))
	}
	return []byte(out.String())
}
