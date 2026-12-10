package sim

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
)

// FaultUCSSameNames: a second UCS Central (UCSCentral2, source "ucsc2" in
// sansim) at the other site holds one domain, and calls it "ucs-01" as the
// first Central calls its own: two sites that named their UCS domains alike.
// The domain is the first Central's sys-1002 (same vHBAs and uplinks), seen
// from the second Central. Every page and metric join that keys a UCS domain
// by its bare name must keep the two apart (docs/simulation.md).
const FaultUCSSameNames = "ucs-same-names-sites"

func init() { FaultModes = append(FaultModes, FaultUCSSameNames) }

var ucsElemRE = regexp.MustCompile(`<[A-Za-z]+ [^>]*/>`)

// UCSCentral2 is the second Central: with FaultUCSSameNames it answers only
// sys-1002, named "ucs-01"; without the fault it answers the same as UCSCentral.
func (e *Estate) UCSCentral2() http.Handler {
	base := e.UCSCentral()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !e.Fault(FaultUCSSameNames) {
			base.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		base.ServeHTTP(rec, r)
		for k, v := range rec.Header() {
			if k != "Content-Length" {
				w.Header()[k] = v
			}
		}
		w.WriteHeader(rec.Code)
		out := ucsElemRE.ReplaceAllStringFunc(rec.Body.String(), func(el string) string {
			switch {
			case strings.HasPrefix(el, "<computeSystem "):
				if !strings.Contains(el, `dn="compute/sys-1002"`) {
					return ""
				}
				return strings.Replace(el, `name="ucs-02"`, `name="ucs-01"`, 1)
			case strings.Contains(el, `dn="compute/sys-`) && !strings.Contains(el, `dn="compute/sys-1002/`):
				return ""
			}
			return el
		})
		w.Write([]byte(out))
	})
}
