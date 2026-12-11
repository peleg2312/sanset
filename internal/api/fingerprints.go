package api

// Workload fingerprints (docs/fingerprints.md). The collector computes them
// once an hour (internal/collector/fingerprints.go, internal/fingerprint);
// the api replicas read the report and one object's detail from the
// collector (GET /fingerprints.json, /fingerprints/object), cache them and
// page, filter and search here.
//
//	GET /api/fingerprints?kind=&site=&q=&offset=&limit=   ranked changes, types, counts
//	GET /api/fingerprints/{kind}/{system}/{id...}         one object: features then vs now,
//	                                                     contributions, change points, looks-alike

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/defchange"
	"github.com/peleg2312/sanset/internal/fingerprint"
	"github.com/peleg2312/sanset/internal/metrics"
)

// FingerprintParams are the analysis parameters from config (0 keeps a default).
func FingerprintParams(c config.Fingerprints) fingerprint.Params {
	p := fingerprint.DefaultParams()
	if c.MinIOPS > 0 {
		p.MinIOPS = c.MinIOPS
	}
	if c.MinMBps > 0 {
		p.MinMBps = c.MinMBps
	}
	if c.ZEnter > 0 {
		p.ZEnter = c.ZEnter
	}
	if c.ZExit > 0 {
		p.ZExit = c.ZExit
	}
	if c.ARLDays > 0 {
		p.ARLDays = c.ARLDays
	}
	if p.ZExit > p.ZEnter {
		p.ZExit = p.ZEnter
	}
	return p
}

// State series written once an hour (re-emitted as state): for Grafana.
const (
	FingerprintZMetric      = "sanset_fingerprint_distance_z" // changed objects: distance from their own normal
	FingerprintImpactMetric = "sanset_fingerprint_impact"     // changed objects: distance x volume x share
	FingerprintTypeMetric   = "sanset_fingerprint_type_objects"
)

// FingerprintSamples are the report's state series.
func FingerprintSamples(rep *fingerprint.Report, at time.Time) []metrics.Sample {
	var out []metrics.Sample
	rep = fpDefFilter(defCurrent(), rep) // workload counters redefined at an upgrade (defchange.go)
	for _, r := range rep.Changes {
		l := []metrics.Label{metrics.L("kind", r.Kind), metrics.L("system", r.System), metrics.L("id", r.ID)}
		out = append(out, metrics.NewSample(FingerprintZMetric, r.Z, at, l...), metrics.NewSample(FingerprintImpactMetric, r.Impact, at, l...))
	}
	for _, t := range rep.Types {
		out = append(out, metrics.NewSample(FingerprintTypeMetric, float64(t.Count), at, metrics.L("type", t.Name)))
	}
	return out
}

// fpDefFilter leaves out changed objects whose system had a workload
// counter redefined at an upgrade in the last 2 days (a known-changes row of
// family workload, docs/definition-changes.md): their "change" is the new
// definition, not the workload.
func fpDefFilter(set *defchange.Set, rep *fingerprint.Report) *fingerprint.Report {
	if set.Len() == 0 || rep == nil {
		return rep
	}
	plat := map[string]string{"sg": defchange.PlatPowerMax, "dev": defchange.PlatPowerMax, "pflex": defchange.PlatPowerFlex, "ontap": defchange.PlatONTAP}
	out := *rep
	out.Changes = nil
	for _, r := range rep.Changes {
		sys := r.System
		if p := plat[r.Kind]; p != "" {
			if r.Kind == "pflex" {
				sys, _, _ = strings.Cut(sys, "/") // system/pool
			}
			if set.First(p, sys, defchange.FamWorkload, rep.At.Add(-48*time.Hour), rep.At) != nil {
				out.Changed--
				continue
			}
		}
		out.Changes = append(out.Changes, r)
	}
	return &out
}

// fpReport is the collector's last report, cached 5 minutes (it changes hourly).
func (s *Server) fpReport(ctx context.Context) (*fingerprint.Report, error) {
	return s.fpCache.getTTL("", 5*time.Minute, func() (*fingerprint.Report, error) {
		if s.CollectorURL == "" {
			return nil, errors.New("workload fingerprints come from the collector: set api.collector_url")
		}
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		var rep fingerprint.Report
		if err := s.collectorGet(cctx, fingerprint.ReportPath, nil, &rep); err != nil {
			return nil, err
		}
		return fpDefFilter(DefChanges(cctx, s.Metrics, time.Now()), &rep), nil
	})
}

// fpListResp is the Workload changes page.
type fpListResp struct {
	At       time.Time          `json:"at"`
	Objects  int                `json:"objects"`
	Learning int                `json:"learning"`
	Tiny     int                `json:"tiny"`
	Changed  int                `json:"changed"`
	ByKind   map[string]int     `json:"byKind"`
	Types    []fingerprint.Type `json:"types"`
	K        int                `json:"k"`
	Sil      float64            `json:"silhouette"`
	Params   any                `json:"params"`
	Rows     []fpRow            `json:"rows"`
	Total    int                `json:"total"`
	RunMs    int64              `json:"runMs"`
}

type fpRow struct {
	fingerprint.Row
	Site string `json:"site,omitempty"`
	Name string `json:"name"` // what the page shows: the id, or a NetApp LUN's path
}

var fpKindNames = map[string]string{"sg": "PowerMax storage group", "pflex": "PowerFlex volume", "ontap": "NetApp LUN", "vm": "VM", "dev": "PowerMax device"}

