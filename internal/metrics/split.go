package metrics

import (
	"strconv"
	"strings"
)

// DefaultMaxQueryLen is the longest query SANset sends in one piece.
// VictoriaMetrics refuses a query over -search.maxQueryLen (16 KiB by
// default) with "too long query": a site's own VictoriaMetrics keeps that
// default, and the API builds selectors of hundreds of VM, storage group
// or volume names (500 VM FQDNs with escaped dots are over 20 KB). Such a
// query is cut into a few shorter ones (splitQuery).
const DefaultMaxQueryLen = 16000

// maxQueryParts bounds the queries one long query is cut into.
const maxQueryParts = 32

// aggrOps are the PromQL and MetricsQL aggregations: an aggregation over a
// part of the values of a label gives the same answer as over all of them
// only when it keeps that label (by (..., label, ...)).
var aggrOps = map[string]bool{
	"sum": true, "min": true, "max": true, "avg": true, "group": true, "stddev": true, "stdvar": true,
	"count": true, "count_values": true, "bottomk": true, "topk": true, "quantile": true, "quantiles": true,
	"any": true, "median": true, "mode": true, "distinct": true, "geomean": true, "histogram": true,
	"limitk": true, "mad": true, "outliersk": true, "outliers_mad": true, "outliers_iqr": true, "share": true,
	"sum2": true, "zscore": true, "absent": true, "scalar": true, "vector": true,
}

// splitQuery cuts q, when it is longer than limit, into queries that each
// select a part of the values of one long label=~"a|b|c" matcher (the
// API's metricRE lists). It cuts only when every aggregation in q keeps
// that label (by (..., label)), so the parts' series are disjoint and
// together are exactly q's answer. A query it cannot cut safely, or not
// into at most maxQueryParts parts, is returned whole.
func splitQuery(q string, limit int) []string {
	if limit <= 0 || len(q) <= limit {
		return []string{q}
	}
	parts := splitOnce(q, limit)
	if len(parts) <= 1 {
		return []string{q}
	}
	var out []string
	for _, p := range parts {
		if len(p) > limit { // another long list (vc and vm both long): cut that too
			sub := splitOnce(p, limit)
			if len(sub) <= 1 {
				return []string{q}
			}
			out = append(out, sub...)
		} else {
			out = append(out, p)
		}
		if len(out) > maxQueryParts {
			return []string{q}
		}
	}
	return out
}

// reMatcher is one label=~"literal" in a query.
type reMatcher struct {
	label, lit string // lit is the quoted literal as written
}

// splitOnce cuts q on its longest splittable matcher; nil when none.
func splitOnce(q string, limit int) []string {
	var best reMatcher
	var bestAlts []string
	var bestPrefix string
	for _, m := range regexMatchers(q) {
		if len(m.lit) <= len(best.lit) || m.label == "__name__" || !keepsLabel(q, m.label) {
			continue
		}
		re, err := strconv.Unquote(m.lit)
		if err != nil {
			continue
		}
		prefix, alts := topAlternatives(re)
		if len(alts) < 2 {
			continue
		}
		best, bestAlts, bestPrefix = m, alts, prefix
	}
	if best.lit == "" {
		return nil
	}
	whole := best.label + "=~" + best.lit
	n := strings.Count(q, whole)
	if n == 0 {
		return nil
	}
	room := limit - (len(q) - n*len(whole))
	var out []string
	var cur []string
	flush := func() {
		if len(cur) > 0 {
			lit := strconv.Quote(bestPrefix + strings.Join(cur, "|"))
			out = append(out, strings.ReplaceAll(q, whole, best.label+"=~"+lit))
			cur = nil
		}
	}
	size := func(alts []string) int {
		return n * (len(best.label) + 2 + len(strconv.Quote(bestPrefix+strings.Join(alts, "|"))))
	}
	for _, a := range bestAlts {
		if len(cur) > 0 && size(append(cur[:len(cur):len(cur)], a)) > room {
			flush()
		}
		cur = append(cur, a)
		if len(out) > maxQueryParts {
			return nil
		}
	}
	flush()
	return out
}

