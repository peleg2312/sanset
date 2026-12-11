package config

// TeamStore is where the team's own state lives (docs/triage.md): triage
// marks (ack, assign, snooze) and maintenance windows. It used to share the
// Settings overlay; now it has its own store: the ConfigMaps
// <release>-team-0 ... -7, made by the api itself (not Helm, so a rollback
// never brings old copies back), or files when not in Kubernetes.
type TeamStore struct {
	// Dir holds the files team-0.json ... team-7.json when there is no
	// Settings ConfigMap (one node, dev, the demo). Default: team/ next to
	// the Settings overlay file.
	Dir string `yaml:"dir"`
	// KeepDays: maintenance windows that ended, marks on setup-check
	// findings that are gone, and audit lines are kept this many days.
	// Default 30.
	KeepDays int `yaml:"keep_days"`
	// IdleDays: marks on root causes and source answer changes (SANset
	// cannot tell when those are over) nobody touched for this many days
	// are dropped, unless still snoozed. Default 90.
	IdleDays int `yaml:"idle_days"`
}

// WithDefaults fills empty fields.
func (t TeamStore) WithDefaults() TeamStore {
	if t.KeepDays <= 0 {
		t.KeepDays = 30
	}
	if t.IdleDays <= 0 {
		t.IdleDays = 90
	}
	return t
}
