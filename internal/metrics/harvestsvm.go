package metrics

import (
	"regexp"
	"strings"
)

// Some Harvest releases and hand-written templates export the SVM as the
// label "vserver", not "svm" (Harvest's own templates rename it with
// "^vserver => svm"). Every NetApp read in the API groups by svm. The query
// layer makes both work, in this one place, for queries on Harvest metrics:
//
//  1. A label list (by, without, on, ignoring, group_left, group_right) that
//     names svm also names vserver, so a series with only vserver keeps that
//     label through the aggregation. A series with svm has no vserver label
//     (empty), so the grouping is the same as before: nothing is doubled and
//     only one query is sent.
//  2. In every answer series with an empty svm and a vserver get svm=vserver,
//     so the callers' keys (cluster, svm, volume) hold.
//
// Why not label_replace(<expr>, "svm", "$1", "vserver", "(.+)")? It takes an
// instant vector and gives one back: it cannot wrap a selector that carries a
// range ("lun_total_ops[15m]" inside avg_over_time) and, applied to the whole
// query, it runs after the aggregation that already dropped vserver. Its
// semantics (VictoriaMetrics MetricsQL docs, label_replace: "replaces the
// regexp matches of src_label with dst_label ... if the regex does not match
// the series is left as is") are what normalizeSVM does on the answer.
// Matchers on svm (svm="x") are not rewritten: the API selects by cluster and
// volume and checks the key (naLUNSel).

var labelListRE = regexp.MustCompile(`\b(by|without|on|ignoring|group_left|group_right)(\s*)\(([^()]*)\)`)

// HarvestSVMQuery makes a query on Harvest metrics keep the vserver label
// wherever it keeps svm. Other queries pass unchanged.
func HarvestSVMQuery(q string) string {
	if !strings.Contains(q, "svm") || !IsHarvestQuery(q) {
		return q
	}
	return labelListRE.ReplaceAllStringFunc(q, func(m string) string {
		sub := labelListRE.FindStringSubmatch(m)
		labels := strings.Split(sub[3], ",")
		has, svmAt := map[string]bool{}, -1
		for i, l := range labels {
			l = strings.TrimSpace(l)
			has[l] = true
			if l == "svm" {
				svmAt = i
			}
		}
		if svmAt < 0 || has["vserver"] {
			return m
		}
		out := append([]string(nil), labels[:svmAt+1]...)
		out = append(out, " vserver")
		out = append(out, labels[svmAt+1:]...)
		return sub[1] + sub[2] + "(" + strings.Join(out, ",") + ")"
	})
}

// normalizeSVM sets svm from vserver on series that have no svm.
func normalizeSVM(ser []Series) {
	for _, s := range ser {
		if v := s.Labels["vserver"]; v != "" && s.Labels["svm"] == "" {
			s.Labels["svm"] = v
		}
	}
}
