// Package probe holds the result of one read-only probe cycle and prints it.
// Each source's Probe method fills a Report; cmd/sanset runs them.
package probe

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"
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
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "   step\tduration\tobjects\tcalls\tbytes\terror")
		for _, s := range r.Steps {
			fmt.Fprintf(tw, "   %s\t%s\t%d\t%d\t%s\t%s\n", s.Name, s.Duration.Round(time.Millisecond), s.Objects, s.Calls, humanBytes(s.Bytes), s.Err)
		}
		tw.Flush()
		for k, v := range r.Notes {
			fmt.Fprintf(w, "   note %s: %s\n", k, v)
		}
	}
}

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
