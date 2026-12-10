package grafana

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/VictoriaMetrics/metricsql"
)

// emittedSource is every non-test Go file outside this package, as one string.
func emittedSource(t *testing.T) string {
	t.Helper()
	var sb strings.Builder
	err := filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || strings.Contains(p, "internal/grafana") || strings.Contains(p, "internal/demo") {
			return err
		}
		b, err := os.ReadFile(p)
		sb.Write(b)
		sb.WriteByte('\n')
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return sb.String()
}

// TestExprsParseAndNamesEmitted parses every rule and dashboard query with
// MetricsQL (the engine that evaluates them in VictoriaMetrics) and checks
// that each sanset_* metric name is written by the code as a whole name
// (not just as the start of a longer one) and that each label a selector
// filters on appears in the code next to that name.
func TestExprsParseAndNamesEmitted(t *testing.T) {
	src := emittedSource(t)
	for _, q := range exprs() {
		// Dashboard variables and panels use $-macros; make them parseable.
		q = regexp.MustCompile(`\[\$\{?[a-zA-Z_]+\}?\]`).ReplaceAllString(q, "[5m]")
		q = regexp.MustCompile(`\$\{?[a-zA-Z_]+\}?`).ReplaceAllString(q, "x")
		if strings.HasPrefix(q, "label_values(") { // Grafana variable query, not PromQL
			q = strings.TrimSuffix(strings.TrimPrefix(q, "label_values("), ")")
			q = q[:strings.LastIndex(q, ",")]
		}
		e, err := metricsql.Parse(q)
		if err != nil {
			t.Errorf("does not parse: %v\n%s", err, q)
			continue
		}
		metricsql.VisitAll(e, func(n metricsql.Expr) {
			me, ok := n.(*metricsql.MetricExpr)
			if !ok {
				return
			}
			for _, fs := range me.LabelFilterss {
				name := ""
				for _, f := range fs {
					if f.Label == "__name__" {
						name = f.Value
					}
				}
				if !strings.HasPrefix(name, "sanset_") {
					continue
				}
				if !regexp.MustCompile(`["` + "`" + `]` + name + `[^a-z0-9_]`).MatchString(src) {
					t.Errorf("%s is not a metric SANset writes: %s", name, q)
					continue
				}
				for _, f := range fs {
					if f.Label == "__name__" {
						continue
					}
					if !strings.Contains(src, f.Label) {
						t.Errorf("%s: label %q appears nowhere in SANset code", name, f.Label)
					}
				}
			}
		})
	}
}
