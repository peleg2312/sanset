package config

import (
	"fmt"
	"time"
)

// TypeONTAPRest reads one NetApp ONTAP cluster directly over its REST API
// (read-only account), instead of, or as well as, Harvest. It writes the
// same series Harvest's exporter has (lun_labels, lun_avg_read_latency...),
// each with sanset_source="ontap-rest", so every NetApp page works the same.
// docs/vendor/ontap-rest.md, docs/sources.md "NetApp directly".
const TypeONTAPRest = "ontap-rest"

// TypeNetApp is another name for TypeONTAPRest: any NetApp address (a
// cluster, Active IQ Unified Manager, a NetApp Console agent or a Harvest
// exporter); SANset finds out which (ontaprest.Detect).
const TypeNetApp = "netapp"

// ONTAPPrefer values: which reader wins when Harvest reports the same cluster.
const (
	ONTAPPreferDirect  = "direct"
	ONTAPPreferHarvest = "harvest"
)

// ONTAPRestOptions tune the direct ONTAP pull. The perf cycle is the
// source's interval (default 5m).
type ONTAPRestOptions struct {
	// Kind: what the address is, found on its own when empty or auto: ontap
	// (a cluster), aiqum (Active IQ Unified Manager / OCUM: every cluster it
	// manages), console (NetApp Console agent) or harvest (a Harvest
	// exporter). Set it only to skip the detection.
	Kind string `yaml:"kind,omitempty"`
	// Prefer: when Harvest also reports this cluster, whose series SANset
	// reads. direct (default) or harvest. The other copy is left out of
	// every read, so nothing counts twice.
	Prefer string `yaml:"prefer,omitempty"`
	// InventoryEvery: full inventory re-read (volumes, LUNs, maps, igroups,
	// FC LIFs, namespaces, SnapMirror). Default 1h. Between reads a cheap
	// count check every 15 minutes re-reads early when objects came or went.
	InventoryEvery Duration `yaml:"inventory_every,omitempty"`
	// MaxRecords per page (max_records). Default 1000.
	MaxRecords int `yaml:"max_records,omitempty"`
	// QoSDetail reads where ONTAP spends the time per volume (the delay
	// centers, Harvest's qos_detail_volume_resource_latency). Default true.
	QoSDetail *bool `yaml:"qos_detail,omitempty"`
	// EMS reads the storage EMS events (ems_events). Default true.
	EMS *bool `yaml:"ems,omitempty"`
}

// QoSDetailOn says whether the delay centers are read.
func (o ONTAPRestOptions) QoSDetailOn() bool { return o.QoSDetail == nil || *o.QoSDetail }

// EMSOn says whether EMS events are read.
func (o ONTAPRestOptions) EMSOn() bool { return o.EMS == nil || *o.EMS }

// PreferHarvest says whether Harvest's copy wins for this cluster.
func (o ONTAPRestOptions) PreferHarvest() bool { return o.Prefer == ONTAPPreferHarvest }

func (o *ONTAPRestOptions) defaults() {
	if o.InventoryEvery.Duration == 0 {
		o.InventoryEvery.Duration = time.Hour
	}
	if o.MaxRecords == 0 {
		o.MaxRecords = 1000
	}
}

func (o ONTAPRestOptions) validate(at string) []error {
	var errs []error
	switch o.Kind {
	case "", "auto", "ontap", "aiqum", "console", "harvest":
	default:
		errs = append(errs, fmt.Errorf("%s: ontap.kind must be auto, ontap, aiqum, console or harvest", at))
	}
	switch o.Prefer {
	case "", ONTAPPreferDirect, ONTAPPreferHarvest:
	default:
		errs = append(errs, fmt.Errorf("%s: ontap.prefer must be direct or harvest", at))
	}
	if o.MaxRecords < 0 || o.MaxRecords > 10000 {
		errs = append(errs, fmt.Errorf("%s: ontap.max_records must be 1 to 10000", at))
	}
	if d := o.InventoryEvery.Duration; d != 0 && d < 5*time.Minute {
		errs = append(errs, fmt.Errorf("%s: ontap.inventory_every must be at least 5m", at))
	}
	return errs
}

// HasType says whether an enabled source of this type is configured.
func HasType(srcs []Source, typ string) bool {
	for _, s := range srcs {
		if s.Type == typ && !s.Disabled {
			return true
		}
	}
	return false
}
