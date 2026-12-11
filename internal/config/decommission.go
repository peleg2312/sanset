package config

// Decommission tunes the array decommission check (docs/decommission.md):
// an array is empty only when every device stayed under IdleIOPS at every
// sample for IdleDays. Empty fields take the defaults.
type Decommission struct {
	IdleDays int     `yaml:"idle_days" json:"idle_days"` // days of no I/O every device needs (30)
	IdleIOPS float64 `yaml:"idle_iops" json:"idle_iops"` // under this at every sample counts as no I/O (1)
}

// DefaultDecommission is used for every field left at 0.
var DefaultDecommission = Decommission{IdleDays: 30, IdleIOPS: 1}

// WithDefaults fills the empty fields and keeps IdleDays within what one
// range read covers (VictoriaMetrics keeps 90 days by default).
func (d Decommission) WithDefaults() Decommission {
	if d.IdleDays <= 0 {
		d.IdleDays = DefaultDecommission.IdleDays
	}
	if d.IdleDays > 90 {
		d.IdleDays = 90
	}
	if d.IdleIOPS <= 0 {
		d.IdleIOPS = DefaultDecommission.IdleIOPS
	}
	return d
}
