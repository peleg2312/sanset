package topology

// vCenters read in part, and devices only one host sees.
//
// A vCenter export can be read with items left out (one host, VM or
// datastore SANset cannot read, or a datastore whose device id it cannot
// read: kuparashit.Export.LeftOut). A LUN such an item uses then looks
// unused, or like a stale RDM, and the LUN page used to say "unmask it from
// these hosts, then delete". While any of the LUN's vCenters is read in part,
// the answer is "check first" and names what was left out.
//
// A device that exactly one host sees, with no datastore or RDM on it, is
// most often that host's boot LUN (boot from SAN) or a local disk (not
// PowerFlex: ESXi does not boot from it): never
// "unmask it", always "check first".

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// MetaPartialVCenters is the meta key listing vCenters read in part, one
// "vc<TAB>what was left out" per line.
const MetaPartialVCenters = "vcenters_partial"

// recordPartial writes the meta row and one issue per vCenter read in part.
func recordPartial(w *writer, exports []*kuparashit.Export) {
	var lines []string
	for _, e := range exports {
		if t := e.LeftOutText(); t != "" {
			lines = append(lines, e.VC+"\t"+t)
			w.issue("vcenter_partial", e.VC, e.VC, "export read in part: left out "+t+"; no LUN of this vCenter is called free to unmask")
		}
	}
	sort.Strings(lines)
	w.exec("INSERT INTO meta(key,value) VALUES(?,?)", MetaPartialVCenters, strings.Join(lines, "\n"))
}

// PartialVCenters maps each vCenter read in part to what was left out.
func (s *Snapshot) PartialVCenters(ctx context.Context) map[string]string {
	var v string
	_ = s.db.QueryRowContext(ctx, "SELECT value FROM meta WHERE key=?", MetaPartialVCenters).Scan(&v)
	if v == "" {
		return nil
	}
	out := map[string]string{}
	for _, l := range strings.Split(v, "\n") {
		if vc, what, ok := strings.Cut(l, "\t"); ok {
			out[vc] = what
		}
	}
	return out
}

// partialOf lists "vc (left out ...)" for the vCenters of refs ("vc/name")
// that were read in part, sorted.
func partialOf(partial map[string]string, refs ...[]string) []string {
	if len(partial) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, rs := range refs {
		for _, r := range rs {
			vc, _, _ := strings.Cut(r, "/")
			if what, ok := partial[vc]; ok && !seen[vc] {
				seen[vc] = true
				out = append(out, vc+" (left out "+what+")")
			}
		}
	}
	sort.Strings(out)
	return out
}

// partialHolds are the LUN page holds for a vCenter read in part and for a
// device only one host sees. Only answers that would let the device go
// (unmask, remove a stale mapping, safe, an empty datastore) get them.
func partialHolds(d *LUNDetail, verdict string) []string {
	switch verdict {
	case "in_use", "do_not_delete", "replicated":
		return nil
	}
	var out []string
	if len(d.PartialVCs) > 0 {
		out = append(out, "The export of "+strings.Join(d.PartialVCs, ", ")+
			" was read in part: a host, VM or datastore SANset could not read may use this LUN. Check first.")
	}
	// ESXi cannot boot from PowerFlex (the SDC driver loads after boot).
	if d.Kind == kuparashit.KindUnused && d.Hosts == 1 && len(d.HostRefs) == 1 && d.PowerFlex == nil {
		out = append(out, fmt.Sprintf("Only host %s sees it and no datastore or RDM is on it: most likely its boot LUN (boot from SAN) or a local disk. Unmasking a boot LUN stops the host. Check first.", d.HostRefs[0]))
	}
	return out
}

// guardReclaimPartial adds the same checks to Reclaim's unused-LUN items.
func (s *Snapshot) guardReclaimPartial(ctx context.Context, items []ReclaimItem) error {
	partial := s.PartialVCenters(ctx)
	type info struct {
		hosts int
		pflex bool
		host  string
		vcs   []string
	}
	by := map[string]*info{}
	for i := range items {
		if items[i].Kind == "lun" {
			by[items[i].Ref] = nil
		}
	}
	if len(by) == 0 {
		return nil
	}
	err := s.each(ctx, `SELECT l.naa, c.name, h.name, EXISTS (SELECT 1 FROM pflex_volumes p WHERE p.lun_id = l.id)
FROM luns l JOIN host_luns hl ON hl.lun_id = l.id
JOIN hosts h ON h.id = hl.host_id JOIN vcenters c ON c.id = h.vc_id
WHERE l.kind = 'unused' AND (l.host_count <= 1 OR ?1 != '')
ORDER BY l.naa, c.name, h.name`, func(rs *sql.Rows) error {
		var naa, vc, host string
		var pflex bool
		if err := rs.Scan(&naa, &vc, &host, &pflex); err != nil {
			return err
		}
		x, ok := by[naa]
		if !ok {
			return nil
		}
		if x == nil {
			x = &info{}
			by[naa] = x
		}
		x.hosts++
		x.pflex = pflex
		x.host = vc + "/" + host
		x.vcs = append(x.vcs, vc+"/"+host)
		return nil
	}, boolText(len(partial) > 0))
	if err != nil {
		return err
	}
	for i := range items {
		it := &items[i]
		x := by[it.Ref]
		if it.Kind != "lun" || x == nil {
			continue
		}
		if p := partialOf(partial, x.vcs); len(p) > 0 {
			it.Safe = false
			it.Reason += " Check first: the export of " + strings.Join(p, ", ") + " was read in part, so a left-out VM or datastore may use it."
		}
		if x.hosts == 1 && !x.pflex {
			it.Safe = false
			it.Reason += " Check first: only " + x.host + " sees it: most likely its boot LUN (boot from SAN) or a local disk."
		}
	}
	return nil
}

func boolText(b bool) string {
	if b {
		return "1"
	}
	return ""
}
