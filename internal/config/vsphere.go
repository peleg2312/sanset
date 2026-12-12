package config

// VSphere tunes the datastore space and ESXi config-max checks
// (docs/vsphere-facts.md). Zero values take the defaults.
type VSphere struct {
	DSWarnPct     float64 `yaml:"ds_warn_pct" json:"ds_warn_pct"`
	DSCritPct     float64 `yaml:"ds_crit_pct" json:"ds_crit_pct"`
	OvercommitPct float64 `yaml:"overcommit_pct" json:"overcommit_pct"`
	// EsxMaxLUNs, EsxMaxPaths override the per-release maximum for every host.
	EsxMaxLUNs  int `yaml:"esx_max_luns" json:"esx_max_luns"`
	EsxMaxPaths int `yaml:"esx_max_paths" json:"esx_max_paths"`
}
