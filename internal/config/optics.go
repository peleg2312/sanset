package config

// OpticsForecast tunes the optics trend forecast (docs/optics.md, Forecast):
// per switch port, a robust line through the last Days of Rx/Tx power and
// temperature, and how many days until it crosses the optic's own levels.
// Empty fields take the defaults.
type OpticsForecast struct {
	Days        float64 `yaml:"days" json:"days"`                 // history fitted, days (30)
	MinDays     float64 `yaml:"min_days" json:"min_days"`         // history needed before a port is judged, days (14)
	MinDropDB   float64 `yaml:"min_drop_db" json:"min_drop_db"`   // the line must fall at least this much over the history, dB (0.5)
	HorizonDays float64 `yaml:"horizon_days" json:"horizon_days"` // flag only a crossing within this many days (60)
	// Port errors: this week's errors at least ErrorGrowth times last week's,
	// and at least MinErrors of them.
	ErrorGrowth float64 `yaml:"error_growth" json:"error_growth"` // (2)
	MinErrors   float64 `yaml:"min_errors" json:"min_errors"`     // (100)
}

// DefaultOpticsForecast is used for every field left at 0.
var DefaultOpticsForecast = OpticsForecast{Days: 30, MinDays: 14, MinDropDB: 0.5, HorizonDays: 60, ErrorGrowth: 2, MinErrors: 100}

// WithDefaults fills the empty (or nonsense) fields.
func (o OpticsForecast) WithDefaults() OpticsForecast {
	d := DefaultOpticsForecast
	for _, p := range []struct{ v, d *float64 }{
		{&o.Days, &d.Days}, {&o.MinDays, &d.MinDays}, {&o.MinDropDB, &d.MinDropDB},
		{&o.HorizonDays, &d.HorizonDays}, {&o.ErrorGrowth, &d.ErrorGrowth}, {&o.MinErrors, &d.MinErrors},
	} {
		if *p.v <= 0 {
			*p.v = *p.d
		}
	}
	if o.Days > 90 {
		o.Days = 90 // one range read; VictoriaMetrics keeps 90 days by default
	}
	if o.MinDays > o.Days {
		o.MinDays = o.Days
	}
	return o
}
