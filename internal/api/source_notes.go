package api

import (
	"context"
	"log/slog"
	"time"
)

// sourceNote is a collector's plain "why it is not fully working" line for
// one source row (sanset_source_note): level "warn" (answers, but half
// working) or "down" (stopped reporting).
type sourceNote struct{ level, note string }

// sourceNotes reads the notes the collector publishes, keyed source/instance.
// A failed read leaves the rows as the pull numbers say.
func (s *Server) sourceNotes(ctx context.Context, now time.Time) map[string]sourceNote {
	ser, err := s.Metrics.QueryRange(ctx, "max by (source, instance, level, note) (last_over_time(sanset_source_note[10m]))", now, now, time.Minute)
	if err != nil {
		slog.Debug("source notes", "err", err)
		return nil
	}
	return notesFrom(ser)
}

// notesFrom keeps one note per row ("down" over "warn"). Pure, for tests.
func notesFrom(ser []Series) map[string]sourceNote {
	out := map[string]sourceNote{}
	for _, x := range ser {
		l := x.Labels
		if l["note"] == "" || len(x.Points) == 0 {
			continue
		}
		k := l["source"] + "/" + l["instance"]
		if old, ok := out[k]; ok && old.level == "down" {
			continue
		}
		out[k] = sourceNote{level: l["level"], note: l["note"]}
	}
	return out
}

// withNote puts the note on a row: a row the pull numbers call healthy or
// late (a half-read) says why; "down" makes it failing.
func withNote(status, why string, n sourceNote) (string, string) {
	if n.note == "" {
		return status, why
	}
	switch {
	case n.level == "down":
		status = "failing"
	case status == "healthy" || status == "unknown":
		status = "late"
	}
	if why == "" || n.level == "down" || status == "late" {
		return status, n.note
	}
	return status, why + "; " + n.note
}
