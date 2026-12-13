package api

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// The datastore page's space as vSphere sees it (docs/vsphere-facts.md):
// used, free, provisioned and thin overcommit, the VMFS version and UNMAP,
// next to what the array holds for the LUN. Not read (a kuparashit-only
// vCenter) says so; it is never shown as 0 or fine.

// dsSpaceFacts adds the facts and the problems of one datastore.
func dsSpaceFacts(ctx context.Context, t *topology.Snapshot, p *ObjPage, dsID int64, size float64, naa string, live *dsLive) {
	x, ok := t.DSSpaceOf(ctx, dsID)
	if live != nil && live.free != nil { // the 5-minute series is newer than the hourly inventory
		f := int64(*live.free)
		x.Free, ok = &f, true
	}
	lim := t.VSphereLimitsOf(ctx)
	var arr *float64
	if naa != "" {
		if r, err := t.Rows(ctx, `SELECT COALESCE((SELECT pv.alloc_bytes FROM pmax_volumes pv WHERE pv.lun_id = l.id LIMIT 1),
  (SELECT fv.alloc_bytes FROM pflex_volumes fv WHERE fv.lun_id = l.id LIMIT 1)) AS alloc FROM luns l WHERE l.naa = ?`, naa); err == nil && len(r) > 0 && r[0]["alloc"] != nil {
			arr = fp(rowFloat(r[0], "alloc"))
		}
	}
	if !ok || x.Free == nil || size <= 0 {
		p.Facts = append(p.Facts, ObjFact{Label: "Free (vSphere)", Value: "not read",
			Title: "vSphere's free space comes from a vCenter source; the kuparashit export has none"})
		if arr != nil {
			p.Facts = append(p.Facts, ObjFact{Label: "Held on the array", Value: objBytes(*arr), Title: "Written on the array for its LUN (thin space actually held)"})
		}
		return
	}
	used := size - float64(*x.Free)
	usedPct := used / size
	tone := ""
	switch {
	case usedPct >= lim.DSCritPct/100:
		tone = "crit"
	case usedPct >= lim.DSWarnPct/100:
		tone = "warn"
	}
	p.Facts = append(p.Facts,
		ObjFact{Label: "Used (vSphere)", Value: fmt.Sprintf("%s (%.0f%%)", objBytes(used), 100*usedPct), Tone: tone, Title: "Capacity minus vSphere's free space"},
		ObjFact{Label: "Free (vSphere)", Value: objBytes(float64(*x.Free)), Tone: tone})
	switch tone {
	case "crit":
		p.Problems = append(p.Problems, ObjLine{Tone: "crit", Text: fmt.Sprintf("Datastore %.0f%% full: %s free. Thin disks that need a block stop their VM when it fills.", 100*usedPct, objBytes(float64(*x.Free))),
			Href: "/checks?open=ds_full", LinkText: "Setup checks"})
	case "warn":
		p.Problems = append(p.Problems, ObjLine{Tone: "warn", Text: fmt.Sprintf("Datastore %.0f%% full: %s free.", 100*usedPct, objBytes(float64(*x.Free))),
			Href: "/checks?open=ds_filling", LinkText: "Setup checks"})
	}
	if prov := x.Provisioned(int64(size)); prov != nil {
		oc := float64(*prov) / size
		ot := ""
		if oc > lim.OvercommitPct/100 {
			ot = "warn"
			p.Problems = append(p.Problems, ObjLine{Tone: "warn", Text: fmt.Sprintf("Thin overcommitted %.0f%%: its disks may grow to %s on %s.", 100*oc, objBytes(float64(*prov)), objBytes(size)),
				Href: "/capacity?" + url.Values{"kind": {"datastore"}, "status": {"overcommit"}}.Encode(), LinkText: "All overcommitted"})
		}
		p.Facts = append(p.Facts, ObjFact{Label: "Provisioned", Value: fmt.Sprintf("%s (%.0f%%)", objBytes(float64(*prov)), 100*oc), Tone: ot,
			Title: "What its disks may grow to: used + what thin disks have not written yet (summary.uncommitted)"})
	} else {
		p.Facts = append(p.Facts, ObjFact{Label: "Provisioned", Value: "not read", Title: "summary.uncommitted comes from a vCenter source"})
	}
	if arr != nil {
		f := ObjFact{Label: "Held on the array", Value: objBytes(*arr), Title: "Written on the array for its LUN"}
		// The array holding much more than VMFS uses: freed blocks UNMAP has not given back.
		if dead := *arr - used; dead > math.Max(0.1*size, 50<<30) {
			f.Value += fmt.Sprintf(", %s more than VMFS uses", objBytes(dead))
			f.Title = "The LUN holds space VMFS has freed: UNMAP has not given it back yet (off, VMFS 5, or still running)"
			f.Tone = "warn"
		}
		p.Facts = append(p.Facts, f)
	}
	if x.VMFSVersion != "" || x.VMFSMajor != nil {
		v := x.VMFSVersion
		if v == "" {
			v = fmt.Sprint(*x.VMFSMajor)
		}
		f := ObjFact{Label: "VMFS", Value: v}
		if x.VMFSMajor != nil && *x.VMFSMajor < 6 {
			f.Tone, f.Title = "warn", "VMFS 5: no automatic UNMAP; not supported for new datastores on vSphere 8, gone in 9"
		}
		p.Facts = append(p.Facts, f)
	}
	if x.Unmap != "" {
		f := ObjFact{Label: "UNMAP", Value: x.Unmap}
		if x.UnmapGranKB != nil {
			f.Value += fmt.Sprintf(", %s granularity", objBytes(float64(*x.UnmapGranKB)*1024))
		}
		if strings.EqualFold(x.Unmap, "none") {
			f.Tone, f.Title = "warn", "Automatic space reclamation is off: freed space stays held on the array"
		}
		p.Facts = append(p.Facts, f)
	}
}

