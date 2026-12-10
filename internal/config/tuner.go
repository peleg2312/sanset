package config

import (
	"errors"
	"fmt"
	"time"
)

// Tuner is the rule tuner (docs/rule-tuner.md): it replays each tunable
// threshold over the last days, reads what the team said about each firing
// (snoozed or acknowledged as noise, confirmed or fixed in an incident
// close-out) and proposes a threshold that keeps every confirmed case.
// Decisions are written by the Tune rules page into the overlay (section
// tuner); the threshold itself goes to the thresholds section.
type Tuner struct {
	Disabled bool `yaml:"disabled"`
	// MinVerdicts: firings with a verdict (noise or real) a rule needs
	// before SANset proposes anything for it. 0 = 5.
	MinVerdicts int `yaml:"min_verdicts"`
	// MinConfirmed: confirmed real cases a rule needs (a proposal is checked
	// against them; with none, raising a limit would only be a guess). 0 = 1.
	MinConfirmed int `yaml:"min_confirmed"`
	// Days of history replayed (1 to 30). 0 = 30.
	Days int `yaml:"days"`
	// Decisions: proposals accepted or rejected (written by the page).
	Decisions []TunerDecision `yaml:"decisions,omitempty"`
}

// TunerDecision is what an admin said about one proposal.
type TunerDecision struct {
	Rule   string  `yaml:"rule" json:"rule"`     // threshold key, e.g. dir_busy_bad
	From   float64 `yaml:"from" json:"from"`     // the threshold when it was proposed
	Value  float64 `yaml:"value" json:"value"`   // the proposed threshold
	Action string  `yaml:"action" json:"action"` // accepted | rejected
	By     string  `yaml:"by,omitempty" json:"by,omitempty"`
	At     string  `yaml:"at,omitempty" json:"at,omitempty"` // RFC 3339
	Note   string  `yaml:"note,omitempty" json:"note,omitempty"`
}

// MaxTunerDecisions are kept (the oldest go first).
const MaxTunerDecisions = 200

// Tuner actions.
const (
	TunerAccepted = "accepted"
	TunerRejected = "rejected"
)

// Effective values with the defaults.
func (t Tuner) MinVerdictsOr() int  { return orInt(t.MinVerdicts, 5) }
func (t Tuner) MinConfirmedOr() int { return orInt(t.MinConfirmed, 1) }
func (t Tuner) DaysOr() int         { return orInt(t.Days, 30) }

func orInt(v, d int) int {
	if v <= 0 {
		return d
	}
	return v
}

func (t Tuner) validate() []error {
	var errs []error
	if t.MinVerdicts < 0 || t.MinVerdicts > 10000 {
		errs = append(errs, errors.New("api.tuner.min_verdicts must be between 0 (default 5) and 10000"))
	}
	if t.MinConfirmed < 0 || t.MinConfirmed > 1000 {
		errs = append(errs, errors.New("api.tuner.min_confirmed must be between 0 (default 1) and 1000"))
	}
	if t.Days < 0 || t.Days > 30 {
		errs = append(errs, errors.New("api.tuner.days must be between 0 (default 30) and 30"))
	}
	for i, d := range t.Decisions {
		if d.Rule == "" {
			errs = append(errs, fmt.Errorf("api.tuner.decisions[%d]: rule is required", i))
		}
		if d.Action != TunerAccepted && d.Action != TunerRejected {
			errs = append(errs, fmt.Errorf("api.tuner.decisions[%d]: action must be accepted or rejected", i))
		}
		if d.At != "" {
			if _, err := time.Parse(time.RFC3339, d.At); err != nil {
				errs = append(errs, fmt.Errorf("api.tuner.decisions[%d]: at must be an RFC 3339 time", i))
			}
		}
	}
	return errs
}