func (s *Server) fingerprints(w http.ResponseWriter, r *http.Request) {
	rep, err := s.fpReport(r.Context())
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	q := r.URL.Query()
	kind := q.Get("kind")
	if kind != "" && fpKindNames[kind] == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("kind: one of sg, pflex, ontap, vm, dev"))
		return
	}
	text := strings.ToLower(strings.TrimSpace(q.Get("q")))
	typ := q.Get("type")
	var site string
	var names map[string]string
	if q.Get("site") != "" {
		ref, err := s.Snaps.Acquire()
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, err)
			return
		}
		defer ref.Release()
		if site, err = siteParam(w, r, ref.Snap); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		names = nameSitesCtx(r.Context(), ref.Snap)
	}
	var rows []fpRow
	for _, c := range rep.Changes {
		if kind != "" && c.Kind != kind {
			continue
		}
		if typ != "" && c.TypeNow != typ && c.TypeBase != typ {
			continue
		}
		row := fpRow{Row: c, Name: c.ID}
		if names != nil {
			row.Site = siteOfName(c.System, names)
			if row.Site != site {
				continue
			}
		}
		if text != "" && !strings.Contains(strings.ToLower(c.System+" "+c.ID+" "+c.Group), text) {
			continue
		}
		rows = append(rows, row)
	}
	pg := page(r)
	total := len(rows)
	lo := min(pg.Offset, total)
	hi := min(lo+pg.Limit, total)
	out := fpListResp{At: rep.At, Objects: rep.Objects, Learning: rep.Learning, Tiny: rep.Tiny, Changed: rep.Changed,
		ByKind: rep.ByKind, Types: rep.Types, K: rep.K, Sil: rep.Sil, Params: rep.Params, Rows: rows[lo:hi], Total: total, RunMs: rep.RunMs}
	if out.Rows == nil {
		out.Rows = []fpRow{}
	}
	if out.Types == nil {
		out.Types = []fingerprint.Type{}
	}
	if names != nil {
		// Types are estate-wide; a type's example object (medoid) at another
		// site is not shown on a site's page (docs/sites.md: no leaks).
		ts := make([]fingerprint.Type, len(out.Types))
		copy(ts, out.Types)
		for i := range ts {
			if siteOfName(ts[i].Medoid.System, names) != site {
				ts[i].Medoid = fingerprint.Key{}
			}
		}
		out.Types = ts
	}
	writeJSON(w, out)
}

// fingerprint is one object's detail, from the collector, cached 10 minutes.
func (s *Server) fingerprint(w http.ResponseWriter, r *http.Request) {
	kind, sys, id := r.PathValue("kind"), r.PathValue("system"), r.PathValue("id")
	if fpKindNames[kind] == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("kind: one of sg, pflex, ontap, vm, dev"))
		return
	}
	d, err := s.fpDetail(r.Context(), kind, sys, id)
	if err != nil {
		code := http.StatusBadGateway
		if strings.Contains(err.Error(), "no fingerprint") {
			code = http.StatusNotFound
		}
		writeErr(w, code, err)
		return
	}
	writeJSON(w, d)
}

func (s *Server) fpDetail(ctx context.Context, kind, sys, id string) (*fingerprint.Detail, error) {
	key := kind + "\x00" + sys + "\x00" + id
	return s.fpDetailCache.getTTL(key, 10*time.Minute, func() (*fingerprint.Detail, error) {
		if s.CollectorURL == "" {
			return nil, errors.New("workload fingerprints come from the collector: set api.collector_url")
		}
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer cancel()
		var d fingerprint.Detail
		err := s.collectorGet(cctx, fingerprint.ObjectPath, url.Values{"kind": {kind}, "system": {sys}, "id": {id}, "near": {"12"}}, &d)
		if err != nil {
			return nil, err
		}
		return &d, nil
	})
}

// workloadChanges is the MCP tool's answer: the ranked changes in words.
func (s *Server) workloadChanges(ctx context.Context, kind string, limit int) (any, error) {
	rep, err := s.fpReport(ctx)
	if err != nil {
		return nil, err
	}
	type item struct {
		Object string   `json:"object"`
		Kind   string   `json:"kind"`
		Since  string   `json:"since,omitempty"`
		Impact float64  `json:"impact"`
		Z      float64  `json:"distanceZ"`
		What   []string `json:"what"`
		Share  string   `json:"shareOfGroup,omitempty"`
		Type   string   `json:"actsLike,omitempty"`
	}
	out := struct {
		At       time.Time `json:"at"`
		Objects  int       `json:"objects"`
		Learning int       `json:"learning"`
		Changed  int       `json:"changed"`
		Changes  []item    `json:"changes"`
		Types    []string  `json:"workloadTypes"`
	}{At: rep.At, Objects: rep.Objects, Learning: rep.Learning, Changed: rep.Changed}
	for _, c := range rep.Changes {
		if kind != "" && c.Kind != kind {
			continue
		}
		if len(out.Changes) >= limit {
			break
		}
		it := item{Object: c.System + " / " + c.ID, Kind: fpKindNames[c.Kind], Impact: c.Impact, Z: c.Z, What: c.Explain, Type: c.TypeNow}
		if !c.Since.IsZero() {
			it.Since = c.Since.Local().Format("Mon 2 Jan 15:04")
		}
		if c.Share >= 0.01 {
			it.Share = fmt.Sprintf("%.0f%% of %s", math.Round(100*c.Share), c.Group)
		}
		out.Changes = append(out.Changes, it)
	}
	for _, t := range rep.Types {
		out.Types = append(out.Types, fmt.Sprintf("%s: %d objects (writes %.0f%%, reads %.0f KB, writes %.0f KB, busy %s)",
			t.Name, t.Count, t.Typical.WritePct, t.Typical.ReadKB, t.Typical.WriteKB, t.Typical.Busy))
	}
	return out, nil
}
