package upgrade

import (
	"time"
)

// Upgrade states (Status.State).
const (
	StateIdle       = "idle"
	StateRunning    = "running"
	StateDone       = "done"
	StateFailed     = "failed"
	StateRolledBack = "rolled_back"
)

// Step states (Step.State).
const (
	StepPending = "pending"
	StepRunning = "running"
	StepDone    = "done"
	StepFailed  = "failed"
	StepSkipped = "skipped"
)

// Step names, in the order of docs/upgrades.md "step by step". StepRollback
// is added to an upgrade only when it goes back; a manual rollback runs
// backup, rollback and health.
const (
	StepVerify    = "verify"
	StepPreflight = "preflight"
	StepStage     = "stage"
	StepBackup    = "backup"
	StepK3s       = "k3s"
	StepApply     = "apply"
	StepHealth    = "health"
	StepRollback  = "rollback"
)

// UpgradeSteps are the steps of an upgrade, in order.
var UpgradeSteps = []string{StepVerify, StepPreflight, StepStage, StepBackup, StepK3s, StepApply, StepHealth}

// RollbackSteps are the steps of a manual rollback.
var RollbackSteps = []string{StepBackup, StepRollback, StepHealth}

// MaxHistory is how many past upgrades the status keeps.
const MaxHistory = 30

// Status is the upgrade status: the ConfigMap <release>-upgrade-status key
// status.json, GET /v1/status of every agent, and GET /api/system/upgrade.
type Status struct {
	Installed string         `json:"installed"`
	Previous  string         `json:"previous"`
	State     string         `json:"state"`
	Target    string         `json:"target"`
	By        string         `json:"by"`
	Leader    string         `json:"leader"`
	Started   string         `json:"started"`
	Finished  string         `json:"finished"`
	Steps     []Step         `json:"steps"`
	Nodes     []Node         `json:"nodes"`
	Error     string         `json:"error"`
	History   []HistoryEntry `json:"history"`
}

// Step is one step of a run.
type Step struct {
	Name     string `json:"name"`
	State    string `json:"state"`
	Detail   string `json:"detail"`
	Started  string `json:"started"`
	Finished string `json:"finished"`
}

// Node is what the leader last heard from one node's agent.
type Node struct {
	Name   string   `json:"name"`
	Agent  string   `json:"agent"`
	K3s    string   `json:"k3s"`
	Staged []string `json:"staged"`
	Seen   string   `json:"seen"`
}

// HistoryEntry is one finished upgrade or rollback. Result is done, failed
// or rolled_back.
type HistoryEntry struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Result string `json:"result"`
	At     string `json:"at"`
	By     string `json:"by"`
}

// Running reports whether a run is in progress.
func (s *Status) Running() bool { return s.State == StateRunning }

// Step returns the named step, or nil.
func (s *Status) Step(name string) *Step {
	for i := range s.Steps {
		if s.Steps[i].Name == name {
			return &s.Steps[i]
		}
	}
	return nil
}

// CurrentStep is the step running now, else the last one that started.
func (s *Status) CurrentStep() string {
	last := ""
	for _, st := range s.Steps {
		if st.State == StepRunning {
			return st.Name
		}
		if st.State != StepPending {
			last = st.Name
		}
	}
	return last
}

func (s *Status) addHistory(h HistoryEntry) {
	s.History = append(s.History, h)
	if n := len(s.History); n > MaxHistory {
		s.History = append([]HistoryEntry(nil), s.History[n-MaxHistory:]...)
	}
}

// clone returns a deep copy, safe to hand out while the run goes on.
func (s *Status) clone() Status {
	c := *s
	c.Steps = append([]Step(nil), s.Steps...)
	c.Nodes = make([]Node, len(s.Nodes))
	for i, n := range s.Nodes {
		n.Staged = append([]string(nil), n.Staged...)
		c.Nodes[i] = n
	}
	c.History = append([]HistoryEntry(nil), s.History...)
	return c
}

// normalize fills nil slices so the JSON always has arrays, and an empty
// state reads as idle.
func (s *Status) normalize() {
	if s.State == "" {
		s.State = StateIdle
	}
	if s.Steps == nil {
		s.Steps = []Step{}
	}
	if s.Nodes == nil {
		s.Nodes = []Node{}
	}
	if s.History == nil {
		s.History = []HistoryEntry{}
	}
	for i := range s.Nodes {
		if s.Nodes[i].Staged == nil {
			s.Nodes[i].Staged = []string{}
		}
	}
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }
