package sim

import (
	"encoding/json"
	"fmt"
	"strings"
)

// FaultMDSFCAlias: every zone is made of fcalias members (one fcalias per
// pWWN, smart-zoning style), and "show zoneset active" lists only the alias
// names, not their pWWNs (JSON and text). "show fcalias" prints each alias
// with its pWWN. SANset must find every zoned HBA as without the fault.
const FaultMDSFCAlias = "mds-fcalias"

func init() { FaultModes = append(FaultModes, FaultMDSFCAlias) }

func fcaliasName(w string) string { return "FA_" + strings.ReplaceAll(w, ":", "") }

// mdsFCAliasZoneset rewrites the zoneset JSON: each pwwn member becomes an
// fcalias row naming its alias. The shared body is copied first.
func (e *Estate) mdsFCAliasZoneset(body any) any {
	if !e.Fault(FaultMDSFCAlias) {
		return body
	}
	var cp any
	b, _ := json.Marshal(body)
	_ = json.Unmarshal(b, &cp)
	planted := false
	for _, zs := range rows(cp, "zoneset_name") {
		for _, z := range rows(zs, "zone_name") {
			for _, m := range rows(z, "type") {
				if sv(m, "type") != "pwwn" {
					continue
				}
				w := sv(m, "wwn")
				for k := range m {
					delete(m, k)
				}
				m["type"], m["fcalias_name"], m["fcalias_vsan_id"] = "fcalias", fcaliasName(w), sv(z, "zone_vsan_id")
				// Smart zoning roles (dev_type: check on site); one array
				// port in the first zone is left without one (a planted mistake).
				if role := simRole(w); role == "target" && !planted {
					planted = true
				} else {
					m["dev_type"] = role
				}
			}
		}
	}
	return cp
}

// simRole is a member's smart-zoning role: array ports (PowerMax 50:00:09:7x,
// NetApp ..:00:a0:98:..) target, the rest init.
func simRole(w string) string {
	if strings.HasPrefix(w, "50:") || strings.Contains(w, ":00:a0:98:") {
		return "target"
	}
	return "init"
}

// mdsFCAliasText prints "show fcalias" from the plain zoneset (ok false
// without the fault, as a switch whose fcaliases SANset never asks for).
func (e *Estate) mdsFCAliasText(cmd string, zoneset any) (string, bool) {
	if strings.TrimSpace(cmd) != "show fcalias" || !e.Fault(FaultMDSFCAlias) {
		return "", false
	}
	var b strings.Builder
	seen := map[string]bool{}
	for _, zs := range rows(zoneset, "zoneset_name") {
		for _, z := range rows(zs, "zone_name") {
			for _, m := range rows(z, "type") {
				w, vs := sv(m, "wwn"), sv(z, "zone_vsan_id")
				if sv(m, "type") != "pwwn" || seen[vs+w] {
					continue
				}
				seen[vs+w] = true
				fmt.Fprintf(&b, "fcalias name %s vsan %s\n  pwwn %s\n\n", fcaliasName(w), vs, w)
			}
		}
	}
	// Two planted mistakes: an fcalias no zone uses (its pWWN logs in
	// nowhere) and an empty one.
	vs := "10"
	for _, zs := range rows(zoneset, "zoneset_name") {
		for _, z := range rows(zs, "zone_name") {
			vs = sv(z, "zone_vsan_id")
			break
		}
		break
	}
	fmt.Fprintf(&b, "fcalias name FA_LEFTOVER vsan %s\n  pwwn 21:00:00:24:ff:99:99:99\n\nfcalias name FA_EMPTY vsan %s\n\n", vs, vs)
	return b.String(), true
}
