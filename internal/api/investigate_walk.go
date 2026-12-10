package api

// The graph walk as one more piece of evidence in an investigation
// (docs/graph-rca.md): the incident's VMs, or the slow VMs of the window.

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// walkEvidence adds "Likely causes (graph walk)": the walk over the
// incident under investigation, else over the window's slow VMs.
func (p *packer) walkEvidence(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	a := map[string]any{}
	switch {
	case len(p.in.Request.Incident) > 0 && len(p.in.Incidents) > 0 && p.in.Incidents[0] == p.in.Request.Incident:
		a["incident"] = p.in.Request.Incident
	default:
		w := p.in.Window
		a["window"] = contWindow(w.Duration())
		if !p.isNow {
			a["end"] = w.To.UTC().Format(time.RFC3339)
		}
	}
	p.note("Ranking likely causes (graph walk)")
	p.get(ctx, "Likely causes (graph walk)", "rank_causes", a, "/vms?slow=1", walkLines)
}

// walkLines is the verdict and the first three causes.
func walkLines(v any) []string {
	var w walkResp
	b, err := json.Marshal(v)
	if err != nil || json.Unmarshal(b, &w) != nil {
		return nil
	}
	lines := []string{w.Verdict}
	for _, c := range w.Causes[:min(3, len(w.Causes))] {
		lines = append(lines, fmt.Sprintf("#%d (%.0f%%) %s", c.Rank, 100*c.Score, c.Text))
	}
	return lines
}
