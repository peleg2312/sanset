package api

import (
	"context"
	"slices"

	"errors"
	"fmt"
	"github.com/peleg2312/sanset/internal/topology"
	"net/http"
	"strings"
	"time"
)

// VAST CSI PVs on the OpenShift page: a block PV's numbers are its VAST
// volume's, a directory PV's are its view's (2.5+ gives every PV a view of
// its own; older PVs share the root export's view, said in the row).
// Keys: topology.VASTStatKey, "<source>|v|<volume>" or "<source>|p|<view path>".

// vastKeyParts splits a VAST stat key.
func vastKeyParts(k string) (source, kind, name string, ok bool) {
	f := strings.SplitN(k, "|", 3)
	if len(f) != 3 || f[0] == "" || f[2] == "" || (f[1] != "v" && f[1] != "p") {
		return "", "", "", false
	}
	return f[0], f[1], f[2], true
}

// vastLatAll is the write latency now of every VAST volume and view, keyed like the PVs.
func (s *Server) vastLatAll(ctx context.Context) map[string]float64 {
	out := map[string]float64{}
	if v, err := s.instant(ctx, "max by (instance, volume) (avg_over_time(sanset_vast_volume_write_latency_ms[15m]))",
		func(l map[string]string) string { return l["instance"] + "|v|" + l["volume"] }); err == nil {
		for k, x := range v {
			out[k] = x
		}
	}
	if v, err := s.instant(ctx, "max by (instance, view) (avg_over_time(sanset_vast_view_write_latency_ms[15m]))",
		func(l map[string]string) string { return l["instance"] + "|p|" + l["view"] }); err == nil {
		for k, x := range v {
			out[k] = x
		}
	}
	return out
}

