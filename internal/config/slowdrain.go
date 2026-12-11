package config

// SlowDrainCfg tunes the slow-drain protection coverage (docs/slow-drain-protection.md):
// who counts as a repeat offender and site rows for HBA drivers whose FPIN
// support SANset's built-in table does not know.
type SlowDrainCfg struct {
	// A repeat offender: at least MinWindows slow-drain 15-minute windows
	// (TxWait over the warning level on a link under the busy level) or credit
	// losses in the last 30 days, on at least MinDays different days.
	MinWindows int `yaml:"min_windows" json:"min_windows"` // (4)
	MinDays    int `yaml:"min_days" json:"min_days"`       // (2)
	// HostFPIN rows are tried before the built-in table, first match wins.
	HostFPIN []HostFPINRow `yaml:"host_fpin" json:"host_fpin"`
}

// HostFPINRow says whether an ESXi HBA driver acts on FPIN: driver name
// (nfnic, lpfc, qlnativefc), from which driver version and ESXi release.
type HostFPINRow struct {
	Driver     string `yaml:"driver" json:"driver"`
	MinVersion string `yaml:"min_version" json:"min_version"` // "" = any version
	MinESXi    string `yaml:"min_esxi" json:"min_esxi"`       // "" = any release
	Verdict    string `yaml:"verdict" json:"verdict"`         // yes (default) | no
	Note       string `yaml:"note" json:"note"`
}

// DefaultSlowDrain is used for every field left at 0.
var DefaultSlowDrain = SlowDrainCfg{MinWindows: 4, MinDays: 2}

// WithDefaults fills the empty fields.
func (c SlowDrainCfg) WithDefaults() SlowDrainCfg {
	if c.MinWindows <= 0 {
		c.MinWindows = DefaultSlowDrain.MinWindows
	}
	if c.MinDays <= 0 {
		c.MinDays = DefaultSlowDrain.MinDays
	}
	if c.MinDays > 30 {
		c.MinDays = 30
	}
	return c
}
