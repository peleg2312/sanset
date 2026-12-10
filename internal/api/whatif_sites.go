package api

// What if placement inside one vCenter and site (docs/whatif.md,
// docs/sites.md). A new workload for a compute cluster goes on storage that
// cluster's vCenter already reaches: arrays, ONTAP clusters and PowerFlex
// systems its hosts see devices on, or that the cluster's hosts are zoned to.
// Storage at another site is never offered. Within that, the datastore
// clusters the hosts already mount are ranked by the storage under them.

import (
	"context"
	"fmt"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// WIScope is what placement was limited to.
type WIScope struct {
	VCenters []string `json:",omitempty"`
	Site     string   `json:",omitempty"`
	Left     int      `json:",omitempty"` // candidates left out
}

// WIDSChoice is one datastore cluster for the new workload.
type WIDSChoice struct {
	topology.WIDSCluster
	Site     string   `json:",omitempty"`
	Rank     int      `json:",omitempty"` // the best candidate rank of the storage under it
	Headroom *float64 `json:",omitempty"`
	State    string   // ok | warn | bad | nodata
	Why      string
}

// wiScope limits placement. on false: no limit (no cluster and no site).
type wiScope struct {
	on      bool
	allowed map[string]bool // "platform\x00system", platform powermax | ontap | powerflex
	site    string
	vcs     []string
	hosts   []int64
	note    string
}

// sysKey: placement platforms are named as the capacity pools name them.
func sysKey(platform, system string) string {
	if platform == "netapp" {
		platform = "ontap"
	}
	return platform + "\x00" + system
}

func (w wiScope) ok(platform, system string) bool {
	return !w.on || w.allowed[sysKey(platform, system)]
}

// placeScope works out where a new workload may go: with hosts, what their
// vCenter reaches at its site; else, with a site picked, that site's storage.
func placeScope(ctx context.Context, t *topology.Snapshot, hosts []int64, fit map[string]int, site string, arrs []string) (wiScope, error) {
	sc := wiScope{allowed: map[string]bool{}, hosts: hosts}
	maps := map[string]map[string]string{
		"powermax": t.SiteMap(ctx, topology.SiteArray), "ontap": t.SiteMap(ctx, topology.SiteONTAP), "powerflex": t.SiteMap(ctx, topology.SitePFlex)}
	siteOf := func(key string) string {
		p, s, _ := strings.Cut(key, "\x00")
		return maps[p][s]
	}
	if len(hosts) > 0 {
		scope, err := t.WIScope(ctx, hosts)
		if err != nil {
			return sc, err
		}
		reach, err := t.WIReach(ctx, scope.VCenters, hosts)
		if err != nil {
			return sc, err
		}
		sc.on, sc.vcs, sc.site = true, scope.VCenters, scope.Site
		for _, r := range reach {
			sc.allowed[sysKey(r.Platform, r.System)] = true
		}
		for _, a := range arrs { // zoned to the cluster, even with no device seen yet
			if fit[a+"\x00A"]+fit[a+"\x00B"] > 0 {
				sc.allowed[sysKey("powermax", a)] = true
			}
		}
		if sc.site != "" {
			for k := range sc.allowed {
				if s := siteOf(k); s != "" && s != sc.site {
					delete(sc.allowed, k)
				}
			}
		}
		if len(sc.allowed) == 0 {
			// The vCenter reaches no polled storage: fall back to its site.
			sc.note = fmt.Sprintf("The hosts of %s see no device on polled storage yet", strings.Join(sc.vcs, ", "))
			if sc.site == "" {
				sc.on = false
				sc.note += ": every array is listed."
				return sc, nil
			}
			sc.note += ": every array at site " + sc.site + " is listed."
			for p, m := range maps {
				for s, at := range m {
					if at == sc.site {
						sc.allowed[sysKey(p, s)] = true
					}
				}
			}
		}
		return sc, nil
	}
	if site != "" {
		sc.on, sc.site = true, site
		for p, m := range maps {
			for s, at := range m {
				if at == site {
					sc.allowed[sysKey(p, s)] = true
				}
			}
		}
	}
	return sc, nil
}

// placeDS ranks the datastore clusters the cluster's hosts mount by the
// best placement candidate under each.
func placeDS(ctx context.Context, t *topology.Snapshot, sc wiScope, cands []WICandidate) ([]WIDSChoice, error) {
	if len(sc.hosts) == 0 || len(sc.vcs) == 0 {
		return nil, nil
	}
	dss, err := t.WIDSClusters(ctx, sc.vcs, sc.hosts)
	if err != nil {
		return nil, err
	}
	best := map[string]WICandidate{}
	for _, c := range cands {
		k := sysKey(c.Platform, c.System)
		if b, ok := best[k]; !ok || c.Rank < b.Rank {
			best[k] = c
		}
	}
	vcSite := t.SiteMap(ctx, topology.SiteVCenter)
	out := make([]WIDSChoice, 0, len(dss))
	for _, d := range dss {
		x := WIDSChoice{WIDSCluster: d, Site: vcSite[d.VC], State: "nodata"}
		var c *WICandidate
		for _, s := range d.Systems {
			p, n, _ := strings.Cut(s, "\x00")
			if b, ok := best[sysKey(p, n)]; ok && (c == nil || b.Rank < c.Rank) {
				b := b
				c = &b
			}
		}
		switch {
		case c != nil && c.State != "nodata":
			x.Rank, x.State, x.Why = c.Rank, c.State, c.Why
			h := c.Headroom
			x.Headroom = &h
		case len(d.Systems) == 0:
			x.Why = "its devices are on storage SANset does not poll"
		default:
			x.Why = "no capacity or busy numbers for the storage under it"
		}
		if d.Mounted < d.Datastores {
			x.Why = strings.TrimPrefix(x.Why+fmt.Sprintf("; only %s of %s datastores mounted on every host", commas(float64(d.Mounted)), commas(float64(d.Datastores))), "; ")
		}
		out = append(out, x)
	}
	rank := func(x WIDSChoice) int {
		r := 1 << 20
		if x.Rank > 0 {
			r = x.Rank
		}
		if x.Mounted < x.Datastores {
			r += 1 << 10 // a cluster every host mounts first
		}
		return r
	}
	// Stable: WIDSClusters already put fully mounted first, then by name.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && rank(out[j]) < rank(out[j-1]); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	if len(out) > 30 {
		out = out[:30]
	}
	return out, nil
}
