package metrics

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	maxProblemKeys   = 512
	maxProblemDetail = 300
)

var (
	probMu    sync.Mutex
	probNames = map[string]string{} // source/instance/kind -> current series name
)

// ProblemDetail publishes sanset_source_problem_detail{source,instance,kind,detail}
// = unix time of the latest occurrence, so Settings > Sources can say why a
// source is partly working. One series per source/instance/kind (a new detail
// replaces the old); at most maxProblemKeys kinds are kept, extras are dropped.
func ProblemDetail(source, instance, kind, detail string) {
	if len(detail) > maxProblemDetail {
		detail = detail[:maxProblemDetail] + "..."
	}
	k := source + "/" + instance + "/" + kind
	probMu.Lock()
	defer probMu.Unlock()
	old, had := probNames[k]
	if !had && len(probNames) >= maxProblemKeys {
		return
	}
	name := fmt.Sprintf(`sanset_source_problem_detail{source=%q,instance=%q,kind=%q,detail=%q}`, source, instance, kind, detail)
	if had && old != name {
		Self.UnregisterMetric(old)
	}
	probNames[k] = name
	gauge(name, float64(time.Now().Unix()))
}

// forgetProblems drops the bookkeeping of a removed source's problem series
// (the series themselves left with ForgetInstance): otherwise the 512-key cap
// fills up with sources that are gone and new sources' problems are dropped.
func forgetProblems(instance string) {
	probMu.Lock()
	defer probMu.Unlock()
	for k := range probNames {
		// k is source/instance/kind; the instance may contain a slash itself.
		if _, rest, _ := strings.Cut(k, "/"); strings.HasPrefix(rest, instance+"/") {
			delete(probNames, k)
		}
	}
}
