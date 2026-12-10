package api

// The report with a site picked (docs/sites.md): every input is narrowed to the site before the sections
// are built, so the counts, the headline and the problem count are the site's, not the estate's. The
// generic site filter only cut table rows, and left "36 weak optics" and "12 pools filling" estate-wide.

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// reportSiteChanges is how many changes are read to count a site's own (the estate's page asks reportTop).
const reportSiteChanges = 20000

// atSiteName says whether a value (an array, switch, "vc/vm" key) may stay at site: it names that site, or
// nothing known (as the generic filter does).
func atSiteName(v, site string, names map[string]string) bool {
	at := siteOfName(v, names)
	return at == "" || at == site
}

// reportAtSite narrows in to site. The caches' answers are shared: every cut is a copy.
func reportAtSite(ctx context.Context, t *topology.Snapshot, in *reportIn, site string, f *freshnessResp) {
	names := nameSitesCtx(ctx, t)
	here := func(v string) bool { return atSiteName(v, site, names) }
	if in.fresh != nil && f != nil {
		in.fresh = f
	}
	if in.est != nil {
		in.est = estateAt(ctx, t, in.est, site)
	}
	if in.peaks != nil {
		c := *in.peaks
		c.Groups = slices.DeleteFunc(slices.Clone(c.Groups), func(p slowPeak) bool { return !here(p.Key) })
		c.VMs = slices.DeleteFunc(slices.Clone(c.VMs), func(p slowPeak) bool { return !here(p.Key) })
		in.peaks = &c
	}
	if in.cong != nil {
		c := *in.cong
		c.Ports = slices.DeleteFunc(slices.Clone(c.Ports), func(p CongestedPort) bool { return !here(p.Switch) })
		c.Culprits, c.Victims, c.Spreading = 0, 0, 0
		for _, p := range c.Ports {
			switch p.Role {
			case "culprit":
				c.Culprits++
			case "victim":
				c.Victims++
			default:
				c.Spreading++
			}
		}
		in.cong = &c
	}
	if in.optics != nil {
		in.optics = opticsAtSite(in.optics, t.SiteMap(ctx, topology.SiteSwitch), site)
	}
	if in.sh != nil {
		c := *in.sh
		c.Switches = slices.DeleteFunc(slices.Clone(c.Switches), func(s SwitchHealth) bool { return !here(s.Switch) })
		c.Fail, c.Warn, c.Pass, c.Unread, c.FailChecks, c.WarnChecks = 0, 0, 0, 0, 0, 0
		for _, s := range c.Switches {
			switch s.State {
			case "fail":
				c.Fail++
			case "warn":
				c.Warn++
			case "pass":
				c.Pass++
			default:
				c.Unread++
			}
			for _, k := range s.Checks {
				switch k.State {
				case "fail":
					c.FailChecks++
				case "warn":
					c.WarnChecks++
				}
			}
		}
		in.sh = &c
	}
	if in.fab != nil {
		in.fab = in.fab.atSite(site)
	}
	if in.findings != nil {
		in.findings = slices.DeleteFunc(slices.Clone(in.findings), func(f topology.Finding) bool { return !findingAt(f, site, names) })
		// The per-check counts are the estate's: count the site's findings again.
		n := map[string]int{}
		for _, f := range in.findings {
			n[f.Check]++
		}
		cs := slices.Clone(in.checks)
		for i := range cs {
			cs[i].Findings = n[cs[i].ID]
		}
		in.checks = cs
	}
	if in.repl != nil {
		in.repl = replAtSite(in.repl, here)
	}
	if in.prot != nil {
		in.prot = protAtSite(in.prot, here)
	}
	if in.capa != nil {
		sm := capSites(ctx, t)
		c := *in.capa
		c.Pools = onSite(c.Pools, site, func(p Pool) string { return sm.of(p.Platform, p.Array, "") })
		in.capa = &c
	}
	if in.idle != nil {
		in.idle = idleAtSite(in.idle, site, names)
	}
	if in.changes != nil {
		in.changes = changesAtSite(in.changes, here)
	}
}

// replAtSite keeps the replication items of the site's arrays and clusters and counts them again.
func replAtSite(r *replSet, here func(string) bool) *replSet {
	c := *r
	c.Items = nil
	c.SRDF, c.SnapMirror, c.Snapshots = ReplCount{}, ReplCount{}, ReplCount{}
	for _, it := range r.Items {
		if !here(it.System) {
			continue
		}
		c.Items = append(c.Items, it)
		var k *ReplCount
		switch it.Kind {
		case "srdf":
			k = &c.SRDF
		case "snapmirror":
			k = &c.SnapMirror
		case "snapshots":
			k = &c.Snapshots
		default:
			continue
		}
		k.Total++
		switch it.Severity {
		case "crit":
			k.Crit++
		case "warn":
			k.Warn++
		}
	}
	return &c
}

// protAtSite keeps the gaps of the site's systems. Owners span sites, so their table is left out (as the
// capacity owners are in a site view); what was checked stays the estate's, so it is dropped as well.
func protAtSite(p *protResp, here func(string) bool) *protResp {
	c := *p
	c.Items = nil
	c.Counts = map[string]ProtCount{}
	c.Owners = nil
	for _, it := range p.Items {
		if !here(it.System) {
			continue
		}
		c.Items = append(c.Items, it)
		k := c.Counts[it.Platform]
		k.Gaps++
		k.Bytes += it.Bytes
		c.Counts[it.Platform] = k
	}
	c.Total = len(c.Items)
	return &c
}

// changesAtSite keeps the changes that touch nothing at another site, and counts the kinds again.
func changesAtSite(p *topology.ChangePage, here func(string) bool) *topology.ChangePage {
	c := *p
	c.Rows = nil
	c.Kinds = map[string]int{}
	for _, ch := range p.Rows {
		if !here(ch.Object) {
			continue
		}
		ok := true
		for _, r := range ch.Refs {
			if !here(strings.TrimSpace(r)) {
				ok = false
				break
			}
		}
		if ok {
			c.Rows = append(c.Rows, ch)
			c.Kinds[ch.Kind]++
		}
	}
	c.Total = len(c.Rows)
	return &c
}

// reportSite reads site= and sets the site header, so the generic filter leaves the finished report alone.
func (s *Server) reportSite(w http.ResponseWriter, r *http.Request) (string, error) {
	if pickedSite(r) == "" {
		return "", nil
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return "", nil
	}
	defer ref.Release()
	return siteParam(w, r, ref.Snap)
}
