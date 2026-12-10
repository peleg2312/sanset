package sim

import (
	"fmt"
	"net/http"
	"strings"
)

// Real-site modes of 2026-12-10 (Unisphere 10.0 to 10.3): paths a release
// does not have answer 303, replication answers 500, select fields are refused.
const (
	// FaultUni303Paths: unisphere-1's first array answers 303 with no
	// Location ("Couldn't find resource for full path") for the enhanced
	// /systems/{id}/ports and the classic sloprovisioning .../port list;
	// its ports are only readable through system/.../director and
	// director/{dir}/port (PyU4V 10.5 get_director_list/get_director_port_list).
	FaultUni303Paths = "unisphere-303-paths"
	// FaultUniRepl500: on unisphere-1's first array the replication rdf_group
	// list, the replication storagegroup list and each storage group's detail
	// answer 500; the sloprovisioning storage group list, the group's
	// snapshot list and its rdf_group list answer.
	FaultUniRepl500 = "unisphere-repl-500"
	// FaultUniRepl500All: every replication call of that array answers 500.
	FaultUniRepl500All = "unisphere-repl-500-all"
	// FaultUniSelect400: unisphere-1 refuses the optional select fields of
	// the storage-group list (names unreducible_data_gb), the ports list
	// (names port_wwn) and the volume list (names effective_used_capacity_gb)
	// with 400.
	FaultUniSelect400 = "unisphere-select-400"
	// FaultUniSelect400Plain: the same, with a 400 that names no field.
	FaultUniSelect400Plain = "unisphere-select-400-plain"
)

func init() {
	FaultModes = append(FaultModes, FaultUni303Paths, FaultUniRepl500, FaultUniRepl500All, FaultUniSelect400, FaultUniSelect400Plain)
}

// Unisphere serves the arrays assigned to server idx (array i -> server i % n).
func (e *Estate) unisphereFaults(idx int) http.Handler {
	h := e.unisphereBase(idx)
	if idx == 0 && e.Fault(FaultUniClassicOnly) { // faults_uniclassic.go
		return e.uniClassicOnly(h)
	}
	if idx != 0 || !(e.Fault(FaultUni303Paths) || e.Fault(FaultUniRepl500) || e.Fault(FaultUniRepl500All) ||
		e.Fault(FaultUniSelect400) || e.Fault(FaultUniSelect400Plain)) {
		return h
	}
	var first string
	var a0 int
	for a := range e.ArrayIDs {
		if a%e.Scale.Unispheres == idx {
			first, a0 = e.ArrayIDs[a], a
			break
		}
	}
	if first == "" {
		return h
	}
	sys := "/univmax/restapi/101/system/symmetrix/" + first
	slo := "/univmax/restapi/101/sloprovisioning/symmetrix/" + first
	rep := "/univmax/restapi/101/replication/symmetrix/" + first
	enh := "/univmax/rest/v1/systems/" + first
	jsonErr := func(w http.ResponseWriter, code int, msg string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		fmt.Fprintf(w, `{"message":%q,"httpStatusCode":%d,"errorCode":%d}`, msg, code, code)
	}
	refuse := func(w http.ResponseWriter, named string) {
		msg := "Invalid select parameter (sansim unisphere-select-400)"
		if e.Fault(FaultUniSelect400) {
			msg = "The attribute " + named + " is not a valid select attribute (sansim unisphere-select-400)"
		}
		jsonErr(w, http.StatusBadRequest, msg)
	}
	sel400 := e.Fault(FaultUniSelect400) || e.Fault(FaultUniSelect400Plain)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		sel := r.URL.Query().Get("select")
		if e.Fault(FaultUni303Paths) {
			switch {
			case p == enh+"/ports" || p == slo+"/port":
				// Unisphere's own answer for a path the release does not have.
				w.WriteHeader(http.StatusSeeOther)
				w.Write([]byte("Couldn't find resource for full path: " + p))
				return
			case p == sys+"/director":
				var ds []string
				for pt := range e.FEPorts[a0] {
					d, _ := simPortID(pt)
					if len(ds) == 0 || ds[len(ds)-1] != d {
						ds = append(ds, d)
					}
				}
				writeJSON(w, map[string]any{"directorId": append(ds, "DF-1C", "RF-3E")})
				return
			case strings.HasPrefix(p, sys+"/director/") && strings.HasSuffix(p, "/port") && strings.Count(p, "/") == strings.Count(sys, "/")+3:
				dir := strings.Split(strings.TrimPrefix(p, sys+"/director/"), "/")[0]
				var keys []any
				for pt := range e.FEPorts[a0] {
					if d, port := simPortID(pt); d == dir {
						keys = append(keys, map[string]string{"directorId": d, "portId": fmt.Sprint(port)})
					}
				}
				writeJSON(w, map[string]any{"symmetrixPortKey": keys})
				return
			}
		}
		if e.Fault(FaultUniRepl500All) && strings.HasPrefix(p, rep) {
			jsonErr(w, http.StatusInternalServerError, "Internal error (sansim unisphere-repl-500-all)")
			return
		}
		if e.Fault(FaultUniRepl500) {
			switch {
			case p == rep+"/rdf_group", p == rep+"/storagegroup":
				jsonErr(w, http.StatusInternalServerError, "Internal error (sansim unisphere-repl-500)")
				return
			case p == slo+"/storagegroup":
				writeJSON(w, map[string]any{"storageGroupId": sortedKeys(e.SGs[a0])})
				return
			case strings.HasPrefix(p, rep+"/storagegroup/"):
				rest := strings.TrimPrefix(p, rep+"/storagegroup/")
				sg, tail, _ := strings.Cut(rest, "/")
				switch tail {
				case "":
					jsonErr(w, http.StatusInternalServerError, "Internal error (sansim unisphere-repl-500)")
					return
				case "snapshot":
					names := []string{}
					for i := 0; i < e.snapCount(a0, sg); i++ {
						names = append(names, fmt.Sprintf("snap_%03d", i))
					}
					writeJSON(w, map[string]any{"name": names})
					return
				}
			}
		}
		if sel400 {
			switch {
			case p == enh+"/storage-groups" && strings.Contains(sel, "unreducible_data_gb"):
				refuse(w, "unreducible_data_gb")
				return
			case p == enh+"/ports" && strings.Contains(sel, "port_wwn"):
				refuse(w, "port_wwn")
				return
			case p == enh+"/volumes" && strings.Contains(sel, "effective_used_capacity_gb"):
				refuse(w, "effective_used_capacity_gb")
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}
