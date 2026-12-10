package sim

import (
	"encoding/json"
	"net/http"
	"net/url"
)

// Aria sweep 2026-12-10: reads that exist only on some releases.
const (
	// FaultAriaListNoGet: GET /resources answers 303 with no Location (a
	// release without it); POST /resources/query answers the list.
	FaultAriaListNoGet = "aria-list-no-get"
	// FaultAriaListHTML: GET /resources answers 200 with an HTML page (a load
	// balancer's login page); POST /resources/query answers the list.
	FaultAriaListHTML = "aria-list-html"
	// FaultAriaNoVersion: GET /versions/current is not there (404).
	FaultAriaNoVersion = "aria-no-version"
)

func init() {
	FaultModes = append(FaultModes, FaultAriaListNoGet, FaultAriaListHTML, FaultAriaNoVersion)
}

// ariaListGetRefused answers the GET list the way the fault says.
func (e *Estate) ariaListGetRefused(w http.ResponseWriter, _ *http.Request) bool {
	switch {
	case e.Fault(FaultAriaListNoGet):
		w.WriteHeader(http.StatusSeeOther)
		return true
	case e.Fault(FaultAriaListHTML):
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html><body>Please sign in</body></html>"))
		return true
	}
	return false
}

// ariaListPost serves POST /resources/query by the GET handler: the kinds in
// the body become the query. Paging stays in the query string, as Aria's.
func (e *Estate) ariaListPost(w http.ResponseWriter, r *http.Request, list http.HandlerFunc) {
	var b struct {
		ResourceKind []string `json:"resourceKind"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	q := url.Values(r.URL.Query())
	if len(b.ResourceKind) > 0 {
		q.Set("resourceKind", b.ResourceKind[0])
	}
	r2 := r.Clone(r.Context())
	r2.URL.RawQuery = q.Encode()
	list(w, r2)
}

// ariaVersion serves GET /versions/current.
func (e *Estate) ariaVersion(w http.ResponseWriter, _ *http.Request) {
	if e.Fault(FaultAriaNoVersion) {
		http.NotFound(w, nil)
		return
	}
	writeJSON(w, map[string]any{"releaseName": "8.12.1", "major": 8, "minor": 12, "minorMinor": 1, "buildNumber": 22000000})
}
