package metrics

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// sanset_source_problem{source,instance,class,host,partial} = unix time of
// the last cycle that failed (partial="1": it failed only in part, the
// source still answered). One series per source: a new class replaces the
// old one, and a fully good cycle removes it (docs/diagnostics.md). The
// Sources page and Home read it to say why a source is failing or half
// working; Grafana can alert on it.
var (
	problemMu    sync.Mutex
	problemNames = map[string]string{} // source/instance -> current series name
)

// SourceProblem sets the problem series of a source.
func SourceProblem(source, instance, class, host string, partial bool, at time.Time) {
	p := "0"
	if partial {
		p = "1"
	}
	name := fmt.Sprintf(`sanset_source_problem{source=%q,instance=%q,class=%q,host=%q,partial=%q}`, source, instance, class, host, p)
	problemMu.Lock()
	defer problemMu.Unlock()
	k := source + "/" + instance
	if old, ok := problemNames[k]; ok && old != name {
		Self.UnregisterMetric(old)
	}
	problemNames[k] = name
	gauge(name, float64(at.Unix()))
}

// ClearSourceProblem drops the problem series of a source after a good cycle.
func ClearSourceProblem(source, instance string) {
	problemMu.Lock()
	defer problemMu.Unlock()
	k := source + "/" + instance
	if old, ok := problemNames[k]; ok {
		Self.UnregisterMetric(old)
		delete(problemNames, k)
	}
}

// forgetProblems drops the map entries of an instance whose series
// ForgetInstance already unregistered.
func forgetProblems(instance string) {
	problemMu.Lock()
	defer problemMu.Unlock()
	for k := range problemNames {
		if _, inst, _ := strings.Cut(k, "/"); inst == instance {
			delete(problemNames, k)
		}
	}
}
