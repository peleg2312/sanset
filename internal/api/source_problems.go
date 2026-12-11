package api

import (
	"context"
	"log/slog"
	"regexp"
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
		// A few download rows left out or repaired: the map is complete enough, not "late".
		if infoKinds[l["kind"]] || l["kind"] == "download_data" && (strings.Contains(l["detail"], "left out") || strings.Contains(l["detail"], "kept") || strings.Contains(l["detail"], "read as empty")) {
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
	// A line that only repeats the cycle error already in the reason is no new fact.
	var kept []string
	for _, l := range lines {
		if rest := l[strings.Index(l, ": ")+2:]; strings.Contains(l, ": ") && len(rest) > 30 && strings.Contains(why, firstPart(rest)) {
			continue
		}
		kept = append(kept, l)
	}
	if lines = kept; len(lines) == 0 {
		return status, why
	}
	degraded := false
	for _, l := range lines {
		degraded = degraded || !strings.HasPrefix(l, "note: ")
	}
	if degraded && (status == "healthy" || status == "unknown") {
		status = "late"
	}
	txt := strings.Join(lines, "; ")
	if degraded { // notes alone: the source works, so it is not "partly working"
		txt = "partly working: " + txt
	}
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
	"stats_refused": true, "objects_absent": true, "stat_key_empty": true, "stat_key_alias": true, "vc_unmapped": true, "class_refused_kept": true, "harvest_read": true,
	// Optional fields or another address form: the read itself worked.
	"sg_reduction_fields_refused": true, "perf_enhanced_missing": true, "volumes_enhanced_missing": true, "array_remote": true,
	// An optional MDS read (licence usage) in a layout SANset cannot read: the switch itself is read.
	"optional_unread": true,
	// PowerMax telemetry: the stream stopped or did not start, Unisphere was read instead (no gap).
	"telemetry_fallback": true, "telemetry_waiting": true, "telemetry_unmapped": true,
}

// firstPart is text up to its first " [" or "; ": the error itself, without
// the bracketed hint or the follow-on clause, to find it again in a reason.
func firstPart(s string) string {
	for _, sep := range []string{" [", "; "} {
		if i := strings.Index(s, sep); i > 0 {
			s = s[:i]
		}
	}
	return s
}

var bodyRe = regexp.MustCompile(`: \{[^}]*\}`)

var hintRe = regexp.MustCompile(` \[[^\]]*\]`)

// tidyWhy keeps a source's reason readable: bracketed hints and the raw
// answer body (the full text stays in ErrorDetail and the row's Check line),
// at most 200 characters cut at a word.
func tidyWhy(s string) string {
	s = hintRe.ReplaceAllString(s, "")
	s = bodyRe.ReplaceAllString(s, "")
	const max = 200
	if len([]rune(s)) <= max {
		return s
	}
	r := []rune(s)[:max]
	if i := strings.LastIndexAny(string(r), " ;,"); i > max/2 {
		return strings.TrimRight(string(r[:i]), " ;,:") + "..."
	}
	return string(r) + "..."
}