// vastStats is pflexStats for VAST PVs: ?v=<key> (up to 200).
func (s *Server) vastStats(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	keys := uniq(r.URL.Query()["v"])
	if len(keys) > 200 {
		keys = keys[:200]
	}
	out := map[string]*VMStat{}
	var srcs, vols, views []string
	for _, k := range keys {
		src, kind, name, ok := vastKeyParts(k)
		if !ok {
			continue
		}
		out[k] = &VMStat{}
		srcs = append(srcs, src)
		if kind == "v" {
			vols = append(vols, name)
		} else {
			views = append(views, name)
		}
	}
	if len(out) == 0 {
		writeJSON(w, out)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	end := time.Now().Truncate(time.Minute)
	type fam struct {
		obj, label string
		names      []string
		key        func(map[string]string) string
	}
	var fams []fam
	if len(vols) > 0 {
		fams = append(fams, fam{"volume", "volume", vols, func(l map[string]string) string { return l["instance"] + "|v|" + l["volume"] }})
	}
	if len(views) > 0 {
		fams = append(fams, fam{"view", "view", views, func(l map[string]string) string { return l["instance"] + "|p|" + l["view"] }})
	}
	for _, f := range fams {
		sel := fmt.Sprintf("{instance=~%s,%s=~%s}", metricRE(uniq(srcs)), f.label, metricRE(uniq(f.names)))
		by := "max by (instance, " + f.label + ") "
		m := "sanset_vast_" + f.obj + "_"
		var (
			ser             []Series
			now, rd, io     map[string]float64
			err, e1, e2, e3 error
		)
		parallel(
			func() {
				ser, err = s.Metrics.QueryRange(ctx, by+"(avg_over_time("+m+"write_latency_ms"+sel+"[30m]))", end.Add(-24*time.Hour), end, 30*time.Minute)
			},
			func() { now, e1 = s.instant(ctx, by+"(avg_over_time("+m+"write_latency_ms"+sel+"[15m]))", f.key) },
			func() { rd, e2 = s.instant(ctx, by+"(avg_over_time("+m+"read_latency_ms"+sel+"[15m]))", f.key) },
			func() {
				io, e3 = s.instant(ctx, "sum by (instance, "+f.label+") (avg_over_time({__name__=~\""+m+"(read|write)_iops\","+strings.Trim(sel, "{}")+"}[15m]))", f.key)
			},
		)
		if err != nil {
			writeErr(w, http.StatusBadGateway, err)
			return
		}
		for _, x := range ser {
			if st := out[f.key(x.Labels)]; st != nil {
				for _, p := range x.Points {
					st.Spark = append(st.Spark, p[1])
				}
			}
		}
		for k, st := range out {
			if e1 == nil && st.Write == nil {
				st.Write = ptr(now, k)
			}
			if e2 == nil && st.Read == nil {
				st.Read = ptr(rd, k)
			}
			if e3 == nil && st.IOPS == nil {
				st.IOPS = ptr(io, k)
			}
		}
	}
	dressAll(out, r)
	writeJSON(w, out)
}

// PVDiagnosis is "Why is it slow" for one OpenShift PV: for now the VAST
// CSI PVs (the volume or view and its cluster). Other PVs open their LUN page.
type PVDiagnosis struct {
	PV           topology.PVRow
	Verdict      Verdict
	Hops         []DiagHop
	NotCollected []string `json:",omitempty"`
}

// pvWhy answers GET /api/ocp/pvs/why?cluster=&pv=.
func (s *Server) pvWhy(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	cl, name := r.URL.Query().Get("cluster"), r.URL.Query().Get("pv")
	if cl == "" || name == "" {
		return nil, httpErr{http.StatusBadRequest, errors.New("cluster and pv are required")}
	}
	rows, _, err := t.ListPVs(r.Context(), topology.PVFilter{Cluster: cl, Q: name}, topology.Page{Limit: 50})
	if err != nil {
		return nil, err
	}
	var pv *topology.PVRow
	for i := range rows {
		if rows[i].PV == name {
			pv = &rows[i]
		}
	}
	if pv == nil {
		return nil, httpErr{http.StatusNotFound, fmt.Errorf("no PV %s on %s", name, cl)}
	}
	out := &PVDiagnosis{PV: *pv}
	v := pv.VAST
	if (v == nil || v.Source == "") && s.pvWhyNodes(r.Context(), t, *pv, out) { // SAN PVs: the node step (diagnose_ocp.go)
		return out, nil
	}
	if v == nil || v.Source == "" {
		out.Verdict = Verdict{State: "nodata", Title: "SANset reads no numbers for this volume here", Detail: cmpOr(pv.Why, "Open its LUN page for the storage behind it.")}
		return out, nil
	}
	if s.Metrics == nil {
		return nil, httpErr{http.StatusServiceUnavailable, errors.New("metrics store not configured")}
	}
	ref := vsRef{source: v.Source, cluster: v.Cluster, volume: v.Volume, view: v.View}
	if v.Kind != "block" {
		ref.file, ref.volume = true, v.View
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	q := &queries{s: s, ctx: ctx, sem: make(chan struct{}, 6)}
	p := &platformData{vs: []vsRef{ref}}
	vastQueries(q, p)
	q.wg.Wait()
	d := &Diagnosis{}
	out.Hops = p.vastHops(d)
	out.NotCollected = d.NotCollected
	if ref.file && v.View != v.Path && v.Path != "" {
		out.NotCollected = append(out.NotCollected, "This PV has no view of its own (VAST CSI before 2.5): the numbers are those of view "+v.View+", shared with the other PVs under it.")
	}
	find := func(k, label string, states ...string) (*DiagItem, *Check) {
		for h := range out.Hops {
			if out.Hops[h].Key != k {
				continue
			}
			for i := range out.Hops[h].Items {
				for j := range out.Hops[h].Items[i].Checks {
					c := &out.Hops[h].Items[i].Checks[j]
					if strings.HasPrefix(c.Label, label) && slices.Contains(states, c.State) {
						return &out.Hops[h].Items[i], c
					}
				}
			}
		}
		return nil, nil
	}
	set := func(key, code, title, detail string, next ...string) {
		if out.Verdict.Case == "" {
			out.Verdict = Verdict{State: "cause", Layer: key, Case: code, Title: title, Detail: detail, Next: next}
		}
	}
	vastVerdict(find, set, func(c *Check) bool { return c != nil })
	for h := range out.Hops {
		hop := &out.Hops[h]
		hop.Status = "nodata"
		for i := range hop.Items {
			hop.Items[i].Status = worst(hop.Items[i].Checks)
			switch st := hop.Items[i].Status; {
			case st == "bad" || st == "warn":
				hop.Status = "suspect"
			case st == "ok" && hop.Status == "nodata":
				hop.Status = "ok"
			}
		}
		if hop.Key == out.Verdict.Layer {
			hop.Status = "cause"
		}
	}
	if out.Verdict.State == "" {
		out.Verdict = Verdict{State: "clean", Title: "Not slow now", Detail: "The VAST " + map[bool]string{true: "view", false: "volume"}[ref.file] + " and its cluster answer at their normal speed."}
		if _, c := find("vast-volume", "Write latency", "ok"); c == nil {
			out.Verdict = Verdict{State: "nodata", Title: "No numbers yet", Detail: "VAST has sent no latency for this " + map[bool]string{true: "view", false: "volume"}[ref.file] + " in the last 15 minutes."}
		}
	}
	return out, nil
}
