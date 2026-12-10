package topology

import (
	"fmt"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/vast"
)

// linkVASTPVs finds the VAST object behind every VAST CSI PV (ocp_vast):
//   - block: the volume by NGUID (as printed, or byte-swapped), else by VAST
//     volume id, else by name; the PV then holds that volume's LUN row
//     (ocp_pvs.lun_id), which becomes OpenShift's (never "unused").
//   - file: the quota by id, else the quota on the PV's path; the view by
//     id, else the view on the path, else the longest view above it (2.0-2.4
//     PVs share their root export's view).
//
// The handle's "@cluster" (2.5+) narrows the search to the VAST source or
// cluster of that name when one has it. A match on two clusters links
// nothing (why says so): never the other site's volume.
func linkVASTPVs(w *writer, st *Stats) {
	pvs := w.read(`SELECT pv, kind, COALESCE(want_cluster,''), COALESCE(path,''), COALESCE(volume,''), COALESCE(volume_id,''), COALESCE(nguid,''),
  COALESCE(quota_id,''), COALESCE(view_id,'') FROM ocp_vast ORDER BY pv`, 9)
	if len(pvs) == 0 {
		return
	}
	st.VASTPVs = len(pvs)
	type vol struct{ id, source, cluster, volID, name, lun string }
	var vols []vol
	byDev := map[string][]int{}
	for i, r := range w.read(`SELECT id, source, cluster, vol_id, name, COALESCE(nguid,''), COALESCE(uuid,''), COALESCE(lun_id,'') FROM vast_volumes`, 8) {
		vols = append(vols, vol{r[0], r[1], r[2], r[3], r[4], r[7]})
		for _, d := range (vast.Volume{NGUID: r[5], UUID: r[6]}).DeviceIDs() {
			byDev[d] = append(byDev[d], i)
		}
	}
	type quota struct{ source, cluster, id, path string }
	var quotas []quota
	for _, r := range w.read(`SELECT source, cluster, COALESCE(quota_id,''), path FROM vast_quotas`, 4) {
		quotas = append(quotas, quota{r[0], r[1], r[2], r[3]})
	}
	type view struct{ cluster, id, path string }
	var views []view
	for _, r := range w.read(`SELECT cluster, COALESCE(view_id,''), path FROM vast_views`, 3) {
		views = append(views, view{r[0], r[1], strings.TrimRight(r[2], "/")})
	}
	sourceOf := map[string]string{} // cluster -> source
	known := map[string]bool{}
	for _, r := range w.read(`SELECT source, name FROM vast_clusters`, 2) {
		sourceOf[r[1]] = r[0]
		known[strings.ToLower(r[0])], known[strings.ToLower(r[1])] = true, true
	}
	if len(sourceOf) == 0 {
		w.exec(`UPDATE ocp_vast SET why = 'no VAST cluster is read by SANset (add a VAST source)'`)
		return
	}
	// on: whether a VAST source/cluster fits the handle's cluster name.
	on := func(want, source, cluster string) bool {
		if want == "" || !known[strings.ToLower(want)] {
			return true // no name, or one SANset does not know: any cluster
		}
		return strings.EqualFold(want, source) || strings.EqualFold(want, cluster)
	}
	linked := 0
	for _, p := range pvs {
		pv, kind, want := p[0], p[1], p[2]
		if kind == "block" {
			var hits []int
			pick := func(f func(v vol) bool) {
				if len(hits) > 0 {
					return
				}
				for i, v := range vols {
					if on(want, v.source, v.cluster) && f(v) {
						hits = append(hits, i)
					}
				}
			}
			if n := strings.ToLower(p[6]); n != "" {
				for _, i := range byDev["eui."+n] {
					if on(want, vols[i].source, vols[i].cluster) {
						hits = append(hits, i)
					}
				}
			}
			pick(func(v vol) bool { return p[5] != "" && v.volID == p[5] })
			pick(func(v vol) bool {
				return p[4] != "" && (v.name == p[4] || strings.HasSuffix(v.name, "/"+p[4]) || strings.HasSuffix(p[4], "/"+v.name))
			})
			switch {
			case len(hits) == 1:
				v := vols[hits[0]]
				linked++
				w.exec(`UPDATE ocp_vast SET vast_volume = ?, source = ?, cluster = ? WHERE pv = ?`, v.id, v.source, v.cluster, pv)
				if v.lun != "" {
					w.exec(`UPDATE ocp_pvs SET lun_id = ? WHERE id = ? AND lun_id IS NULL`, v.lun, pv)
				}
			case len(hits) > 1:
				var at []string
				for _, i := range hits {
					at = append(at, vols[i].cluster)
				}
				w.exec(`UPDATE ocp_vast SET why = ? WHERE pv = ?`, fmt.Sprintf("the volume matches on %d VAST clusters (%s): not linked", len(hits), strings.Join(firstN(at, 3), ", ")), pv)
			default:
				w.exec(`UPDATE ocp_vast SET why = ? WHERE pv = ?`, "no VAST cluster SANset reads has this volume (NGUID "+cmpOr(p[6], "not given")+")", pv)
			}
			continue
		}
		path := strings.TrimRight(p[3], "/")
		var qs []quota
		for _, q := range quotas {
			if on(want, q.source, q.cluster) && (p[7] != "" && q.id == p[7] && (path == "" || q.path == path) || path != "" && q.path == path) {
				qs = append(qs, q)
			}
		}
		if len(qs) > 1 && p[7] != "" { // the id alone repeats across clusters: the path decides
			var keep []quota
			for _, q := range qs {
				if q.id == p[7] && q.path == path {
					keep = append(keep, q)
				}
			}
			qs = keep
		}
		cluster := ""
		if len(qs) == 1 {
			cluster = qs[0].cluster
		}
		// The view: by id on the quota's cluster, else on the path, else the longest above it.
		best := -1
		fits := func(v view) bool {
			return cluster != "" && v.cluster == cluster || cluster == "" && on(want, sourceOf[v.cluster], v.cluster)
		}
		if p[8] != "" && cluster != "" {
			for i, v := range views {
				if fits(v) && v.id == p[8] {
					best = i
				}
			}
		}
		if best < 0 && path != "" {
			for i, v := range views {
				if fits(v) && v.path != "" && (v.path == path || strings.HasPrefix(path, v.path+"/")) && (best < 0 || len(v.path) > len(views[best].path)) {
					best = i
				}
			}
		}
		if cluster == "" && best >= 0 {
			// No quota: the view alone places it only when no other cluster has a view as deep.
			for i, v := range views {
				if i != best && v.cluster != views[best].cluster && v.path == views[best].path && on(want, sourceOf[v.cluster], v.cluster) {
					best = -2
					break
				}
			}
			if best >= 0 {
				cluster = views[best].cluster
			}
		}
		if cluster == "" {
			why := "no VAST cluster SANset reads has directory " + cmpOr(path, "(the PV names no path)")
			if best == -2 || len(qs) > 1 {
				why = "directory " + path + " is on more than one VAST cluster: not linked"
			}
			w.exec(`UPDATE ocp_vast SET why = ? WHERE pv = ?`, why, pv)
			continue
		}
		linked++
		var vp, qp any
		if best >= 0 {
			vp = views[best].path
		}
		if len(qs) == 1 {
			qp = qs[0].path
		}
		w.exec(`UPDATE ocp_vast SET source = ?, cluster = ?, view_path = ?, quota_path = ? WHERE pv = ?`, sourceOf[cluster], cluster, vp, qp, pv)
	}
	st.VASTPVsLinked = linked
	// A VAST volume an OpenShift PV sits on is OpenShift's: not "no host", not "not known".
	w.exec(`UPDATE luns SET kind = '` + KindOpenShift + `' WHERE kind IN ('` + KindNoHost + `', '` + KindNoNAA + `')
  AND id IN (SELECT x.lun_id FROM ocp_vast o JOIN vast_volumes x ON x.id = o.vast_volume)`)
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
