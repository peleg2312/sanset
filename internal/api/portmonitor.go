package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/topology"
)

// MDS port-monitor policy audit (docs/port-monitor.md):
//
//	GET /api/fabric/portmonitor?switch=&fabric=A|B&severity=crit|warn|info&site=
//
// Computed by the collector at each topology build from the newest config
// backup of every switch (pmon_* tables); this only filters. Fix lines are
// text for the engineer: SANset applies nothing.

type pmonRefRow struct {
	Counter string           `json:"counter"`
	Edge    mds.PMonRefValue `json:"edge"`
	Core    mds.PMonRefValue `json:"core"`
}

type pmonSwitchRow struct {
	Switch      string         `json:"switch"`
	Fabric      string         `json:"fabric"`
	Release     string         `json:"release"`
	Twin        string         `json:"twin"`
	Edge        string         `json:"edge"`
	Core        string         `json:"core"`
	Enabled     bool           `json:"enabled"`
	Slowport    map[string]int `json:"slowport"`
	FPM         bool           `json:"fpm"` // FPIN, DIRL or congestion isolation lines present
	Crit        int            `json:"crit"`
	Warn        int            `json:"warn"`
	Info        int            `json:"info"`
	TopFindings []string       `json:"top"` // first two crit/warn texts
}

type pmonResp struct {
	Available bool              `json:"available"`
	Note      string            `json:"note"`
	Source    string            `json:"source"`
	SourceURL string            `json:"source_url"`
	Overrides int               `json:"overrides"`
	SlowportM int               `json:"slowport_ms"`
	Reference []pmonRefRow      `json:"reference"`
	Switches  []pmonSwitchRow   `json:"switches"`
	Findings  []mds.PMonFinding `json:"findings"`
	Counts    map[string]int    `json:"counts"` // crit, warn, info over the filtered switches (before the severity filter)
	Detail    *mds.PMonSwitch   `json:"detail,omitempty"`
	Total     int               `json:"total"`
}

type pmonCached struct {
	sws []*mds.PMonSwitch
	ref *mds.PMonReference
}

func (s *Server) portMonitor(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	q := r.URL.Query()
	site, err := siteParam(w, r, t)
	if err != nil {
		return nil, err
	}
	v, err := s.pageCache.get(t, "portmonitor", func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		sws, ref, err := t.PortMonitorAudit(ctx)
		return &pmonCached{sws, ref}, err
	})
	if err != nil {
		return nil, err
	}
	c := v.(*pmonCached)
	return pmonFilter(c, q.Get("switch"), strings.ToUpper(q.Get("fabric")), q.Get("severity"), site, nameSitesOf(r, t), t.HasPortMonitor(r.Context())), nil
}

func pmonFilter(c *pmonCached, sw, fabric, sev, site string, sites map[string]string, has bool) *pmonResp {
	out := &pmonResp{Reference: []pmonRefRow{}, Switches: []pmonSwitchRow{}, Findings: []mds.PMonFinding{},
		Counts: map[string]int{"crit": 0, "warn": 0, "info": 0}, Source: mds.PMonRefSource, SourceURL: mds.PMonRefURL}
	if !has {
		out.Note = "This snapshot was built before the port-monitor audit (SANset upgrade pending)."
		return out
	}
	if c.ref != nil {
		out.Overrides, out.SlowportM = c.ref.Overrides, c.ref.SlowportMs
		seen := map[string]bool{}
		for _, t := range []string{"edge", "core"} {
			for _, n := range c.ref.Counters(t) {
				if !seen[n] {
					seen[n] = true
					out.Reference = append(out.Reference, pmonRefRow{Counter: n, Edge: c.ref.Ref["edge"][n], Core: c.ref.Ref["core"][n]})
				}
			}
		}
	}
	if len(c.sws) == 0 {
		out.Note = "No running-config copy yet: the audit reads the daily config backup (docs/config-backup.md)."
		return out
	}
	out.Available = true
	for _, x := range c.sws {
		if sw != "" && x.Switch != sw || fabric != "" && x.Fabric != fabric {
			continue
		}
		if at := sites[x.Switch]; site != "" && at != "" && at != site {
			continue
		}
		row := pmonSwitchRow{Switch: x.Switch, Fabric: x.Fabric, Release: x.Release, Twin: x.Twin, Edge: x.Edge, Core: x.Core,
			Crit: x.Crit, Warn: x.Warn, Info: x.Info, Slowport: map[string]int{}, TopFindings: []string{}}
		if x.Config != nil {
			row.Enabled, row.FPM = x.Config.Enabled, len(x.Config.FPM) > 0
			if x.Config.Slowport != nil {
				row.Slowport = x.Config.Slowport
			}
		}
		for _, f := range x.Findings {
			out.Counts[f.Severity]++
			if f.Severity != "info" && len(row.TopFindings) < 2 {
				row.TopFindings = append(row.TopFindings, f.Text)
			}
			if sev == "" || f.Severity == sev {
				if f.Fix == nil {
					f.Fix = []string{}
				}
				out.Findings = append(out.Findings, f)
			}
		}
		out.Switches = append(out.Switches, row)
		if sw != "" {
			out.Detail = x
		}
	}
	out.Total = len(out.Findings)
	if len(out.Findings) > 500 {
		out.Findings = out.Findings[:500]
	}
	return out
}