// dsClusterHref is the capacity list narrowed to one datastore cluster's datastores.
func dsClusterHref(vc, cluster string) string {
	return "/capacity?" + url.Values{"kind": {"datastore"}, "vc": {vc}, "parent": {cluster}}.Encode()
}

// clusterReleaseFacts adds a vSphere cluster's ESXi release and build mix:
// "12 hosts 8.0U3 build 24022510, 4 hosts 7.0U3 build 21424296".
func clusterReleaseFacts(ctx context.Context, t *topology.Snapshot, p *ObjPage, vc, cl string) {
	mix, err := t.ClusterReleases(ctx, vc, cl)
	if err != nil || len(mix) == 0 {
		return
	}
	var parts []string
	rels := map[string]bool{}
	for _, m := range mix {
		parts = append(parts, fmt.Sprintf("%d host%s %s", m.Hosts, plural(m.Hosts), m.Text()))
		if m.Release != "" {
			rels[m.Release] = true
		}
	}
	f := ObjFact{Label: "ESXi", Value: strings.Join(parts, ", "), Href: "/vms?" + url.Values{"view": {"hosts"}, "vc": {vc}, "cluster": {cl}}.Encode()}
	if len(mix) > 1 {
		f.Title = "Hosts of one cluster on different builds: vMotion and HA work across them, but plan to bring them to one"
	}
	p.Facts = append(p.Facts, f)
	if len(rels) > 1 {
		p.Problems = append(p.Problems, ObjLine{Tone: "info", Text: "Mixed ESXi releases in this cluster: " + strings.Join(parts, ", ") + "."})
	}
}

// dsLive is a datastore's space from the vCenter series (5-minute), the
// numbers the VM diagnosis reads: the page and the verdict agree.
type dsLive struct {
	free     *float64
	capacity float64
}

// dsSpaceLive reads sanset_datastore_free_bytes and _capacity_bytes for one
// datastore; nil when not stored (a kuparashit-only vCenter).
func (s *Server) dsSpaceLive(ctx context.Context, vc, name string) *dsLive {
	if s.Metrics == nil || vc == "" || name == "" {
		return nil
	}
	sel := "{vc=" + pql(vc) + ",datastore=" + pql(name) + "}"
	one := func(map[string]string) string { return "" }
	var free, capb map[string]float64
	parallel(
		func() { free, _ = s.instant(ctx, "max(last_over_time(sanset_datastore_free_bytes"+sel+"[30m]))", one) },
		func() {
			capb, _ = s.instant(ctx, "max(last_over_time(sanset_datastore_capacity_bytes"+sel+"[30m]))", one)
		},
	)
	f, ok := free[""]
	if !ok {
		return nil
	}
	return &dsLive{free: &f, capacity: capb[""]}
}
