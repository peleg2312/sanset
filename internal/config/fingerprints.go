package config

// Fingerprints configures the workload fingerprints job of the collector
// (docs/fingerprints.md). Every field has a tuned default; 0 or empty keeps it.
type Fingerprints struct {
	// Off stops the job (no reads, no state, the page says "off").
	Off bool `yaml:"off"`
	// Kinds fingerprinted: sg, pflex, ontap, vm, dev. Empty = all.
	Kinds []string `yaml:"kinds"`
	// Volume floor: objects under both (normal and now) are not judged.
	MinIOPS float64 `yaml:"min_iops"` // default 20
	MinMBps float64 `yaml:"min_mbps"` // default 1
	// Distance thresholds (Wilson-Hilferty z of the Mahalanobis D^2):
	// flagged at ZEnter, stays flagged while over ZExit.
	ZEnter float64 `yaml:"z_enter"` // default 4
	ZExit  float64 `yaml:"z_exit"`  // default 2.5
	// ARLDays: CUSUM in-control run length per stream, in days (sets the
	// alarm threshold h).
	ARLDays float64 `yaml:"arl_days"` // default 180
}
