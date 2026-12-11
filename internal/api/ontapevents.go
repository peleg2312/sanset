package api

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/topology"
)

// ONTAP EMS events, live from Harvest's ems_events series (docs/ems.md).
// The change history gets the same events at each topology build; this
// read is for the NetApp LUN page, "why is it slow", the brief and the
// ontap_events tool, which need them now. One bounded query per window,
// cached a minute and shared by every caller.

// OntapEvent is one event with why it matters to the asked object.
type OntapEvent struct {
	ontap.Event
	Text string `json:"text"`
	// Why: how it touches the asked LUN ("this LUN", "its volume", "its
	// aggregate", "its node"); empty without a LUN filter.
	Why string `json:"why,omitempty"`
}

type ontapEventsResp struct {
	Items      []OntapEvent   `json:"items"`
	Total      int            `json:"total"`
	Active     int            `json:"active"`
	ByCategory map[string]int `json:"by_category"`
	Since      string         `json:"since"`
	// Note says why the list may be empty (EMS collector off).
	Note string    `json:"note,omitempty"`
	At   time.Time `json:"at"`
}

const emsNote = "No storage EMS events in this window. If you expect some, check that Harvest's EMS collector runs (docs/ems.md)."

// emsWindow reads since= (24h default, at most 7d).
func emsWindow(v string) (time.Duration, string, error) {
	if v == "" {
		v = "24h"
	}
	d, err := parseSince(v)
	if err != nil {
		return 0, "", err
	}
	if d > ontap.EMSKeep {
		d, v = ontap.EMSKeep, "7d"
	}
	return d, v, nil
}

// loadEMS reads the events of the last window, cached a minute per window.
func (s *Server) loadEMS(window time.Duration, key string) ([]ontap.Event, error) {
	if s.Metrics == nil {
		return nil, errors.New("metrics store not configured")
	}
	return s.emsCache.get(key, func() ([]ontap.Event, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		now := time.Now()
		return ontap.ReadEvents(ctx, s.Metrics, now.Add(-window), now)
	})
}

// emsWhy says how e touches the LUN l, or "".
func emsWhy(e ontap.Event, l *topology.NALUN) string {
	if l == nil || !strings.EqualFold(e.Cluster, l.Cluster) {
		return ""
	}
	if e.SVM != "" && l.SVM != "" && !strings.EqualFold(e.SVM, l.SVM) && e.Volume != "" {
		return ""
	}
	lun := e.LUN
	if i := strings.LastIndex(lun, "/"); i >= 0 {
		lun = lun[i+1:]
	}
	switch {
	case e.Volume != "" && strings.EqualFold(e.Volume, l.Volume):
		if lun == "" {
			return "its volume"
		}
		if strings.EqualFold(lun, l.LUN) {
			return "this LUN"
		}
		return ""
	case e.Volume != "" || e.LUN != "":
		return ""
	case e.Aggr != "" && strings.EqualFold(e.Aggr, l.Aggr):
		return "its aggregate"
	case e.Aggr == "" && e.Node != "" && strings.EqualFold(e.Node, l.Node) && (e.Category == "port" || e.Category == "disk" || e.Category == "aggregate" || e.Category == haCategory):
		return "its node"
	}
	return ""
}

// ontapEventsFor filters the window's events. naa narrows to the events
// that touch that NetApp LUN (the LUN, its volume, aggregate or node).
func (s *Server) ontapEventsFor(ctx context.Context, since, naa string, f ontap.EventFilter) (*ontapEventsResp, error) {
	d, label, err := emsWindow(since)
	if err != nil {
		return nil, httpErr{http.StatusBadRequest, err}
	}
	all, err := s.loadEMS(d, label)
	if err != nil {
		return nil, err
	}
	ha, haTexts := s.haTakeoverEvents(d, label) // unplanned takeovers, not upgrades (takeover.go)
	all = append(append([]ontap.Event{}, ha...), all...)
	var l *topology.NALUN
	if naa != "" {
		naa = strings.ToLower(naa)
		if ref, err := s.Snaps.Acquire(); err == nil {
			m, err := ref.Snap.NetAppLUNs(ctx, []string{naa})
			ref.Release()
			if err != nil {
				return nil, err
			}
			l = m[naa]
		}
	}
	out := &ontapEventsResp{Items: []OntapEvent{}, ByCategory: map[string]int{}, Since: label, At: time.Now().UTC()}
	for _, e := range all {
		why := ""
		if naa != "" {
			if why = emsWhy(e, l); why == "" && !hasNAA(e.NAAs, naa) {
				continue
			}
			if why == "" {
				why = "this LUN"
			}
		}
		if !f.Match(e) {
			continue
		}
		oe := OntapEvent{Event: e, Text: e.Text(), Why: why}
		if t := haTexts[e.Key()]; t != "" {
			oe.Text = t
		}
		out.Items = append(out.Items, oe)
		out.ByCategory[e.Category]++
		if e.Active {
			out.Active++
		}
	}
	// Active first, then newest.
	sort.SliceStable(out.Items, func(i, j int) bool { return out.Items[i].Active && !out.Items[j].Active })
	out.Total = len(out.Items)
	if len(all) == 0 {
		out.Note = emsNote
	}
	return out, nil
}

func hasNAA(ns []string, naa string) bool {
	for _, n := range ns {
		if strings.EqualFold(n, naa) {
			return true
		}
	}
	return false
}

// ontapEvents serves GET /api/ontap/events:
//
//	since=24h|7d  window (default 24h, at most 7d)
//	naa=          events on that NetApp LUN, its volume, aggregate or node
//	cluster= svm= volume= lun= node= category= severity= (at least) q= active=1
func (s *Server) ontapEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := ontap.EventFilter{Cluster: q.Get("cluster"), SVM: q.Get("svm"), Volume: q.Get("volume"), LUN: q.Get("lun"), Node: q.Get("node"),
		Category: q.Get("category"), Severity: q.Get("severity"), Q: q.Get("q"), ActiveOnly: q.Get("active") == "1"}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	out, err := s.ontapEventsFor(ctx, q.Get("since"), q.Get("naa"), f)
	var he httpErr
	switch {
	case errors.As(err, &he):
		writeErr(w, he.code, he.err)
		return
	case err != nil && s.Metrics == nil:
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	case err != nil:
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	p := page(r)
	all := out.Items
	out.Items = all[min(p.Offset, len(all)):min(p.Offset+p.Limit, len(all))]
	writeJSON(w, out)
}
