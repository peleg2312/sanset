package metrics

import (
	"sort"
	"sync"
	"time"
)

// SourceNow is what this collector knows about one source's last cycle,
// kept in memory and served on its /status/sources endpoint. The Sources
// page normally reads the same facts from the metrics store
// (sanset_source_last_error_timestamp, sanset_source_breaker_open_until_timestamp,
// sanset_source_last_success_timestamp); with VictoriaMetrics down it falls
// back to this, so a failing source still says why.
type SourceNow struct {
	Source, Instance string
	Kind             string `json:",omitempty"` // failed | partial | config; "" when the last cycle went well
	Error            string `json:",omitempty"` // the reason in plain words
	Detail           string `json:",omitempty"` // the raw error text
	Hint             string `json:",omitempty"` // what to check
	At               int64  `json:",omitempty"` // unix seconds: when that cycle ended
	LastSuccess      int64  `json:",omitempty"` // unix seconds, 0 never
	PausedUntil      int64  `json:",omitempty"` // unix seconds the breaker lets calls out again
}

var (
	nowMu   sync.Mutex
	nowSrcs = map[string]SourceNow{} // "source/instance"
)

func nowKey(source, instance string) string { return source + "/" + instance }

func noteNow(source, instance string, f func(*SourceNow)) {
	nowMu.Lock()
	defer nowMu.Unlock()
	cur := nowSrcs[nowKey(source, instance)]
	cur.Source, cur.Instance = source, instance
	f(&cur)
	nowSrcs[nowKey(source, instance)] = cur
}

// NoteSourceLast records the last success of a cycle (as
// sanset_source_last_success_timestamp does: a good or partial one, but not
// one whose write failed).
func NoteSourceLast(r PullResult, at time.Time) {
	if r.OK || r.Partial && !r.WriteFailed {
		noteNow(r.Source, r.Instance, func(c *SourceNow) { c.LastSuccess = at.Unix() })
	}
}

// NoteSourceError records how a cycle failed; kind "" clears it.
func NoteSourceError(source, instance, kind, reason, detail, hint string, at time.Time) {
	noteNow(source, instance, func(c *SourceNow) {
		c.Kind, c.Error, c.Detail, c.Hint, c.At = kind, reason, detail, hint, 0
		if kind != "" {
			c.At = at.Unix()
		}
	})
}

// NoteSourcePaused records the breaker: until is when it lets calls out (zero: closed).
func NoteSourcePaused(source, instance string, until time.Time) {
	noteNow(source, instance, func(c *SourceNow) {
		c.PausedUntil = 0
		if !until.IsZero() {
			c.PausedUntil = until.Unix()
		}
	})
}

// SourcesNow lists the sources' last-cycle facts, sorted.
func SourcesNow() []SourceNow {
	nowMu.Lock()
	defer nowMu.Unlock()
	out := make([]SourceNow, 0, len(nowSrcs))
	for _, v := range nowSrcs {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		return nowKey(out[i].Source, out[i].Instance) < nowKey(out[j].Source, out[j].Instance)
	})
	return out
}

// forgetNow drops an instance (called by ForgetInstance).
func forgetNow(instance string) {
	nowMu.Lock()
	defer nowMu.Unlock()
	for k, v := range nowSrcs {
		if v.Instance == instance {
			delete(nowSrcs, k)
		}
	}
}
