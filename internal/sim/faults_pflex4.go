package sim

import (
	"net/http"
	"regexp"
)

// FaultPFOldPaths: the gateway lacks the /api/types/<Type>/instances lists
// SANset asks first, each answering the way a missing path does somewhere:
// Sdc 303 with no Location, Sds an HTML page (200), Device 400 "no route
// handled" (3.x), StoragePool 404, Volume 501, ProtectionDomain 405, and the
// bulk statistics query 405. The same objects are served through
// /api/instances/<Type>::<id>/relationships/<Type> (goscaleio's other way) and
// the per-type statistics query.
const FaultPFOldPaths = "pflex-old-paths"

func init() { FaultModes = append(FaultModes, FaultPFOldPaths) }

var pfRelRe = regexp.MustCompile(`^/api/instances/[A-Za-z]+::[^/]+/relationships/(Sdc|Sds|Device|Volume|StoragePool|ProtectionDomain)$`)

func (e *Estate) pfPaths(inner http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !e.Fault(FaultPFOldPaths) {
			inner.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodGet {
			if m := pfRelRe.FindStringSubmatch(r.URL.Path); m != nil {
				r2 := r.Clone(r.Context())
				r2.URL.Path = "/api/types/" + m[1] + "/instances"
				inner.ServeHTTP(w, r2)
				return
			}
			switch r.URL.Path {
			case "/api/types/Sdc/instances":
				w.WriteHeader(http.StatusSeeOther)
				return
			case "/api/types/Sds/instances":
				w.Header().Set("Content-Type", "text/html")
				w.Write([]byte("<!DOCTYPE html><html><body>PowerFlex</body></html>"))
				return
			case "/api/types/Device/instances":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				w.Write([]byte(`{"message":"no route handled","httpStatusCode":400,"errorCode":0}`))
				return
			case "/api/types/StoragePool/instances":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				w.Write([]byte(`{"message":"Not found","httpStatusCode":404,"errorCode":0}`))
				return
			case "/api/types/Volume/instances":
				w.WriteHeader(http.StatusNotImplemented)
				return
			case "/api/types/ProtectionDomain/instances":
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
		}
		if r.Method == http.MethodPost && r.URL.Path == "/api/instances/querySelectedStatistics" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		inner.ServeHTTP(w, r)
	})
}
