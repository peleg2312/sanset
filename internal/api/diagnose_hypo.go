package api

// Hypotheses: every cause that fires, ranked, with its role (diagnose rigor round).
// The verdict's Case is Hypotheses[0].Case when there are any.

// Hypothesis is one candidate cause of the VM's latency.
type Hypothesis struct {
	Case       string
	Where      string
	Title      string
	Role       string   // cause | contributor | side-effect
	Of         string   `json:",omitempty"` // side-effect: the case it follows from
	ShareMs    float64  // milliseconds of the VM's latency it explains (0 = not known)
	SharePct   float64  // percent of the VM's latency
	Timing     string   `json:",omitempty"` // "rose 10 min before the VM's latency", "rose with it", "no timing data"
	Confidence string   // high | medium | low
	Evidence   []string `json:",omitempty"`
	Why        string   `json:",omitempty"` // why this role and confidence
}
