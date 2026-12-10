package api

import (
	"context"
	"log/slog"
	"sort"
	"strings"
	"time"
)

// sourceProblems reads the problem kinds each source hit in the last hour
// (sanset_source_problem_detail, value = unix time of the latest one), keyed
// source/instance. One query; a failed read leaves rows as they are.
func (s *Server) sourceProblems(ctx context.Context, now time.Time) map[string][]string {
	ser, err := s.Metrics.QueryRange(ctx, "max by (source, instance, kind, detail) (last_over_time(sanset_source_problem_detail[1h]))", now, now, time.Minute)
	if err != nil {
		slog.Debug("source problems", "err", err)
		return nil
	}
	return problemsFrom(ser, now)
}

// problemsFrom keeps, per row, one short line per kind seen within the hour,
// newest first, at most 3. Pure, for tests.
func problemsFrom(ser []Series, now time.Time) map[string][]string {
	type item struct {
		at   float64
		text string
	}
	by := map[string][]item{}
	cut := float64(now.Add(-time.Hour).Unix())
	for _, x := range ser {
		n := len(x.Points)
		if n == 0 || x.Points[n-1][1] < cut {
			continue
		}
		l := x.Labels
		text := strings.ReplaceAll(l["kind"], "_", " ")
		if infoKinds[l["kind"]] {
			text = "note: " + text
		}
		if d := l["detail"]; d != "" {
			text += ": " + d
		}
		k := l["source"] + "/" + l["instance"]
		by[k] = append(by[k], item{x.Points[n-1][1], text})
	}
	out := map[string][]string{}
	for k, it := range by {
		sort.Slice(it, func(i, j int) bool { return it[i].at > it[j].at })
		if len(it) > 3 {
			it = it[:3]
		}
		for _, x := range it {
			out[k] = append(out[k], x.text)
		}
	}
	return out
}

// withProblems marks a row the pull numbers call healthy "late" (partly
// working) and adds the problem lines to its reason.
func withProblems(status, why string, lines []string) (string, string) {
	if len(lines) == 0 {
		return status, why
	}
	degraded := false
	for _, l := range lines {
		degraded = degraded || !strings.HasPrefix(l, "note: ")
	}
	if degraded && (status == "healthy" || status == "unknown") {
		status = "late"
	}
	txt := "partly working: " + strings.Join(lines, "; ")
	if why == "" {
		return status, txt
	}
	return status, why + "; " + txt
}

// infoKinds are problems where the source still works: a few items left
// out, a session renewed, an answer repaired. They are listed on the row
// but do not mark it "late" (a site with a few odd items every cycle would
// otherwise never look healthy).
var infoKinds = map[string]bool{
	"bad_items": true, "json_repaired": true, "xml_cleaned": true, "stats_unreadable": true,
	"perf_values_unreadable": true, "volume_values_unreadable": true, "vhba_skipped": true,
	"vhba_duplicate": true, "inventory_item": true, "harvest_bad_lines": true, "session_expired": true,
	"stats_refused": true, "stat_key_empty": true, "stat_key_alias": true, "vc_unmapped": true, "class_refused_kept": true, "harvest_read": true,
}
