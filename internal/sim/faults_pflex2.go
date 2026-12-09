package sim

import (
	"fmt"
	"net/http"
	"sync"
)

// PowerFlex fault modes, second round (docs/simulation.md).
const (
	// FaultPFTokenExpiry: the gateway forgets the session after
	// pfTokenCalls calls, until the next login. As each answers it: a 3.6
	// gateway 401; a 4.x PowerFlex Manager through its ingress the HTML
	// login page with 200 (even systems) or 403 (odd systems).
	FaultPFTokenExpiry = "pflex-token-expiry"
	// FaultPFUnnamed: two volumes of pflex-01 have no name (null, and blanks).
	FaultPFUnnamed = "pflex-unnamed-volumes"
	// FaultPFDupSDCName: on pflex-01 an ESXi SDC and a Linux SDC carry the
	// same name, and volume 1 is mapped to both.
	FaultPFDupSDCName = "pflex-dup-sdc-names"
)

func init() {
	FaultModes = append(FaultModes, FaultPFTokenExpiry, FaultPFUnnamed, FaultPFDupSDCName)
}

// pfTokenCalls is how many calls a session lasts under pflex-token-expiry.
const pfTokenCalls = 6

// pfExpiring wraps a Gen1 gateway with pflex-token-expiry; nil when off.
func (e *Estate) pfExpiring(idx int, h http.Handler) http.Handler {
	if !e.Fault(FaultPFTokenExpiry) {
		return nil
	}
	var mu sync.Mutex
	used := 0
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rest/auth/login" || r.URL.Path == "/api/login" {
			mu.Lock()
			used = 0
			mu.Unlock()
			h.ServeHTTP(w, r)
			return
		}
		mu.Lock()
		used++
		stale := used > pfTokenCalls
		mu.Unlock()
		switch {
		case !stale:
			h.ServeHTTP(w, r)
		case idx%3 == 0:
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
		case idx%2 == 0:
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<!DOCTYPE html>\n<html><head><title>PowerFlex Manager</title></head><body>Sign in</body></html>\n")
		default:
			http.Error(w, `{"message":"Forbidden","httpStatusCode":403}`, http.StatusForbidden)
		}
	})
}

// pfOddVolume2 changes one volume object of the Volume list (pflex-unnamed-volumes,
// pflex-dup-sdc-names); n is its index.
func (e *Estate) pfOddVolume2(idx, n int, m map[string]any) {
	if idx != 0 {
		return
	}
	if e.Fault(FaultPFUnnamed) {
		switch n {
		case 2:
			m["name"] = nil
		case 4:
			m["name"] = "  "
		}
	}
	if e.Fault(FaultPFDupSDCName) && n == 1 {
		maps, _ := m["mappedSdcInfo"].([]any)
		m["mappedSdcInfo"] = append(maps, map[string]any{"sdcId": fmt.Sprintf("sdc%04x%08x", idx, 0), "sdcIp": fmt.Sprintf("10.2.%d.1", idx)})
	}
}

// pfOddSDCs2 changes the SDC list (pflex-dup-sdc-names): SDC 0 becomes an
// ESXi SDC with SDC 1's name.
func (e *Estate) pfOddSDCs2(idx int, list []any) {
	if idx != 0 || !e.Fault(FaultPFDupSDCName) || len(list) < 2 {
		return
	}
	a, _ := list[0].(map[string]any)
	b, _ := list[1].(map[string]any)
	if a != nil && b != nil {
		a["name"], a["osType"] = b["name"], "Esx"
	}
}
