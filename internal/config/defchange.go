package config

import (
	"errors"
	"fmt"
	"time"
)

// DefChange tunes the "definition changed" markers (docs/definition-changes.md):
// a source upgrade that changes how a number is computed, marked so the
// baselines do not alarm on it.
type DefChange struct {
	// Disabled: no markers are looked for; every baseline sees the raw numbers.
	Disabled bool `yaml:"disabled"`
	// WindowHours each side of an upgrade compared (median before vs after). 0 = 2.
	WindowHours float64 `yaml:"window_hours"`
	// MinStepPct: smallest step marked, in % of the level before. 0 = 15.
	MinStepPct float64 `yaml:"min_step_pct"`
	// DriverTolPct: IOPS and MB/s count as unchanged when they moved less than this %. 0 = 25.
	DriverTolPct float64 `yaml:"driver_tol_pct"`
	// Known: extra rows for the known-changes table (added to the ones in code).
	Known []DefKnown `yaml:"known,omitempty"`
	// Dismissed: markers an admin said were real (written by the page into the
	// overlay, section defchange_dismissed).
	Dismissed []DefDismissal `yaml:"dismissed,omitempty"`
}

// DefKnown is one known-changes row: an upgrade to Version or later changes Metric.
type DefKnown struct {
	Vendor  string `yaml:"vendor" json:"vendor"`   // ontap | powermax | powerflex | mds | esxi | unisphere | vcenter | aria | harvest
	Version string `yaml:"version" json:"version"` // first version with the new definition
	// Scope: object (each ONTAP node, each ESXi host at its own upgrade) or
	// system (an ONTAP cluster when its last node is done, an array, a switch,
	// a source). "" = esxi: object, every other vendor: system.
	Scope  string `yaml:"scope,omitempty" json:"scope,omitempty"`
	Family string `yaml:"family" json:"family"` // latency | capacity | workload
	Metric string `yaml:"metric" json:"metric"` // what changed, in words
	Note   string `yaml:"note,omitempty" json:"note,omitempty"`
	Link   string `yaml:"link,omitempty" json:"link,omitempty"`
}

// DefDismissal: "it was real" for one marker.
type DefDismissal struct {
	ID   string `yaml:"id" json:"id"` // platform|system|family|from|to
	By   string `yaml:"by,omitempty" json:"by,omitempty"`
	At   string `yaml:"at,omitempty" json:"at,omitempty"` // RFC 3339
	Note string `yaml:"note,omitempty" json:"note,omitempty"`
}

// MaxDefDismissals are kept (the oldest go first).
const MaxDefDismissals = 500

// Effective values with the defaults.
func (d DefChange) Window() time.Duration {
	return time.Duration(orF(d.WindowHours, 2) * float64(time.Hour))
}
func (d DefChange) MinStep() float64   { return orF(d.MinStepPct, 15) / 100 }
func (d DefChange) DriverTol() float64 { return orF(d.DriverTolPct, 25) / 100 }

func orF(v, d float64) float64 {
	if v <= 0 {
		return d
	}
	return v
}

func (d DefChange) validate() []error {
	var errs []error
	if d.WindowHours < 0 || d.WindowHours > 24 {
		errs = append(errs, errors.New("api.defchange.window_hours must be between 0 (default 2) and 24"))
	}
	if d.MinStepPct < 0 || d.MinStepPct > 1000 {
		errs = append(errs, errors.New("api.defchange.min_step_pct must be between 0 (default 15) and 1000"))
	}
	if d.DriverTolPct < 0 || d.DriverTolPct > 100 {
		errs = append(errs, errors.New("api.defchange.driver_tol_pct must be between 0 (default 25) and 100"))
	}
	for i, k := range d.Known {
		switch k.Vendor {
		case "ontap", "powermax", "powerflex", "mds", "esxi", "unisphere", "vcenter", "aria", "harvest":
		default:
			errs = append(errs, fmt.Errorf("api.defchange.known[%d]: vendor must be ontap, powermax, powerflex, mds, esxi, unisphere, vcenter, aria or harvest", i))
		}
		switch k.Scope {
		case "", "object", "system", "node", "host", "cluster":
		default:
			errs = append(errs, fmt.Errorf("api.defchange.known[%d]: scope must be object or system (or empty)", i))
		}
		switch k.Family {
		case "latency", "capacity", "workload":
		default:
			errs = append(errs, fmt.Errorf("api.defchange.known[%d]: family must be latency, capacity or workload", i))
		}
		if k.Version == "" || k.Metric == "" {
			errs = append(errs, fmt.Errorf("api.defchange.known[%d]: version and metric are required", i))
		}
	}
	for i, x := range d.Dismissed {
		if x.ID == "" {
			errs = append(errs, fmt.Errorf("api.defchange.dismissed[%d]: id is required", i))
		}
		if x.At != "" {
			if _, err := time.Parse(time.RFC3339, x.At); err != nil {
				errs = append(errs, fmt.Errorf("api.defchange.dismissed[%d]: at must be RFC 3339", i))
			}
		}
	}
	return errs
}
