package fingerprint

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"
)

// Paths the collector (and the demo's fake collector) serve to the api.
const (
	ReportPath = "/fingerprints.json"
	ObjectPath = "/fingerprints/object"
)

// ServeHTTP answers ReportPath (the last report; 503 before the first
// run) and ObjectPath?kind=&system=&id=&near= (one object's detail; 404
// when unknown).
func (e *Engine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case ReportPath:
		rep := e.Report()
		if rep == nil {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusServiceUnavailable)
			json.NewEncoder(w).Encode(map[string]string{"Error": "workload fingerprints not computed yet (the first run comes within an hour of the collector's start)"})
			return
		}
		etag := `"` + strconv.FormatInt(rep.At.Unix(), 10) + `"`
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		json.NewEncoder(w).Encode(rep)
	case ObjectPath:
		q := r.URL.Query()
		near, _ := strconv.Atoi(q.Get("near"))
		if near <= 0 || near > 50 {
			near = 10
		}
		d, ok := e.Detail(Key{q.Get("kind"), q.Get("system"), q.Get("id")}, near)
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"Error": "no fingerprint for this object (unknown, or no I/O numbers)"})
			return
		}
		json.NewEncoder(w).Encode(d)
	default:
		http.NotFound(w, r)
	}
}

// Age of the last report.
func (e *Engine) Age(now time.Time) time.Duration {
	if rep := e.Report(); rep != nil {
		return now.Sub(rep.At)
	}
	return -1
}
