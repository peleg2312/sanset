package api

// OpenShift object page: one persistent volume claim, the PV, the storage
// behind it (each a link), the pods that mount it, how full it is and how
// fast the storage answers it.

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

func init() { regObj("ocp-pvc", objPVC) }

func objPVC(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	cl, pv, ns, claim := q.Get("cluster"), q.Get("pv"), q.Get("namespace"), q.Get("pvc")
	if cl == "" || (pv == "" && claim == "") {
		return nil, objBad("cluster and pv (or namespace and pvc) are required")
	}
	var rows []map[string]any
	var err error
	if pv != "" {
		rows, err = t.Rows(ctx, `SELECT id FROM ocp_pvs WHERE cluster = ? AND name = ?`, cl, pv)
	} else {
		// claim is stored as namespace/name
		rows, err = t.Rows(ctx, `SELECT id FROM ocp_pvs WHERE cluster = ? AND (claim = ? OR claim = ?) LIMIT 1`, cl, ns+"/"+claim, claim)
	}
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errObjNotFound
	}
	pvs, err := t.PVsByID(ctx, []int64{rowInt(rows[0], "id")})
	if err != nil || len(pvs) == 0 {
		return nil, errObjNotFound
	}
	r := pvs[0]
	name := r.Claim
	if name == "" {
		name = r.PV
	}
	p := &ObjPage{Kind: "ocp-pvc", KindLabel: "OpenShift volume", Name: name,
		Sub: fmt.Sprintf("PV %s on %s, storage class %s, %s", r.PV, r.Cluster, orBlank(r.StorageClass, "none"), strings.ToLower(orBlank(r.Phase, "phase unknown")))}
	p.Up = []ObjLink{{Kind: "OpenShift cluster", Name: r.Cluster, Href: "/ocp?cluster=" + url.QueryEscape(r.Cluster)}}
	if r.Namespace != "" {
		p.Up = append(p.Up, ObjLink{Kind: "Namespace", Name: r.Namespace, Href: "/ocp?cluster=" + url.QueryEscape(r.Cluster) + "&ns=" + url.QueryEscape(r.Namespace)})
	}
	p.Facts = []ObjFact{{Label: "PV", Value: r.PV}, {Label: "Claim", Value: r.Claim}, {Label: "Storage class", Value: r.StorageClass},
		{Label: "CSI driver", Value: r.Driver}, {Label: "Phase", Value: r.Phase}, {Label: "Size", Value: objBytes(float64(r.SizeBytes))},
		{Label: "Pods", Value: strconv.Itoa(r.Pods)}}
	if r.Phase != "" && r.Phase != "Bound" {
		p.Problems = append(p.Problems, ObjLine{Tone: "warn", Text: fmt.Sprintf("The PV is %s: it still holds storage but no claim uses it.", r.Phase)})
	} else if r.Pods == 0 {
		p.Problems = append(p.Problems, ObjLine{Tone: "info", Text: "No pod mounts it now."})
	}
	if !r.Linked && r.Why != "" {
		p.Problems = append(p.Problems, ObjLine{Tone: "warn", Text: "SANset cannot find the storage behind it: " + r.Why})
	}
	var specs []metricSpec
	if r.NAA != "" {
		p.Facts = append(p.Facts, ObjFact{Label: "Device", Value: r.NAA, Href: "/luns/" + url.PathEscape(r.NAA)})
		if d, err := t.LUN(ctx, r.NAA); err == nil && d != nil {
			if a, pl := devArrayOf(d); a != "" {
				p.Facts = append(p.Facts, ObjFact{Label: "Array (" + pl + ")", Value: a, Href: arrayHrefOf(a)})
			}
			if l, ok := storageObjLink(d); ok {
				p.Facts = append(p.Facts, ObjFact{Label: l.Kind, Value: l.Name, Href: l.Href})
				p.Up = append(p.Up, l)
			}
			specs = deviceSpecs(d, "its device")
		}
		p.Actions = append(p.Actions, ObjLink{Name: "Open its LUN", Href: "/luns/" + url.PathEscape(r.NAA)})
	}
	switch {
	case r.PFVolume != "" && r.NAA == "":
		p.Facts = append(p.Facts, ObjFact{Label: "PowerFlex volume", Value: r.PFVolume, Href: objHref("pflex-volume", "system", r.PFSystem, "volume", r.PFVolume)},
			ObjFact{Label: "PowerFlex pool", Value: r.PFPool, Href: objHref("pflex-pool", "system", r.PFSystem, "pool", r.PFPool)})
		sel := fmt.Sprintf("{system=%q,volume=%q}", r.PFSystem, r.PFVolume)
		specs = append(specs,
			metricSpec{Key: "dev_w", Label: "Array write latency (PowerFlex volume)", Unit: "ms", Group: "latency", Q: "max(sanset_powerflex_volume_write_latency_ms" + sel + ")", Warn: lim().SlowMs},
			metricSpec{Key: "dev_r", Label: "Array read latency (PowerFlex volume)", Unit: "ms", Group: "latency", Q: "max(sanset_powerflex_volume_read_latency_ms" + sel + ")"})
	case r.ONTAPVolume != "" || r.NASVolume != "":
		v := orBlank(r.ONTAPVolume, r.NASVolume)
		cl, svm := ontapVolWhere(ctx, t, v)
		p.Facts = append(p.Facts, ObjFact{Label: "NetApp volume", Value: v, Href: objHref("netapp-volume", "cluster", cl, "svm", svm, "volume", v)})
		if cl != "" {
			p.Up = append(p.Up, ObjLink{Kind: "NetApp volume", Name: v, Href: objHref("netapp-volume", "cluster", cl, "svm", svm, "volume", v)})
			// The FlexVol's LUN or NVMe namespace latency (Harvest, microseconds). One spec
			// each: a Trident volume holds one or the other, the empty one is left out.
			sel := naExactSel(cl, svm, "volume="+strconv.Quote(v))
			nsSel := `{path=~"/vol/` + regexp.QuoteMeta(v) + `/.*"}`
			specs = append(specs,
				metricSpec{Key: "dev_w", Label: "Array write latency (NetApp LUN)", Unit: "ms", Group: "latency", Warn: lim().SlowMs,
					Q: "max" + latAlt("lun_avg_write_latency", func(m string) string { return m + sel }) + " * 0.001"},
				metricSpec{Key: "dev_r", Label: "Array read latency (NetApp LUN)", Unit: "ms", Group: "latency",
					Q: "max" + latAlt("lun_avg_read_latency", func(m string) string { return m + sel }) + " * 0.001"},
				metricSpec{Key: "ns_w", Label: "Array write latency (NVMe namespace)", Unit: "ms", Group: "latency", Warn: lim().SlowMs,
					Q: "max(namespace_avg_write_latency" + nsSel + ") / 1000"},
				metricSpec{Key: "ns_r", Label: "Array read latency (NVMe namespace)", Unit: "ms", Group: "latency",
					Q: "max(namespace_avg_read_latency" + nsSel + ") / 1000"})
		}
	case r.VAST != nil && r.VAST.Cluster != "":
		vf := ObjFact{Label: "VAST " + r.VAST.Kind, Value: orBlank(r.VAST.Volume, r.VAST.Path)}
		if r.VAST.Kind == "block" && r.VAST.Volume != "" {
			vf.Href = objHref("vast-volume", "cluster", r.VAST.Cluster, "volume", r.VAST.Volume)
		}
		p.Facts = append(p.Facts, ObjFact{Label: "VAST cluster", Value: r.VAST.Cluster, Href: objHref("vast-cluster", "cluster", r.VAST.Cluster)}, vf)
	}
	// How full it is (kubelet's numbers through Thanos, every 15 minutes).
	pl := fmt.Sprintf("{instance=%q,namespace=%q,pvc=%q}", r.Cluster, r.Namespace, strings.TrimPrefix(r.Claim, r.Namespace+"/"))
	specs = append(specs, metricSpec{Key: "used", Label: "Space used", Unit: "bytes", Group: "space", Q: "max(sanset_pvc_used_bytes" + pl + ")", NoNormal: true})
	if r.SizeBytes > 0 {
		specs[len(specs)-1].Limit, specs[len(specs)-1].LimitLabel = float64(r.SizeBytes), "size"
	}
	p.Metrics = s.objMetrics(ctx, specs, rng)
	s.ocpPVDiagnosis(ctx, t, r, p) // why slow or at risk on its nodes (diagnose_ocp.go)
	if r.PodNames != "" {
		tb := ObjTable{Key: "pods", Title: "Pods that mount it", Total: r.Pods, Open: true, Cols: []ObjCol{{Key: "pod", Label: "Pod"}}}
		for _, x := range strings.Split(r.PodNames, ",") {
			if x = strings.TrimSpace(x); x != "" {
				tb.Rows = append(tb.Rows, ObjRow{Cells: []ObjCell{cText(x)}})
			}
		}
		p.Tables = append(p.Tables, tb)
	}
	p.Actions = append(p.Actions, ObjLink{Name: "Why is it slow", Href: "/ocp?cluster=" + url.QueryEscape(r.Cluster) + "&q=" + url.QueryEscape(r.PV) + "&why=" + url.QueryEscape(r.PV)})
	p.Notes = []string{"Latency is the array's for the device or volume; OpenShift does not report per-volume latency.", "Used space is kubelet's (through Thanos), read every 15 minutes; block volumes report none."}
	return p, nil
}

// ontapVolWhere finds the cluster and SVM of a FlexVol by name ("" when not one).
func ontapVolWhere(ctx context.Context, t *topology.Snapshot, vol string) (cluster, svm string) {
	rows, err := t.Rows(ctx, `SELECT cluster, svm FROM ontap_volumes WHERE name = ? LIMIT 2`, vol)
	if err != nil || len(rows) != 1 {
		return "", ""
	}
	return rowStr(rows[0], "cluster"), rowStr(rows[0], "svm")
}
