package config

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Triage is what people say about open findings and root causes
// (docs/triage.md): acknowledged, assigned, snoozed, and maintenance
// windows. It is SANset's own state, kept in the Settings overlay (section
// triage) so every api replica sees it; it never reaches a source.
type Triage struct {
	Marks   []TriageMark  `yaml:"marks,omitempty" json:"marks"`
	Windows []MaintWindow `yaml:"windows,omitempty" json:"windows"`
	Audit   []TriageEvent `yaml:"audit,omitempty" json:"audit"`
}

// TriageMark is one finding's or root cause's state. Key names it:
// "check:<check id>|<object>" for a setup-check finding,
// "cause:<cause key>" for a Home root cause, "drift:<source>/<field>" for
// a source answer change.
type TriageMark struct {
	Key      string `yaml:"key" json:"key"`
	Ack      bool   `yaml:"ack,omitempty" json:"ack"`
	AckBy    string `yaml:"ack_by,omitempty" json:"ack_by,omitempty"`
	AckAt    string `yaml:"ack_at,omitempty" json:"ack_at,omitempty"`
	Note     string `yaml:"note,omitempty" json:"note,omitempty"`
	Assignee string `yaml:"assignee,omitempty" json:"assignee,omitempty"` // a person or team, free text
	// SnoozeUntil: RFC 3339; until then the item does not count.
	SnoozeUntil string `yaml:"snooze_until,omitempty" json:"snooze_until,omitempty"`
	By          string `yaml:"by,omitempty" json:"by,omitempty"` // last change
	At          string `yaml:"at,omitempty" json:"at,omitempty"`
}

// Empty: nothing is said about the item any more.
func (m TriageMark) Empty() bool {
	return !m.Ack && m.Assignee == "" && m.SnoozeUntil == "" && m.Note == ""
}

// MaintWindow: findings and root causes on Object (an array, switch, host
// or any object name; * matches any run of characters) are "in
// maintenance" from From to To (RFC 3339) and do not count.
type MaintWindow struct {
	ID     string `yaml:"id" json:"id"`
	Object string `yaml:"object" json:"object"`
	From   string `yaml:"from" json:"from"`
	To     string `yaml:"to" json:"to"`
	Reason string `yaml:"reason,omitempty" json:"reason,omitempty"`
	By     string `yaml:"by,omitempty" json:"by,omitempty"`
	At     string `yaml:"at,omitempty" json:"at,omitempty"`
}

// Times parses the window.
func (w MaintWindow) Times() (from, to time.Time, err error) {
	if from, err = time.Parse(time.RFC3339, w.From); err != nil {
		return from, to, fmt.Errorf("window %q: from: %w", w.Object, err)
	}
	if to, err = time.Parse(time.RFC3339, w.To); err != nil {
		return from, to, fmt.Errorf("window %q: to: %w", w.Object, err)
	}
	if !to.After(from) {
		return from, to, fmt.Errorf("window %q: ends before it starts", w.Object)
	}
	return from, to, nil
}

// Active: now is inside the window.
func (w MaintWindow) Active(now time.Time) bool {
	from, to, err := w.Times()
	return err == nil && !now.Before(from) && now.Before(to)
}

// TriageEvent is one line of the audit trail, newest last.
type TriageEvent struct {
	At   string `yaml:"at" json:"at"`
	User string `yaml:"user" json:"user"`
	Key  string `yaml:"key" json:"key"`
	What string `yaml:"what" json:"what"`
}

// Triage limits: the overlay is one ConfigMap (MaxOverlayBytes).
const (
	MaxTriageMarks   = 3000
	MaxTriageWindows = 200
	MaxTriageAudit   = 400
)

// Validate refuses broken windows and marks.
func (t *Triage) Validate() error {
	var errs []error
	for _, m := range t.Marks {
		if strings.TrimSpace(m.Key) == "" {
			errs = append(errs, errors.New("triage: a mark without a key"))
		}
		if m.SnoozeUntil != "" {
			if _, err := time.Parse(time.RFC3339, m.SnoozeUntil); err != nil {
				errs = append(errs, fmt.Errorf("triage %s: snooze_until: %w", m.Key, err))
			}
		}
	}
	for _, w := range t.Windows {
		if strings.TrimSpace(w.Object) == "" {
			errs = append(errs, errors.New("triage: a maintenance window without an object"))
			continue
		}
		if _, _, err := w.Times(); err != nil {
			errs = append(errs, err)
		}
	}
	if len(t.Marks) > MaxTriageMarks {
		errs = append(errs, fmt.Errorf("triage: %d marks, at most %d", len(t.Marks), MaxTriageMarks))
	}
	if len(t.Windows) > MaxTriageWindows {
		errs = append(errs, fmt.Errorf("triage: %d maintenance windows, at most %d", len(t.Windows), MaxTriageWindows))
	}
	return errors.Join(errs...)
}

// Expiry is a date someone must act on before: a licence, a support
// contract, a certificate SANset cannot see (docs/expiry.md).
type Expiry struct {
	Name string `yaml:"name" json:"name"`
	Kind string `yaml:"kind,omitempty" json:"kind,omitempty"` // licence | support | certificate | other
	Ends string `yaml:"ends" json:"ends"`                     // YYYY-MM-DD
	Note string `yaml:"note,omitempty" json:"note,omitempty"`
}

// EndTime parses Ends (a date, the end of that day UTC, or RFC 3339).
func (e Expiry) EndTime() (time.Time, error) {
	if t, err := time.Parse("2006-01-02", e.Ends); err == nil {
		return t.Add(24*time.Hour - time.Second), nil
	}
	return time.Parse(time.RFC3339, e.Ends)
}

func (t Triage) clone() Triage {
	return Triage{Marks: append([]TriageMark(nil), t.Marks...), Windows: append([]MaintWindow(nil), t.Windows...), Audit: append([]TriageEvent(nil), t.Audit...)}
}
