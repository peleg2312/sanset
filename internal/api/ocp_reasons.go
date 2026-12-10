package api

import (
	"context"
	"slices"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

// SourceResult is how a source's last cycle ended (partial or failed) and why.
type SourceResult struct {
	Status string // partial, failed
	Reason string
}

// ocpWithReasons copies a cached OpenShift summary and adds what is live:
// why each cluster's last read failed or was partial (the Sources page's
// Error and ErrorKind, from sanset_source_last_error_timestamp), and every configured cluster this snapshot does not have
// at all (added after the build, or never read), so no cluster is silently
// missing from the page.
func (s *Server) ocpWithReasons(sum *topology.OCPSummary) *topology.OCPSummary {
	out := *sum
	out.Clusters = slices.Clone(sum.Clusters)
	out.Unread = slices.Clone(sum.Unread)
	res := map[string]SourceResult{}
	if src, err := s.srcCache.get("all", func() (*sourcesResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return s.loadSources(ctx, time.Now()), nil
	}); err == nil && src != nil {
		for _, st := range src.Sources {
			if st.Type == config.TypeOCP && st.Error != "" {
				status := "failed" // failed or config (could not start)
				if st.ErrorKind == "partial" {
					status = "partial"
				}
				res[st.Name] = SourceResult{Status: status, Reason: st.Error}
			}
		}
	}
	seen := map[string]bool{}
	for i := range out.Clusters {
		c := &out.Clusters[i]
		seen[c.Name] = true
		if r, ok := res[c.Name]; ok && r.Status != "ok" {
			c.Result, c.Reason = r.Status, r.Reason
		}
	}
	for i := range out.Unread {
		u := &out.Unread[i]
		seen[u.Name] = true
		if r, ok := res[u.Name]; ok && r.Status != "ok" {
			u.Result, u.Reason = r.Status, r.Reason
		}
	}
	for _, src := range s.sourceList() {
		if src.Type != config.TypeOCP || seen[src.Name] {
			continue
		}
		u := topology.OCPUnread{Name: src.Name, Why: "not in this snapshot yet (added since the last build, or not read yet)"}
		if r, ok := res[src.Name]; ok && r.Status != "ok" {
			u.Result, u.Reason = r.Status, r.Reason
		}
		out.Unread = append(out.Unread, u)
	}
	return &out
}
