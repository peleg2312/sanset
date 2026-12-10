package metrics

import (
	"sort"
	"sync"
	"time"
)

// SourceNow is what this collector knows about one source's last cycle,
// kept in memory and served on its /status/sources endpoint. The Sources
// page normally reads the same facts from the metrics store
// (sanset_source_problem_info, sanset_source_failure_timestamp, ...); with
// VictoriaMetrics down it falls back to this, so a failing source still says
// why. Kind is an httpx.Explain kind: the plain text and hint come from
// httpx (KindText, SourceHint), not from a second copy here.
type SourceNow struct {
	Source, Instance string
	Kind             string `json:",omitempty"` // failure kind of the last failed cycle ("" if it went well)
	Problem          string `json:",omitempty"` // the cycle's short reason (what sanset_source_problem_info says)
	Error            string `json:",omitempty"` // the error in words (ErrorReason)
	At               int64  // unix seconds: when that cycle ended
	OK, Partial      bool
	LastSuccess      int64 `json:",omitempty"` // unix seconds, 0 never
	CircuitOpen      bool  `json:",omitempty"` // breaker open: cycles are skipped
	CircuitUntil     int64 `json:",omitempty"` // unix seconds it closes again
}

var (
	nowMu   sync.Mutex
	nowSrcs = map[string]SourceNow{} // "source/instance"
)

func nowKey(source, instance string) string { return source + "/" + instance }

// NoteSourceNow records the outcome of a source's cycle. An error-free
// cycle clears the failure fields; last success moves on a good or partial
// one (as sanset_source_last_success_timestamp does).
func NoteSourceNow(r PullResult, kind string, err error, at time.Time) {
	nowMu.Lock()
	defer nowMu.Unlock()
	cur := nowSrcs[nowKey(r.Source, r.Instance)]
	cur.Source, cur.Instance = r.Source, r.Instance
	cur.Kind, cur.Problem, cur.Error = kind, r.Reason, ""
	if err != nil {
		cur.Error = ErrorReason(err)
	}
	cur.At, cur.OK, cur.Partial = at.Unix(), r.OK, r.Partial && !r.OK
	if r.OK || (r.Partial && !r.WriteFailed) {
		cur.LastSuccess = at.Unix()
	}
	nowSrcs[nowKey(r.Source, r.Instance)] = cur
}

// NoteCircuit records the breaker state of a source.
func NoteCircuit(source, instance string, open bool, until time.Time) {
	nowMu.Lock()
	defer nowMu.Unlock()
	cur := nowSrcs[nowKey(source, instance)]
	cur.Source, cur.Instance, cur.CircuitOpen, cur.CircuitUntil = source, instance, open, 0
	if open {
		cur.CircuitUntil = until.Unix()
	}
	nowSrcs[nowKey(source, instance)] = cur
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
