// Package probe holds the result of one read-only probe cycle and prints it.
// Each source's Probe method fills a Report; cmd/sanset runs them.
package probe

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
)

// Step is one measured part of a cycle, e.g. "list VMs" or "stats batch 1/37".
type Step struct {
	Name     string        `json:"name"`
	Duration time.Duration `json:"duration_ns"`
	Objects  int           `json:"objects"`
	Calls    int64         `json:"calls"`
	Bytes    int64         `json:"bytes"`
	Err      string        `json:"error,omitempty"`
}

// Report is the whole cycle for one source instance.
type Report struct {
	Source   string            `json:"source"`   // aria | unisphere
	Instance string            `json:"instance"` // config name
	Version  string            `json:"version,omitempty"`
	Started  time.Time         `json:"started"`
	Duration time.Duration     `json:"duration_ns"`
	Deadline time.Duration     `json:"deadline_ns"`
	Objects  int               `json:"objects"`
	Calls    int64             `json:"calls"`
	Bytes    int64             `json:"bytes"`
	Steps    []Step            `json:"steps"`
	Notes    map[string]string `json:"notes,omitempty"`
	Err      string            `json:"error,omitempty"`
	// Reason: Err in plain words (httpx.Why), what to check.
	Reason string `json:"reason,omitempty"`
	// Fields: the field check (docs' assumptions) against the real answers.
	Fields []FieldResult `json:"fields,omitempty"`
	// Harvest: Harvest metrics found in VictoriaMetrics (source "harvest").
	Harvest []MetricCoverage `json:"harvest,omitempty"`
	// Checks: what can only be confirmed on site (versions, clock, limits).
	// A check that is a step of docs/site-day.md starts with its id ("K4 ").
	Checks []Check `json:"checks,omitempty"`
	// Status is the one-line verdict (Summarize): OK, CHECK or FAILED,
	// and Why the reason for CHECK or FAILED.
	Status string `json:"status,omitempty"`
	Why    string `json:"why,omitempty"`
}

// Check levels.
const (
	OK   = "ok"
	Info = "info"
	Warn = "WARN"
)

// Check is one site-day check: a version, a clock, a limit, a known gap.
// docs/site-day.md says what to do for each WARN.
type Check struct {
	Name   string `json:"name"`
	Level  string `json:"level"`
	Detail string `json:"detail"`
}

// Check records a site check.
func (r *Report) Check(level, name, detail string) {
	r.Checks = append(r.Checks, Check{Name: name, Level: level, Detail: detail})
}

// Warns counts WARN checks.
func (r *Report) Warns() int {
	n := 0
	for _, c := range r.Checks {
		if c.Level == Warn {
			n++
		}
	}
	return n
}

// Note records a fact worth keeping (e.g. "arrays": "4").
func (r *Report) Note(k, v string) {
	if r.Notes == nil {
		r.Notes = map[string]string{}
	}
	r.Notes[k] = v
}

// Recorder measures steps against a client's cumulative counters.
type Recorder struct {
	R     *Report
	stats func() (calls, bytes int64)
}

// NewRecorder starts a report.
func NewRecorder(source, instance string, deadline time.Duration, stats func() (int64, int64)) *Recorder {
	return &Recorder{R: &Report{Source: source, Instance: instance, Started: time.Now(), Deadline: deadline}, stats: stats}
}

// Step runs fn, which returns the number of objects it saw, and records it.
func (rec *Recorder) Step(name string, fn func() (int, error)) error {
	c0, b0 := rec.stats()
	t0 := time.Now()
	n, err := fn()
	c1, b1 := rec.stats()
	s := Step{Name: name, Duration: time.Since(t0), Objects: n, Calls: c1 - c0, Bytes: b1 - b0}
	if err != nil {
		s.Err = err.Error()
	}
	rec.R.Steps = append(rec.R.Steps, s)
	return err
}

// Finish totals the report.
func (rec *Recorder) Finish(err error) *Report {
	r := rec.R
	r.Duration = time.Since(r.Started)
	r.Calls, r.Bytes = rec.stats()
	if err != nil {
		r.Err = err.Error()
		r.Reason = httpx.Why(err)
	}
	return r
}

