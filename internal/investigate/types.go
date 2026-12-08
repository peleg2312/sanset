// Package investigate holds the investigation agent's parts that need no
// SANset internals: what an investigation is, the time-window parser, the
// guardrail check and the shared store. The context pack and the model loop
// live in internal/api (investigate.go), which owns the tools.
//
// An investigation answers one complaint ("payroll slow since Tuesday,
// worst at 02:00"), one incident or one object over a past window. Code
// gathers the evidence (the context pack); a model, when there is one,
// forms hypotheses and tests them with SANset's read-only tools; code then
// keeps only what the evidence shows (Check). Nothing is ever changed on
// any system: next steps are advice.
package investigate

import "time"

// Request is what to investigate. One of Incident, Text or Object is set.
type Request struct {
	Incident string `json:",omitempty"` // incident id
	Text     string `json:",omitempty"` // a pasted ticket or complaint
	// Object: kind vm|host|lun|sg|switch|pf-volume and its name (vc/name,
	// naa, array/sg, switch, system/volume).
	Kind string `json:",omitempty"`
	Name string `json:",omitempty"`
	VC   string `json:",omitempty"`
	// From, To bound the window (RFC 3339). Empty: parsed from Text, the
	// incident's span, or the last 3 hours.
	From string `json:",omitempty"`
	To   string `json:",omitempty"`
	By   string `json:",omitempty"` // who asked (user, "schedule", MCP client)
}

// Object is one thing the investigation looks at, resolved by search.
type Object struct {
	Kind string // vm | host | lun | sg | switch | port | pf-volume | array | ...
	Name string // as SANset shows it
	VC   string `json:",omitempty"`
	Ref  string `json:",omitempty"` // element key (vm:vc/name, sg:array/sg) or page link
	Link string `json:",omitempty"` // SANset page
}

// Window is the time span looked at, with the worst moment when known.
type Window struct {
	From, To time.Time
	Focus    *time.Time `json:",omitempty"` // "worst at 02:00"
	Said     string     `json:",omitempty"` // the words it was read from
	Guessed  bool       `json:",omitempty"` // no time in the text: the default window
}

// Duration is the window's length.
func (w Window) Duration() time.Duration { return w.To.Sub(w.From) }

// Evidence is one tool answer: from the context pack (P1, P2...) or a
// tool the model called (T1, T2...).
type Evidence struct {
	ID    string
	Title string
	Tool  string         `json:",omitempty"`
	Args  map[string]any `json:",omitempty"`
	Link  string         `json:",omitempty"` // SANset page or chart that shows it
	// Lines are the key facts, written by SANset code from the answer.
	Lines []string `json:",omitempty"`
	// Text is the answer as the model read it (cut for storage).
	Text  string `json:",omitempty"`
	Error string `json:",omitempty"`
	Ms    int64  `json:",omitempty"`
}

// Hypothesis statuses.
const (
	Supported = "supported"
	RuledOut  = "ruled_out"
	Unknown   = "unknown"
)

// Areas a hypothesis is about.
var Areas = []string{"array", "fabric", "host", "workload", "change", "other"}

// Hypothesis is one possible cause, tested against evidence. Parent makes
// the tree ("" = top level).
type Hypothesis struct {
	ID       string
	Parent   string `json:",omitempty"`
	Area     string // array | fabric | host | workload | change | other
	Title    string
	Status   string   // supported | ruled_out | unknown
	Why      string   // what the evidence shows, with its numbers
	Evidence []string // evidence ids
	// By: "rules" (SANset code) or "model".
	By string
}

// Unsupported is a sentence the guardrail could not tie to evidence.
type Unsupported struct {
	Where    string   `json:",omitempty"` // which part of the report
	Sentence string   // as written
	Numbers  []string `json:",omitempty"` // numbers found in no evidence
	Names    []string `json:",omitempty"` // object names found in no evidence
	Refs     []string `json:",omitempty"` // evidence ids that do not exist
}

// Investigation states.
const (
	Queued  = "queued"
	Running = "running"
	Done    = "done"
	Failed  = "failed"
)

// Investigation is one saved run.
type Investigation struct {
	ID      string
	Request Request
	Title   string // what was asked, short
	State   string
	Created time.Time
	Started *time.Time `json:",omitempty"`
	Ended   *time.Time `json:",omitempty"`
	// Progress: what ran, in order (the page shows it while running).
	Progress []string `json:",omitempty"`

	Window  Window
	Objects []Object `json:",omitempty"`
	// Incident is the incident investigated, or the ones overlapping the window.
	Incidents []string `json:",omitempty"`

	// The report. LeadingCause and Confidence come from the model when it
	// ran, else from SANset's rules.
	LeadingCause string `json:",omitempty"`
	Confidence   string `json:",omitempty"` // high | medium | low
	Summary      string `json:",omitempty"`
	Hypotheses   []Hypothesis
	Evidence     []Evidence
	Unknowns     []string `json:",omitempty"`
	NextSteps    []string `json:",omitempty"`
	// Flagged: sentences the guardrail removed (numbers or names in no evidence).
	Flagged []Unsupported `json:",omitempty"`

	Model    string `json:",omitempty"` // model name; "" = SANset's rules only
	ModelErr string `json:",omitempty"` // why the model part did not finish
	Calls    int    `json:",omitempty"` // tool calls the model made
	Error    string `json:",omitempty"`
}

// Row is one investigation in the list.
type Row struct {
	ID, Title, State      string
	Created               time.Time
	Ended                 *time.Time `json:",omitempty"`
	LeadingCause          string     `json:",omitempty"`
	Confidence            string     `json:",omitempty"`
	Model                 string     `json:",omitempty"`
	Incident              string     `json:",omitempty"`
	By                    string     `json:",omitempty"`
	Supported, RuledOut   int
	Flagged, EvidenceRows int
}

// Row summarises the investigation for the list.
func (in *Investigation) Row() Row {
	r := Row{ID: in.ID, Title: in.Title, State: in.State, Created: in.Created, Ended: in.Ended, LeadingCause: in.LeadingCause,
		Confidence: in.Confidence, Model: in.Model, Incident: in.Request.Incident, By: in.Request.By,
		Flagged: len(in.Flagged), EvidenceRows: len(in.Evidence)}
	for _, h := range in.Hypotheses {
		switch h.Status {
		case Supported:
			r.Supported++
		case RuledOut:
			r.RuledOut++
		}
	}
	return r
}
