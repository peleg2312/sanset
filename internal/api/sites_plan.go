package api

// Sites in "Check a change" (docs/sites.md): which data center each step
// touches, and a warning when one plan spans several.

import (
	"context"
	"fmt"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// targetSite is the site of one plan target ("" = unknown or none).
func targetSite(ctx context.Context, t *topology.Snapshot, maps map[string]map[string]string, tg PlanTarget) string {
	m := func(kind string) map[string]string {
		if maps[kind] == nil {
			maps[kind] = t.SiteMap(ctx, kind)
		}
		return maps[kind]
	}
	head, _, _ := strings.Cut(tg.Value, "/")
	switch tg.Kind {
	case "host", "cluster":
		return m(topology.SiteVCenter)[head]
	case "switch", "port":
		return m(topology.SiteSwitch)[head]
	case "fi":
		return m(topology.SiteUCS)[head]
	case "arrayport", "director":
		if s := m(topology.SiteArray)[head]; s != "" {
			return s
		}
		return m(topology.SiteONTAP)[head]
	case "lun":
		return t.LUNSite(ctx, tg.Value)
	case "sds", "pfpd", "pfpool", "pfgateway":
		return m(topology.SitePFlex)[head]
	}
	return ""
}

// planSites marks each step with the sites it touches, and the plan with a
// summary line when it spans more than one, with lost VMs per site.
func planSites(ctx context.Context, t *topology.Snapshot, out *PlanResp) {
	if len(t.SiteNames(ctx)) == 0 {
		return
	}
	maps := map[string]map[string]string{}
	all := map[string]bool{}
	var order []string
	lost := map[string]int{}
	for i := range out.Steps {
		st := &out.Steps[i]
		seen := map[string]bool{}
		for _, tg := range st.Targets {
			if s := targetSite(ctx, t, maps, tg); s != "" && !seen[s] {
				seen[s] = true
				st.Sites = append(st.Sites, s)
			}
		}
		for _, v := range st.VMs {
			if s := m0(maps, ctx, t)[v.VC]; s != "" {
				lost[s]++
			}
		}
		for _, s := range st.Sites {
			if !all[s] {
				all[s] = true
				order = append(order, s)
			}
		}
	}
	out.Sites = order
	if len(order) > 1 {
		line := fmt.Sprintf("This plan touches %d sites: %s. Agree a window with each site.", len(order), strings.Join(order, ", "))
		if len(lost) > 0 {
			var parts []string
			for _, s := range order {
				if lost[s] > 0 {
					parts = append(parts, fmt.Sprintf("%s %d", s, lost[s]))
				}
			}
			if len(parts) > 0 {
				line += " VMs that lose every path, by site: " + strings.Join(parts, ", ") + "."
			}
		}
		out.Summary = append(out.Summary, line)
	}
}

// m0 is the vCenter site map, read once per plan.
func m0(maps map[string]map[string]string, ctx context.Context, t *topology.Snapshot) map[string]string {
	if maps[topology.SiteVCenter] == nil {
		maps[topology.SiteVCenter] = t.SiteMap(ctx, topology.SiteVCenter)
	}
	return maps[topology.SiteVCenter]
}
