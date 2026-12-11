package api

// ONTAP takeovers that are not upgrades (docs/definition-changes.md, "A
// takeover is not an upgrade"). A node taken over by its HA partner after a
// failure (panic, hardware fault) or a halt is a real event: it never makes
// a definition-change marker, its numbers count everywhere, and it shows in
// the ONTAP events (NetApp LUN page, brief, ontap_events tool) and as an
// incident signal. Read from series already stored, no source call:
// node_labels{state} (SANset's direct ONTAP reader; Harvest templates that
// export state) or Harvest's node_new_status (0: not up), with the node's
// own version from node_labels{version}.

import (
	"context"
	"math"
	"time"

	"github.com/peleg2312/sanset/internal/defchange"
	"github.com/peleg2312/sanset/internal/incidents"
	"github.com/peleg2312/sanset/internal/sources/ontap"
)

// defTakeoverQueries: the nodes not up (range reads) and their HA partner.
const (
	defDownStateQuery   = `max by (cluster, node, ha_partner) (last_over_time(node_labels{state=~"taken_over|waiting_for_giveback|down"}[20m]))`
	defDownStatusQuery  = `max by (cluster, node) (1 - last_over_time(node_new_status[20m])) > 0.5`
	defNodePartnerQuery = `max by (cluster, node, ha_partner) (last_over_time(node_labels{ha_partner!=""}[2h]))`
	defNodeVersionQuery = "max by (cluster, node, version) (last_over_time(node_labels[20m]))"
	haEventName         = "HA takeover"
	haCategory          = "ha"
)

// isDefTakeoverQuery: one of the takeover reads (tests count reads).
func isDefTakeoverQuery(q string) bool {
	return q == defDownStateQuery || q == defDownStatusQuery || q == defNodePartnerQuery
}

// defONTAPVersions turns node_labels version series into VersionSeries.
func defONTAPVersions(ser []Series) []defchange.VersionSeries {
	var out []defchange.VersionSeries
	for _, x := range ser {
		vs := defchange.VersionSeries{System: x.Labels["cluster"], Member: x.Labels["node"], Version: x.Labels["version"]}
		for _, p := range x.Points {
			if p[1] > 0 && !math.IsNaN(p[1]) {
				vs.Times = append(vs.Times, p[0])
			}
		}
		if vs.System != "" && vs.Member != "" && len(vs.Times) > 0 {
			out = append(out, vs)
		}
	}
	return out
}

// defTakeovers reads the not-up spans of every ONTAP node in [from, to] and
// classifies them against the node's own versions (vers: node_labels over
// the same window). Missing series are not an error: no takeovers known.
func defTakeovers(ctx context.Context, vc *VMClient, from, to time.Time, step time.Duration, vers []defchange.VersionSeries) []defchange.Takeover {
	if vc == nil {
		return nil
	}
	partner := map[string]string{}
	if ser, err := vc.QueryRange(ctx, defNodePartnerQuery, to, to, time.Hour); err == nil {
		for _, x := range ser {
			partner[x.Labels["cluster"]+"/"+x.Labels["node"]] = x.Labels["ha_partner"]
		}
	}
	var downs []defchange.NodeDown
	for _, q := range []string{defDownStateQuery, defDownStatusQuery} {
		ser, err := vc.QueryRange(ctx, q, from, to, step)
		if err != nil {
			continue
		}
		for _, x := range ser {
			d := defchange.NodeDown{System: x.Labels["cluster"], Member: x.Labels["node"], Partner: x.Labels["ha_partner"]}
			if d.Partner == "" {
				d.Partner = partner[d.System+"/"+d.Member]
			}
			for _, p := range x.Points {
				if p[1] > 0 && !math.IsNaN(p[1]) {
					d.Times = append(d.Times, p[0])
				}
			}
			downs = append(downs, d)
		}
	}
	if len(downs) == 0 {
		return nil
	}
	return defchange.Takeovers(vers, downs, step)
}

// haTakeovers are the unplanned takeovers that touch the last window,
// cached a minute per window like the EMS read. The read starts 6 hours
// early so the node's version before a takeover at the window's start is
// known.
func (s *Server) haTakeovers(window time.Duration, label string) (from time.Time, step time.Duration, ts []defchange.Takeover) {
	step = defVersionStep
	if window > 24*time.Hour {
		step = 15 * time.Minute
	}
	from = time.Now().Add(-window)
	if s.Metrics == nil {
		return from, step, nil
	}
	ts, _ = s.haCache.get("ha|"+label, func() ([]defchange.Takeover, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		now := time.Now()
		start := now.Add(-window - 6*time.Hour)
		ser, err := s.Metrics.QueryRange(ctx, defNodeVersionQuery, start, now, step)
		if err != nil {
			return nil, err
		}
		var out []defchange.Takeover
		for _, t := range defchange.Unplanned(defTakeovers(ctx, s.Metrics, start, now, step, defONTAPVersions(ser))) {
			if !t.To.Before(now.Add(-window)) {
				out = append(out, t)
			}
		}
		return out, nil
	})
	return from, step, ts
}

// haTakeoverEvents: the unplanned takeovers of the window as ONTAP events
// (category ha), with each one's line by its key.
func (s *Server) haTakeoverEvents(window time.Duration, label string) ([]ontap.Event, map[string]string) {
	from, step, ts := s.haTakeovers(window, label)
	var out []ontap.Event
	text := map[string]string{}
	for _, t := range ts {
		e := haEvent(t, from, step)
		text[e.Key()] = t.Text
		out = append(out, e)
	}
	return out, text
}

// haEvent is a takeover as an ONTAP event.
func haEvent(t defchange.Takeover, from time.Time, step time.Duration) ontap.Event {
	e := ontap.Event{Name: haEventName, Category: haCategory, Severity: "error", Cluster: t.System, Node: t.Object, At: t.From, Active: t.Active}
	if !t.Active {
		e.Cleared = t.To.Add(step) // the first sample up again
	}
	if t.From.Before(from) {
		e.At, e.Before = from, true
	}
	return e
}

// takeoverSignals: an unplanned takeover still on, or given back within the
// last 30 minutes, is an incident signal on its cluster.
func takeoverSignals(evs []ontap.Event, now time.Time, p *pathCache) []incidents.Signal {
	var out []incidents.Signal
	for _, e := range evs {
		if !e.Active && now.Sub(e.Cleared) > 30*time.Minute {
			continue
		}
		subj := []string{"ontap:" + e.Cluster}
		title := "NetApp node " + e.Node + " of " + e.Cluster + " taken over by its HA partner (not an upgrade: version unchanged)"
		if e.Active {
			title += ", still taken over"
		}
		sig := incidents.Signal{Key: "takeover:" + e.Cluster + "/" + e.Node + "@" + e.At.UTC().Format(time.RFC3339),
			Title: title, Severity: "crit", Link: naNodeHref(e.Cluster, e.Node), Element: subj[0], Subjects: subj, Start: e.At,
			Detail: "A failure or a halt, not an upgrade: its partner serves both nodes' LUNs; paths through this node's LIFs are down."}
		if !e.Active {
			sig.Severity = "warn"
		}
		if p != nil {
			sig.Elements = p.elements(subj)
		}
		out = append(out, sig)
	}
	return out
}
