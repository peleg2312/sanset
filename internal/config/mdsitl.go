package config

import (
	"strings"
	"time"
)

// MDSITL tunes the per initiator-target-LUN (ITL) read of SAN Analytics
// (docs/path-latency.md): per-path latency, I/O size, outstanding I/Os and
// errors, summed per path (host HBA x array port) and kept per LUN only for
// the slowest few. Empty fields take the defaults.
type MDSITL struct {
	// Enabled: read ITL rows where the switch has SAN Analytics (default true).
	Enabled *bool `yaml:"enabled,omitempty"`
	// Every: how often the ITL rows are read (default 15m, at least 5m).
	Every Duration `yaml:"every,omitempty"`
	// TopN: ITLs per switch kept as their own series, slowest first (default 50, at most 500).
	TopN int `yaml:"top_n,omitempty"`
	// MaxRows: ITL rows read per switch per round (default 100000, at least 1000).
	MaxRows int `yaml:"max_rows,omitempty"`
	// Side: which analytics view to read: auto (initiator, then target when
	// it has no rows), initiator or target.
	Side string `yaml:"side,omitempty"`
}

// ReadITL reports whether the ITL rows are read.
func (o MDSOptions) ReadITL() bool { return o.ITL.Enabled == nil || *o.ITL.Enabled }

// Interval is how often the ITL rows are read.
func (o MDSITL) Interval() time.Duration {
	switch d := o.Every.Duration; {
	case d == 0:
		return 15 * time.Minute
	case d < 5*time.Minute:
		return 5 * time.Minute
	default:
		return d
	}
}

// Top is how many ITLs per switch keep their own series.
func (o MDSITL) Top() int {
	switch {
	case o.TopN <= 0:
		return 50
	case o.TopN > 500:
		return 500
	}
	return o.TopN
}

// Rows is the most ITL rows read per switch per round.
func (o MDSITL) Rows() int {
	switch {
	case o.MaxRows <= 0:
		return 100000
	case o.MaxRows < 1000:
		return 1000
	}
	return o.MaxRows
}

// Sides lists the views to try, in order.
func (o MDSITL) Sides() []string {
	switch strings.ToLower(strings.TrimSpace(o.Side)) {
	case "initiator":
		return []string{"initiator"}
	case "target":
		return []string{"target"}
	}
	return []string{"initiator", "target"}
}