// regexMatchers lists the label=~"..." matchers (double-quoted) inside
// the {...} of q.
func regexMatchers(q string) []reMatcher {
	var out []reMatcher
	depth := 0
	for i := 0; i < len(q); i++ {
		switch c := q[i]; c {
		case '\'', '`':
			i = skipQuoted(q, i)
		case '"':
			i = skipQuoted(q, i)
		case '{':
			depth++
		case '}':
			depth--
		case '=':
			if depth <= 0 || i+2 >= len(q) || q[i+1] != '~' {
				continue
			}
			j := i
			for j > 0 && (q[j-1] == ' ' || q[j-1] == '\t') {
				j--
			}
			k := j
			for k > 0 && isIdent(q[k-1]) {
				k--
			}
			label := q[k:j]
			s := i + 2
			for s < len(q) && (q[s] == ' ' || q[s] == '\t') {
				s++
			}
			if label == "" || s >= len(q) || q[s] != '"' {
				continue
			}
			e := skipQuoted(q, s)
			if e >= len(q) {
				return out
			}
			lit := q[s : e+1]
			// Normalise "label =~ lit" to "label=~lit" only when written so.
			if q[k:e+1] == label+"=~"+lit {
				out = append(out, reMatcher{label, lit})
			}
			i = e
		}
	}
	return out
}

// keepsLabel reports whether every aggregation in q groups by label (the
// "agg by (...) (" form) and q has no "without": cutting the values of
// label then cuts the answer into disjoint series.
func keepsLabel(q string, label string) bool {
	for i := 0; i < len(q); i++ {
		ch := q[i]
		switch {
		case ch == '"' || ch == '\'' || ch == '`':
			i = skipQuoted(q, i)
			continue
		case ch == '{':
			i = skipGroup(q, i, '{', '}')
			continue
		case ch == '[':
			i = skipGroup(q, i, '[', ']')
			continue
		}
		if !isIdent(ch) || (i > 0 && isIdent(q[i-1])) {
			continue
		}
		j := i
		for j < len(q) && isIdent(q[j]) {
			j++
		}
		w := strings.ToLower(q[i:j])
		i = j - 1
		if w == "without" {
			return false
		}
		if !aggrOps[w] {
			continue
		}
		k := skipSpace(q, j)
		if k < len(q) && q[k] != '(' && !isIdent(q[k]) {
			continue // a label or metric named like an aggregation
		}
		if !strings.HasPrefix(strings.ToLower(q[k:]), "by") {
			if k < len(q) && q[k] == '(' {
				return false // no by: the aggregation folds the label away
			}
			continue
		}
		k = skipSpace(q, k+2)
		if k >= len(q) || q[k] != '(' {
			return false
		}
		end := skipGroup(q, k, '(', ')')
		if end >= len(q) {
			return false
		}
		found := false
		for _, l := range strings.Split(q[k+1:end], ",") {
			found = found || strings.TrimSpace(l) == label
		}
		if !found {
			return false
		}
		i = end
	}
	return true
}

func skipSpace(q string, i int) int {
	for i < len(q) && (q[i] == ' ' || q[i] == '\t' || q[i] == '\n' || q[i] == '\r') {
		i++
	}
	return i
}

// topAlternatives splits a regex at its top-level "|": a leading flag
// group such as (?i) is returned as prefix, to put before every part.
// Alternatives inside groups or classes are not split.
func topAlternatives(re string) (prefix string, alts []string) {
	if strings.HasPrefix(re, "(?") {
		if e := strings.IndexByte(re, ')'); e > 0 && !strings.ContainsAny(re[2:e], ":(") {
			prefix, re = re[:e+1], re[e+1:]
		}
	}
	depth, start := 0, 0
	for i := 0; i < len(re); i++ {
		switch re[i] {
		case '\\':
			i++
		case '[':
			for i++; i < len(re) && re[i] != ']'; i++ {
				if re[i] == '\\' {
					i++
				}
			}
		case '(':
			depth++
		case ')':
			depth--
		case '|':
			if depth == 0 {
				alts = append(alts, re[start:i])
				start = i + 1
			}
		}
	}
	if depth != 0 {
		return "", nil
	}
	return prefix, append(alts, re[start:])
}