// WriteText prints reports for a person at a terminal.
func WriteText(w io.Writer, reports []*Report) {
	for _, r := range reports {
		status := "ok"
		if r.Err != "" {
			status = "FAILED: " + r.Err
		} else if r.Duration > r.Deadline {
			status = fmt.Sprintf("OVER DEADLINE (%s)", r.Deadline.Round(time.Second))
		}
		fmt.Fprintf(w, "\n== %s %s %s\n", r.Source, r.Instance, r.Version)
		fmt.Fprintf(w, "   %s, %d objects, %d calls, %s, %s\n",
			r.Duration.Round(time.Millisecond), r.Objects, r.Calls, humanBytes(r.Bytes), status)
		if r.Reason != "" && r.Reason != r.Err {
			fmt.Fprintf(w, "   why: %s\n", r.Reason)
		}
		if len(r.Steps) > 0 {
			tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "   step\tduration\tobjects\tcalls\tbytes\terror")
			for _, s := range r.Steps {
				fmt.Fprintf(tw, "   %s\t%s\t%d\t%d\t%s\t%s\n", s.Name, s.Duration.Round(time.Millisecond), s.Objects, s.Calls, humanBytes(s.Bytes), s.Err)
			}
			tw.Flush()
		}
		for _, k := range sortedKeys(r.Notes) {
			fmt.Fprintf(w, "   note %s: %s\n", k, r.Notes[k])
		}
		if len(r.Fields) > 0 {
			n := map[string]int{}
			for _, f := range r.Fields {
				n[f.Status]++
			}
			fmt.Fprintf(w, "   field check: %d found, %d empty, %d MISSING, %d not asked\n", n[Found], n[Empty], n[Missing], n[NotAsked])
			if n[NotAsked] == len(r.Fields) && r.Err != "" {
				// The source did not answer: one line, not one per field.
				fmt.Fprintln(w, "     nothing to check: the source did not answer (see FAILED above)")
				continue
			}
			for _, f := range r.Fields {
				if f.Status != Found {
					fmt.Fprintf(w, "     %-9s %s  (%s)%s\n", f.Status, f.Field, f.Doc, prefixed(" ", f.Detail))
				}
			}
		}
		for _, c := range r.Checks {
			fmt.Fprintf(w, "   check %-4s %s: %s\n", c.Level, c.Name, c.Detail)
		}
		for _, m := range r.Harvest {
			fmt.Fprintf(w, "   %-42s %7d series  missing labels: %s%s\n", m.Name, m.Series, orDash(strings.Join(m.Missing, " ")), prefixed("  found as: ", m.Found)+prefixed("  error: ", m.Err))
		}
	}
}

func prefixed(p, s string) string {
	if s == "" {
		return ""
	}
	return p + s
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func itoa(n int) string { return strconv.Itoa(n) }

func cell(s string) string { return strings.ReplaceAll(strings.ReplaceAll(s, "|", "/"), "\n", " ") }

// WriteMarkdown prints a table to paste into docs/probe-results.md.
func WriteMarkdown(w io.Writer, reports []*Report) {
	fmt.Fprintln(w, "| Source | Instance | Version | Duration | Deadline | Objects | Calls | Bytes | Result |")
	fmt.Fprintln(w, "|---|---|---|---|---|---|---|---|---|")
	for _, r := range reports {
		res := "ok"
		if r.Err != "" {
			res = "failed: " + strings.ReplaceAll(r.Err, "|", "/")
		}
		fmt.Fprintf(w, "| %s | %s | %s | %s | %s | %d | %d | %s | %s |\n", r.Source, r.Instance, r.Version,
			r.Duration.Round(time.Second), r.Deadline.Round(time.Second), r.Objects, r.Calls, humanBytes(r.Bytes), res)
	}

	fmt.Fprintln(w, "\n## Notes")
	for _, r := range reports {
		var lines []string
		for _, s := range r.Steps {
			if s.Err != "" {
				lines = append(lines, fmt.Sprintf("- step %s: %s", s.Name, cell(s.Err)))
			}
		}
		for _, k := range sortedKeys(r.Notes) {
			lines = append(lines, fmt.Sprintf("- %s: %s", k, cell(r.Notes[k])))
		}
		if len(lines) > 0 {
			fmt.Fprintf(w, "\n%s %s\n\n%s\n", r.Source, r.Instance, strings.Join(lines, "\n"))
		}
	}

	var checks []string
	for _, r := range reports {
		for _, c := range r.Checks {
			checks = append(checks, fmt.Sprintf("| %s | %s | %s | %s | %s |", r.Source, r.Instance, cell(c.Name), c.Level, cell(c.Detail)))
		}
	}
	if len(checks) > 0 {
		fmt.Fprintln(w, "\n## Site checks")
		fmt.Fprintln(w, "\nVersions, clocks and limits. What to do for each WARN: docs/site-day.md.")
		fmt.Fprintln(w, "\n| Source | Instance | Check | Level | Detail |")
		fmt.Fprintln(w, "|---|---|---|---|---|")
		fmt.Fprintln(w, strings.Join(checks, "\n"))
	}

	if fields := MergeFields(reports); len(fields) > 0 {
		fmt.Fprintln(w, "\n## Field check")
		fmt.Fprintln(w, "\nEvery field a parser relies on, against the real answers. found: has a value. empty: key there, no value.")
		fmt.Fprintln(w, "MISSING: the call answered without it. not asked: the call failed or is not used in this mode.")
		fmt.Fprintln(w, "\n| Source | Field | Assumed in | Result |")
		fmt.Fprintln(w, "|---|---|---|---|")
		for _, f := range fields {
			fmt.Fprintf(w, "| %s | `%s` | %s | %s%s |\n", f.Source, cell(f.Field), cell(f.Doc), f.Status, prefixed(": ", cell(f.Detail)))
		}
	}

	for _, r := range reports {
		if len(r.Harvest) == 0 {
			continue
		}
		fmt.Fprintln(w, "\n## Harvest metrics in VictoriaMetrics")
		fmt.Fprintln(w, "\n| Metric | Series | Labels present | Labels missing | Assumed in |")
		fmt.Fprintln(w, "|---|---|---|---|---|")
		for _, m := range r.Harvest {
			miss := orDash(strings.Join(m.Missing, " "))
			if m.Err != "" {
				miss += " (error: " + cell(m.Err) + ")"
			}
			fmt.Fprintf(w, "| `%s` | %d | %s | %s | %s |\n", m.Name+prefixed(" found as ", m.Found), m.Series, orDash(strings.Join(m.Present, " ")), miss, m.Doc)
		}
	}
}

// WriteJSON prints machine-readable reports.
func WriteJSON(w io.Writer, reports []*Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(reports)
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}
