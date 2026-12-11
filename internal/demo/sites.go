package demo

import (
	"fmt"
	"strings"

	"github.com/peleg2312/sanset/internal/config"
)

// Sites are the demo's data centers (docs/sites.md): maof holds the
// production, VDI and SAP vCenters, fn the database, general, web and DMZ
// ones, dr the one DR vCenter. Each site's clusters use only its own arrays;
// OpenShift and PowerFlex are set by name. Switches, UCS domains and the
// ONTAP cluster get their site from the hosts that use them. Each site has
// its own fabrics A and B (Gilad): switches 01-03 of each fabric at maof,
// 04-05 at fn, 06 at dr (siteSwitches).
var Sites = []config.Site{
	{Name: "maof", Match: []string{"vcsa-prod-*", "vcsa-vdi-*", "vcsa-sap-*", "ocp-prod-*", "pflex-dc1", "mds-?-01", "mds-?-02", "mds-?-03"}},
	{Name: "fn", Match: []string{"vcsa-db-*", "vcsa-gen-*", "vcsa-web-*", "vcsa-dmz-*", "ocp-dev-*", "pflex-dc2", "mds-?-04", "mds-?-05"}},
	{Name: "dr", Match: []string{"vcsa-dr-*", "ocp-edge-*", "mds-?-06"}},
}

// siteArrays are the array indexes (of 24) at each site, in the order
// Sites lists them. OpenShift uses arrays 16-23 two by two from the end
// (ocp.go): prod-01 and prod-02 at maof, dev-01 at fn, edge-01 at dr.
var siteArrays = [][]int{
	{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 20, 21, 22, 23},
	{10, 11, 12, 13, 14, 15, 18, 19},
	{16, 17},
}

// vcSite is the site index of a vCenter name (vcName).
func vcSite(vc string) int {
	r := config.Config{Sites: Sites}
	n := r.SiteRules().Match(vc)
	for i, s := range Sites {
		if s.Name == n {
			return i
		}
	}
	return 0
}

// arrayFor is the array of cluster number c in vCenter vc: one of its site's.
func (e *Estate) arrayFor(c int, vc string) string {
	as := siteArrays[vcSite(vc)]
	return e.Arrays[as[c%len(as)]]
}

// ArraySite is the site of a demo array id ("" = not a demo array).
func (e *Estate) ArraySite(id string) string {
	for s, as := range siteArrays {
		for _, a := range as {
			if a < len(e.Arrays) && e.Arrays[a] == id {
				return Sites[s].Name
			}
		}
	}
	return ""
}

// SiteRules are the demo's site rules for the topology build.
func SiteRules() config.SiteRules {
	c := config.Config{Sites: Sites}
	return c.SiteRules()
}

// SitesYAML is the sites list as config.yaml lines (cmd/sanset-demo).
func SitesYAML() string {
	var b strings.Builder
	b.WriteString("sites:\n")
	for _, s := range Sites {
		fmt.Fprintf(&b, "  - {name: %s, match: [%s]}\n", s.Name, `"`+strings.Join(s.Match, `", "`)+`"`)
	}
	return b.String()
}

// siteSw are the switch indexes (of 6 per fabric) at each site, in the order
// Sites lists them; the Match patterns above say the same.
var siteSw = [][]int{{0, 1, 2}, {3, 4}, {5}}

// siteSwitches are one fabric's switches at site index s.
func siteSwitches(fabric []string, s int) []string {
	var out []string
	for _, i := range siteSw[s] {
		out = append(out, fabric[i])
	}
	return out
}

// fiSwitch is the switch of one fabric that a UCS domain's FI uplinks land
// on (its F port-channel): one of the domain's site's switches, the site's
// domains in turn. The domain's vHBAs log in there too (NPV).
func (e *Estate) fiSwitch(fabric []string, dom string) string {
	ss := siteSwitches(fabric, e.fiSite[dom])
	return ss[e.fiSw[dom]%len(ss)]
}

// siteIdx is the site index of a demo array id (0 when not a demo array).
func (e *Estate) siteIdx(id string) int {
	for s, as := range siteArrays {
		for _, a := range as {
			if a < len(e.Arrays) && e.Arrays[a] == id {
				return s
			}
		}
	}
	return 0
}
